package overview_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/api"
	"github.com/Ali4mini/software-factory/internal/config"
	"github.com/Ali4mini/software-factory/internal/overview"
	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/preemption"
	"github.com/Ali4mini/software-factory/internal/store"
	"gopkg.in/yaml.v3"
)

func TestOverview_AggregatesMultipleFactoriesAndIsolatesOfflineOnes(t *testing.T) {
	const alphaToken = "tok-alpha-readonly-secret-999"
	const betaToken = "tok-beta-readonly-secret-888"

	now := time.Now().UTC().Truncate(time.Second)

	healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+alphaToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/runs":
			_ = json.NewEncoder(w).Encode(api.ListRunsResponse{
				Runs: []store.Run{
					{
						ID:          "run-active-1",
						IssueNumber: 101,
						IssueTitle:  "Implement feature <script>alert('xss')</script>",
						Status:      "running",
						CurrentStep: "code",
						RiskLevel:   "low",
						CreatedAt:   now,
						UpdatedAt:   now,
					},
					{
						ID:          "run-queued-1",
						IssueNumber: 102,
						IssueTitle:  "Queued issue",
						Status:      "queued",
						CurrentStep: "spec",
						RiskLevel:   "low",
						CreatedAt:   now.Add(-1 * time.Minute),
						UpdatedAt:   now.Add(-1 * time.Minute),
					},
					{
						ID:          "run-wait-1",
						IssueNumber: 103,
						IssueTitle:  "Needs clarification",
						Status:      "waiting_human",
						CurrentStep: "spec",
						RiskLevel:   "low",
						CreatedAt:   now.Add(-2 * time.Minute),
						UpdatedAt:   now.Add(-2 * time.Minute),
					},
					{
						ID:          "run-held-1",
						IssueNumber: 104,
						IssueTitle:  "High risk PR",
						Status:      "held_for_human",
						CurrentStep: "merge",
						RiskLevel:   "high",
						CreatedAt:   now.Add(-3 * time.Minute),
						UpdatedAt:   now.Add(-3 * time.Minute),
					},
				},
			})
		case "/api/v1/capacity":
			_ = json.NewEncoder(w).Encode(api.CapacityResponse{
				Project:      "alpha",
				ActiveRuns:   1,
				ActiveRunIDs: []string{"run-active-1"},
				QueuePaused:  false,
				Preemption: preemption.CapacityStatus{
					Admitting: true,
				},
			})
		case "/api/v1/retro":
			_ = json.NewEncoder(w).Encode(api.RetroStatusResponse{
				Enabled:       true,
				MaxPRsPerWeek: 5,
				PRsUsedLast7d: 2,
				CapRemaining:  3,
				Actions:       []store.RetroAction{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer healthySrv.Close()

	hangingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(1500 * time.Millisecond):
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer hangingSrv.Close()

	degradedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/runs":
			_ = json.NewEncoder(w).Encode(api.ListRunsResponse{
				Runs: []store.Run{
					{
						ID:          "run-gamma-q",
						IssueNumber: 201,
						IssueTitle:  "Gamma queued",
						Status:      "queued",
						CurrentStep: "spec",
						RiskLevel:   "low",
						CreatedAt:   now,
						UpdatedAt:   now,
					},
				},
			})
		case "/api/v1/capacity":
			_ = json.NewEncoder(w).Encode(api.CapacityResponse{
				Project:     "gamma",
				ActiveRuns:  0,
				QueuePaused: true,
				Preemption: preemption.CapacityStatus{
					Admitting: false,
				},
			})
		case "/api/v1/retro":
			http.Error(w, "retro forbidden for viewer", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer degradedSrv.Close()

	targets := []overview.FactoryTarget{
		{Name: "alpha", URL: healthySrv.URL, ReadOnlyToken: alphaToken},
		{Name: "beta-hanging", URL: hangingSrv.URL, ReadOnlyToken: betaToken},
		{Name: "gamma-degraded", URL: degradedSrv.URL, ReadOnlyToken: ""},
	}

	agg := overview.NewAggregator(targets, 120*time.Millisecond)

	start := time.Now()
	summary := agg.Aggregate(context.Background())
	elapsed := time.Since(start)
	if elapsed > 750*time.Millisecond {
		t.Fatalf("Aggregate() took %v; hanging factory should have timed out within ~120ms without blocking", elapsed)
	}

	if summary.TotalFactories != 3 {
		t.Fatalf("TotalFactories = %d, want 3", summary.TotalFactories)
	}
	if summary.OnlineFactories != 2 {
		t.Fatalf("OnlineFactories = %d, want 2 (online + degraded)", summary.OnlineFactories)
	}
	if summary.OfflineFactories != 1 {
		t.Fatalf("OfflineFactories = %d, want 1", summary.OfflineFactories)
	}
	if summary.ActiveRuns != 1 || summary.QueuedRuns != 2 || summary.WaitingHumanRuns != 1 || summary.HeldForHumanRuns != 1 || summary.TotalRetroPRs7d != 2 {
		t.Fatalf("unexpected agency run/retro totals: %+v", summary)
	}

	if len(summary.Factories) != 3 {
		t.Fatalf("len(Factories) = %d, want 3", len(summary.Factories))
	}
	if summary.Factories[0].Name != "alpha" || summary.Factories[1].Name != "beta-hanging" || summary.Factories[2].Name != "gamma-degraded" {
		t.Fatalf("factory order not preserved: %+v", summary.Factories)
	}

	alpha := summary.Factories[0]
	if alpha.Status != "online" || alpha.Error != "" {
		t.Fatalf("alpha status/error = (%q, %q), want (online, empty)", alpha.Status, alpha.Error)
	}
	if alpha.ActiveRuns != 1 || alpha.QueuedRuns != 1 || alpha.WaitingHumanRuns != 1 || alpha.HeldForHumanRuns != 1 {
		t.Fatalf("alpha run counts unexpected: %+v", alpha)
	}
	if alpha.RetroPRs7d != 2 || alpha.RetroCapRemaining != 3 || !alpha.Admitting || alpha.QueuePaused {
		t.Fatalf("alpha capacity/retro unexpected: %+v", alpha)
	}
	if len(alpha.RecentRuns) != 4 {
		t.Fatalf("len(alpha.RecentRuns) = %d, want 4", len(alpha.RecentRuns))
	}

	beta := summary.Factories[1]
	if beta.Status != "offline" || beta.Error == "" {
		t.Fatalf("beta-hanging status/error = (%q, %q), want (offline, non-empty)", beta.Status, beta.Error)
	}

	gamma := summary.Factories[2]
	if gamma.Status != "degraded" || gamma.Error == "" || !gamma.QueuePaused || gamma.Admitting {
		t.Fatalf("gamma-degraded unexpected: %+v", gamma)
	}

	handler := agg.Handler()

	// Verify /healthz
	healthReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	healthRec := httptest.NewRecorder()
	handler.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200: %s", healthRec.Code, healthRec.Body.String())
	}
	var healthBody map[string]any
	if err := json.Unmarshal(healthRec.Body.Bytes(), &healthBody); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if healthBody["status"] != "ok" || healthBody["read_only"] != true {
		t.Fatalf("unexpected /healthz body: %+v", healthBody)
	}

	// Verify /api/v1/overview JSON response and ensure ReadOnlyToken is never leaked.
	apiReq := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	apiRec := httptest.NewRecorder()
	handler.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/overview status = %d, want 200: %s", apiRec.Code, apiRec.Body.String())
	}
	apiBodyStr := apiRec.Body.String()
	if strings.Contains(apiBodyStr, alphaToken) || strings.Contains(apiBodyStr, betaToken) {
		t.Fatalf("ReadOnlyToken leaked in /api/v1/overview response!")
	}
	var decoded overview.AgencySummary
	if err := json.Unmarshal(apiRec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode /api/v1/overview: %v", err)
	}
	if decoded.TotalFactories != 3 || decoded.OfflineFactories != 1 {
		t.Fatalf("decoded /api/v1/overview mismatch: %+v", decoded)
	}

	// Verify GET / HTML dashboard: read-only, escaped, badges present, zero tokens.
	htmlReq := httptest.NewRequest(http.MethodGet, "/", nil)
	htmlRec := httptest.NewRecorder()
	handler.ServeHTTP(htmlRec, htmlReq)
	if htmlRec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", htmlRec.Code)
	}
	if ct := htmlRec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET / Content-Type = %q, want text/html", ct)
	}
	htmlBody := htmlRec.Body.String()
	for _, forbidden := range []string{alphaToken, betaToken, "<form", "<button", "<script>alert('xss')</script>"} {
		if strings.Contains(htmlBody, forbidden) {
			t.Fatalf("GET / HTML contains forbidden content %q", forbidden)
		}
	}
	for _, want := range []string{"alpha", "beta-hanging", "gamma-degraded", "online", "offline", "degraded", healthySrv.URL} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("GET / HTML missing expected %q", want)
		}
	}

	// Verify FactoryTarget never serializes or logs ReadOnlyToken.
	targetJSON, err := json.Marshal(targets[0])
	if err != nil {
		t.Fatalf("json.Marshal(FactoryTarget) error = %v", err)
	}
	if strings.Contains(string(targetJSON), alphaToken) {
		t.Fatalf("FactoryTarget json.Marshal leaked ReadOnlyToken: %s", string(targetJSON))
	}
	targetYAML, err := yaml.Marshal(targets[0])
	if err != nil {
		t.Fatalf("yaml.Marshal(FactoryTarget) error = %v", err)
	}
	if strings.Contains(string(targetYAML), alphaToken) {
		t.Fatalf("FactoryTarget yaml.Marshal leaked ReadOnlyToken: %s", string(targetYAML))
	}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	logger.Info("target check", "target", targets[0])
	if strings.Contains(logBuf.String(), alphaToken) {
		t.Fatalf("FactoryTarget slog output leaked ReadOnlyToken: %s", logBuf.String())
	}
}

func TestOverview_ExposesZeroMutatingRoutes(t *testing.T) {
	agg := overview.NewAggregator(nil, time.Second)
	handler := agg.Handler()

	mutatingMethods := []string{
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
	}
	paths := []string{
		"/",
		"/healthz",
		"/api/v1/overview",
		"/api/v1/anything",
		"/api/v1/runs/run-1/cancel",
		"/api/v1/queue/pause",
	}

	for _, method := range mutatingMethods {
		for _, p := range paths {
			req := httptest.NewRequest(method, p, strings.NewReader(`{"action":"mutate"}`))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s status = %d, want 405 Method Not Allowed", method, p, rec.Code)
			}
			allow := rec.Header().Get("Allow")
			if allow != "GET, HEAD" {
				t.Fatalf("%s %s Allow header = %q, want %q", method, p, allow, "GET, HEAD")
			}
		}
	}

	for _, p := range []string{"/", "/healthz", "/api/v1/overview"} {
		req := httptest.NewRequest(http.MethodHead, p, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HEAD %s status = %d, want 200", p, rec.Code)
		}
		if body, _ := io.ReadAll(rec.Body); len(body) != 0 {
			t.Fatalf("HEAD %s unexpectedly returned body of length %d", p, len(body))
		}
	}
}

func TestFuturePluginScaffolds_ManifestsValidAPIv1(t *testing.T) {
	pluginsRoot := filepath.Join("..", "..", "examples", "plugins")

	type expectation struct {
		dir         string
		name        string
		wantCaps    []pluginhost.Capability
		wantHooks   []string
		wantFS      string
		wantNetHost string
		wantSecret  string
	}

	cases := []expectation{
		{
			dir:  "linear",
			name: "linear",
			wantCaps: []pluginhost.Capability{
				{Kind: "source"},
				{Kind: "sink"},
			},
			wantFS:      "none",
			wantNetHost: "api.linear.app",
			wantSecret:  "LINEAR_API_KEY",
		},
		{
			dir:  "internal-chat",
			name: "internal-chat",
			wantCaps: []pluginhost.Capability{
				{Kind: "source"},
				{Kind: "sink"},
			},
			wantHooks: []string{"on_pr_opened", "on_human_needed", "on_run_finished"},
			wantFS:    "none",
		},
		{
			dir:  "hermes-delegation",
			name: "hermes-delegation",
			wantCaps: []pluginhost.Capability{
				{Kind: "tool"},
				{Kind: "agent", Role: "reviewer"},
			},
			wantFS: "run-workspace-ro",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifestPath := filepath.Join(pluginsRoot, tc.dir, "plugin.yaml")
			raw, err := os.ReadFile(manifestPath)
			if err != nil {
				t.Fatalf("read %s: %v", manifestPath, err)
			}
			readmePath := filepath.Join(pluginsRoot, tc.dir, "README.md")
			if info, err := os.Stat(readmePath); err != nil || info.Size() == 0 {
				t.Fatalf("expected non-empty README.md at %s (err=%v)", readmePath, err)
			}

			m, err := pluginhost.ParseManifestYAML(raw)
			if err != nil {
				t.Fatalf("ParseManifestYAML(%s) error = %v", tc.name, err)
			}
			if err := pluginhost.ValidateManifest(m); err != nil {
				t.Fatalf("ValidateManifest(%s) error = %v", tc.name, err)
			}
			if err := pluginhost.CheckAPIv1(m.API); err != nil {
				t.Fatalf("CheckAPIv1(%s) error = %v", tc.name, err)
			}
			if m.Name != tc.name {
				t.Fatalf("manifest.Name = %q, want %q", m.Name, tc.name)
			}
			if !slices.Equal(m.Provides, tc.wantCaps) {
				t.Fatalf("manifest.Provides = %+v, want %+v", m.Provides, tc.wantCaps)
			}
			if len(tc.wantHooks) > 0 && !slices.Equal(m.Hooks, tc.wantHooks) {
				t.Fatalf("manifest.Hooks = %v, want %v", m.Hooks, tc.wantHooks)
			}
			if m.Permissions.Filesystem != tc.wantFS {
				t.Fatalf("manifest.Permissions.Filesystem = %q, want %q", m.Permissions.Filesystem, tc.wantFS)
			}
			if len(m.Permissions.Network) == 0 {
				t.Fatalf("manifest.Permissions.Network must be explicitly declared")
			}
			if tc.wantNetHost != "" && !slices.Contains(m.Permissions.Network, tc.wantNetHost) {
				t.Fatalf("manifest.Permissions.Network = %v, want %q", m.Permissions.Network, tc.wantNetHost)
			}
			if len(m.Permissions.Secrets) == 0 {
				t.Fatalf("manifest.Permissions.Secrets must be explicitly declared")
			}
			if tc.wantSecret != "" && !slices.Contains(m.Permissions.Secrets, tc.wantSecret) {
				t.Fatalf("manifest.Permissions.Secrets = %v, want %q", m.Permissions.Secrets, tc.wantSecret)
			}
			if err := pluginhost.CheckPermissions(m.Permissions, config.GrantedPermissions{
				Network:    m.Permissions.Network,
				Secrets:    m.Permissions.Secrets,
				Filesystem: m.Permissions.Filesystem,
			}); err != nil {
				t.Fatalf("CheckPermissions(%s) error = %v", tc.name, err)
			}
		})
	}
}

func TestOverview_PublicURLDisplayedWhilePollingInternalURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/runs":
			_ = json.NewEncoder(w).Encode(api.ListRunsResponse{Runs: []store.Run{}})
		case "/api/v1/capacity":
			_ = json.NewEncoder(w).Encode(api.CapacityResponse{Project: "komak"})
		case "/api/v1/retro":
			_ = json.NewEncoder(w).Encode(api.RetroStatusResponse{CapRemaining: 3})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfgJSON := `[{"name":"komak-moshaver","url":"` + srv.URL + `","public_url":"https://komak-moshaver-factory.binux.tech/"}]`
	targets, err := overview.ParseTargetsConfig([]byte(cfgJSON))
	if err != nil {
		t.Fatalf("ParseTargetsConfig error = %v", err)
	}
	if len(targets) != 1 || targets[0].PublicURL != "https://komak-moshaver-factory.binux.tech" {
		t.Fatalf("unexpected parsed targets: %+v", targets)
	}

	agg := overview.NewAggregator(targets, 2*time.Second)
	handler := agg.Handler()

	// HTML view should link to the public URL, not the internal polling URL.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="https://komak-moshaver-factory.binux.tech"`) {
		t.Fatalf("expected public URL link in HTML, got:\n%s", body)
	}
	if strings.Contains(body, srv.URL) {
		t.Fatalf("internal polling URL %q should not be displayed when public_url is set", srv.URL)
	}

	// JSON view should expose both url and public_url.
	jsonReq := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	jsonRec := httptest.NewRecorder()
	handler.ServeHTTP(jsonRec, jsonReq)
	if jsonRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/overview status = %d, want 200", jsonRec.Code)
	}
	var summary overview.AgencySummary
	if err := json.Unmarshal(jsonRec.Body.Bytes(), &summary); err != nil {
		t.Fatalf("unmarshal overview JSON: %v", err)
	}
	if len(summary.Factories) != 1 || summary.Factories[0].PublicURL != "https://komak-moshaver-factory.binux.tech" {
		t.Fatalf("unexpected factory snapshot: %+v", summary.Factories)
	}

	// Invalid public_url must be rejected.
	if _, err := overview.ParseTargetsConfig([]byte(`[{"name":"bad","url":"http://127.0.0.1:8080","public_url":"javascript:alert(1)"}]`)); err == nil {
		t.Fatal("expected error for invalid public_url scheme, got nil")
	}
}
