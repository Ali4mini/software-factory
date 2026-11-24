package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/config"
)

func setupEditableConfigServer(t *testing.T, onUpdated func(*config.Config)) (*Server, string, *config.Config) {
	t.Helper()
	st := openTestStore(t)
	cfg := testControlPlaneConfig()
	cfg.Sandbox.DevcontainerDir = ".devcontainer"
	cfg.Sandbox.WorkDir = "/workspace"
	cfg.Sandbox.IOWeight = 100
	cfg.Sandbox.StepTimeout = 15 * time.Minute
	cfg.Verify.Test = "go test ./..."
	cfg.Verify.Lint = "golangci-lint run"
	cfg.Crew.MaxRoundsPerTier = 2
	cfg.Crew.Planner = config.RoleConfig{
		Plugin:  "builtin/planner",
		Harness: "claude-code",
		Tiers:   []config.ModelTier{{Model: "claude-sonnet-4-6"}},
	}
	cfg.Crew.Reviewer = config.RoleConfig{
		Plugin:  "builtin/reviewer",
		Harness: "claude-code",
		Tiers:   []config.ModelTier{{Model: "claude-sonnet-4-6"}},
	}
	cfg.Crew.Release = config.RoleConfig{
		Plugin:      "builtin/release",
		AutoMerge:   true,
		MergeMethod: "squash",
	}
	cfg.RiskPolicy = config.RiskPolicy{
		Paths:              []string{"internal/auth/**"},
		Labels:             []string{"security"},
		MaxFilesChanged:    10,
		MaxLinesChanged:    400,
		HonorAgentRiskFlag: true,
	}
	cfg.Retro = config.RetroConfig{
		Enabled:        true,
		Plugin:         "builtin/retro",
		Harness:        "claude-code",
		Model:          "claude-sonnet-4-6",
		ScanCron:       "0 2 * * *",
		PRCron:         "0 3 * * 1",
		MaxPRsPerWeek:  3,
		MinOccurrences: 3,
		CoreRepo:       "Ali4mini/software-factory",
	}
	cfg.Preemption = config.PreemptionConfig{
		Enabled:           true,
		PollInterval:      10 * time.Second,
		MaxLoadAvgRatio:   0.85,
		MinFreeMemMB:      1024,
		CIProcessPatterns: []string{"Runner.Worker"},
		CILockFiles:       []string{"/var/run/ci-active.lock"},
	}

	cfgPath := filepath.Join(t.TempDir(), "factory.yaml")
	if err := config.Write(cfgPath, cfg); err != nil {
		t.Fatalf("seed factory.yaml: %v", err)
	}

	srv := NewServer(ServerDeps{
		Config:          cfg,
		ConfigPath:      cfgPath,
		Store:           st,
		OnConfigUpdated: onUpdated,
		OperatorsJSON: `{
			"tok-op": {"actor_id": "alireza", "role": "operator"},
			"tok-viewer": {"actor_id": "bob", "role": "viewer"},
			"tok-hermes": {"actor_id": "hermes:demo", "role": "hermes"}
		}`,
	})
	return srv, cfgPath, cfg
}

func TestPutConfig_UpdatesEditableSectionsPersistsAndAudits(t *testing.T) {
	var callbackCfg *config.Config
	srv, cfgPath, _ := setupEditableConfigServer(t, func(updated *config.Config) {
		callbackCfg = updated
	})

	// GET /api/v1/config should report editable: true, read_only: false.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/config: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var got ConfigResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode GET response: %v", err)
		}
		if got.ReadOnly || !got.Editable {
			t.Fatalf("expected ReadOnly=false, Editable=true, got %+v", got)
		}
	}

	updateBody := `{
		"project": {
			"name": "demo-app",
			"repo": "acme/demo-app",
			"default_branch": "main",
			"branch_prefix": "auto/",
			"trigger_label": "run-factory",
			"waiting_label": "waiting-human",
			"risky_label": "needs-review"
		},
		"sandbox": {
			"devcontainer_dir": ".devcontainer",
			"image": "golang:1.24",
			"cpu_limit": "4.0",
			"memory_limit": "8g",
			"io_weight": 250,
			"work_dir": "/workspace",
			"step_timeout": "25m"
		},
		"verify": {
			"build": "go build ./...",
			"test": "go test -race ./...",
			"lint": "golangci-lint run ./...",
			"custom": [{"name": "vet", "command": "go vet ./..."}]
		},
		"crew": {
			"max_rounds_per_tier": 3,
			"planner": {
				"plugin": "builtin/planner",
				"harness": "codex",
				"tiers": [{"model": "gpt-5.3-codex"}]
			},
			"coder": {
				"plugin": "builtin/coder",
				"harness": "claude-code",
				"tiers": [
					{"model": "claude-sonnet-4-6"},
					{"model": "claude-opus-4-6", "harness": "claude-code"}
				]
			},
			"reviewer": {
				"plugin": "builtin/reviewer",
				"harness": "opencode",
				"tiers": [{"model": "deepseek-reasoner"}]
			},
			"release": {
				"plugin": "builtin/release",
				"auto_merge": false,
				"merge_method": "rebase"
			}
		},
		"retro": {
			"enabled": true,
			"plugin": "builtin/retro",
			"harness": "pi",
			"model": "deepseek-chat",
			"scan_cron": "0 4 * * *",
			"pr_cron": "0 5 * * 1",
			"max_prs_per_week": 5,
			"min_occurrences": 4,
			"core_repo": "Ali4mini/software-factory"
		},
		"preemption": {
			"enabled": true,
			"poll_interval": "15s",
			"max_load_avg_ratio": 0.75,
			"min_free_mem_mb": 2048,
			"ci_process_patterns": ["Runner.Worker", "act_runner"],
			"ci_lock_files": ["/var/run/ci-active.lock"]
		},
		"plugins": [
			{
				"name": "github",
				"source": "builtin://github",
				"config": {"token": "${FACTORY_GITHUB_TOKEN}", "retries": 5}
			}
		]
	}`

	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(updateBody))
	req.Header.Set("Authorization", "Bearer tok-op")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/config: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var putResp ConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &putResp); err != nil {
		t.Fatalf("decode PUT response: %v", err)
	}
	if putResp.Config == nil {
		t.Fatal("expected non-nil Config in PUT response")
	}
	for _, sec := range []string{"project", "sandbox", "verify", "crew", "retro", "preemption", "plugins"} {
		if !slices.Contains(putResp.ChangedSections, sec) {
			t.Errorf("expected section %q in ChangedSections, got %v", sec, putResp.ChangedSections)
		}
	}
	for _, rf := range []string{"plugins", "retro.scan_cron", "retro.pr_cron", "preemption.poll_interval"} {
		if !slices.Contains(putResp.RestartRequired, rf) {
			t.Errorf("expected %q in RestartRequired, got %v", rf, putResp.RestartRequired)
		}
	}

	// Verify OnConfigUpdated callback fired with updated values.
	if callbackCfg == nil {
		t.Fatal("expected OnConfigUpdated callback to be called")
	}
	if callbackCfg.Sandbox.CPULimit != "4.0" || callbackCfg.Sandbox.StepTimeout != 25*time.Minute {
		t.Fatalf("unexpected callback sandbox config: %+v", callbackCfg.Sandbox)
	}
	if callbackCfg.Crew.Coder.Tiers[1].Model != "claude-opus-4-6" {
		t.Fatalf("unexpected callback coder tiers: %+v", callbackCfg.Crew.Coder.Tiers)
	}

	// Verify factory.yaml on disk is valid YAML and reloads cleanly via config.Load.
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after PUT failed: %v", err)
	}
	if reloaded.Project.BranchPrefix != "auto/" || reloaded.Project.TriggerLabel != "run-factory" {
		t.Fatalf("unexpected reloaded project: %+v", reloaded.Project)
	}
	if reloaded.Sandbox.StepTimeout != 25*time.Minute || reloaded.Sandbox.MemoryLimit != "8g" {
		t.Fatalf("unexpected reloaded sandbox: %+v", reloaded.Sandbox)
	}
	if reloaded.Verify.Test != "go test -race ./..." || len(reloaded.Verify.Custom) != 1 {
		t.Fatalf("unexpected reloaded verify: %+v", reloaded.Verify)
	}
	if reloaded.Crew.MaxRoundsPerTier != 3 || reloaded.Crew.Release.MergeMethod != "rebase" || reloaded.Crew.Release.AutoMerge {
		t.Fatalf("unexpected reloaded crew: %+v", reloaded.Crew)
	}
	if reloaded.Retro.Harness != "pi" || reloaded.Retro.MaxPRsPerWeek != 5 {
		t.Fatalf("unexpected reloaded retro: %+v", reloaded.Retro)
	}
	if reloaded.Preemption.PollInterval != 15*time.Second || reloaded.Preemption.MinFreeMemMB != 2048 {
		t.Fatalf("unexpected reloaded preemption: %+v", reloaded.Preemption)
	}
	// risk_policy must remain strictly untouched.
	if len(reloaded.RiskPolicy.Paths) != 1 || reloaded.RiskPolicy.Paths[0] != "internal/auth/**" || reloaded.RiskPolicy.MaxFilesChanged != 10 {
		t.Fatalf("risk_policy unexpectedly changed: %+v", reloaded.RiskPolicy)
	}

	// Verify subsequent GET /api/v1/config reflects updated config.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET after PUT: expected 200, got %d", rec.Code)
		}
		var got ConfigResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode GET after PUT: %v", err)
		}
		if got.Config.Verify.Test != "go test -race ./..." || got.Config.Crew.Planner.Harness != "codex" {
			t.Fatalf("GET after PUT did not reflect updates: %+v", got.Config)
		}
	}

	// Verify config_updated audit event recorded with actor, sections, and sanitized old/new.
	events, err := srv.store.ListEvents(context.Background(), "", 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	found := false
	for _, ev := range events {
		if ev.EventType != "config_updated" {
			continue
		}
		found = true
		if ev.ActorID != "alireza" {
			t.Errorf("expected actor_id=alireza, got %q", ev.ActorID)
		}
		for _, leaked := range []string{"ghp_superSecretTokenValue123", "sk-literal-secret-999", "do-not-leak-me"} {
			if strings.Contains(ev.PayloadJSON, leaked) {
				t.Fatalf("audit event leaked secret %q: %s", leaked, ev.PayloadJSON)
			}
		}
		var payload struct {
			Sections []string                  `json:"sections"`
			Changes  map[string]map[string]any `json:"changes"`
		}
		if err := json.Unmarshal([]byte(ev.PayloadJSON), &payload); err != nil {
			t.Fatalf("decode audit payload: %v", err)
		}
		if len(payload.Sections) != 7 {
			t.Fatalf("expected 7 changed sections in audit event, got %v", payload.Sections)
		}
		if _, ok := payload.Changes["crew"]["old"]; !ok {
			t.Fatalf("expected old value in crew audit diff: %s", ev.PayloadJSON)
		}
		if _, ok := payload.Changes["crew"]["new"]; !ok {
			t.Fatalf("expected new value in crew audit diff: %s", ev.PayloadJSON)
		}
	}
	if !found {
		t.Fatal("expected config_updated audit event in store")
	}
}

func TestPutConfig_RejectsRiskPolicyModificationServerSide(t *testing.T) {
	srv, cfgPath, origCfg := setupEditableConfigServer(t, nil)
	origBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		body string
	}{
		{
			name: "modify paths",
			body: `{"risk_policy": {"paths": [], "labels": ["security"], "max_files_changed": 10, "max_lines_changed": 400, "honor_agent_risk_flag": true}}`,
		},
		{
			name: "modify labels",
			body: `{"risk_policy": {"paths": ["internal/auth/**"], "labels": [], "max_files_changed": 10, "max_lines_changed": 400, "honor_agent_risk_flag": true}}`,
		},
		{
			name: "modify max_files_changed",
			body: `{"risk_policy": {"paths": ["internal/auth/**"], "labels": ["security"], "max_files_changed": 999, "max_lines_changed": 400, "honor_agent_risk_flag": true}}`,
		},
		{
			name: "modify max_lines_changed",
			body: `{"risk_policy": {"paths": ["internal/auth/**"], "labels": ["security"], "max_files_changed": 10, "max_lines_changed": 9999, "honor_agent_risk_flag": true}}`,
		},
		{
			name: "disable honor_agent_risk_flag",
			body: `{"risk_policy": {"paths": ["internal/auth/**"], "labels": ["security"], "max_files_changed": 10, "max_lines_changed": 400, "honor_agent_risk_flag": false}}`,
		},
		{
			name: "null risk_policy",
			body: `{"risk_policy": null}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(tc.body))
			req.Header.Set("Authorization", "Bearer tok-op")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 Forbidden for %s, got %d: %s", tc.name, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "risk_policy") {
				t.Fatalf("expected error message naming risk_policy, got: %s", rec.Body.String())
			}
			afterBytes, _ := os.ReadFile(cfgPath)
			if string(origBytes) != string(afterBytes) {
				t.Fatalf("factory.yaml was modified after rejected %s", tc.name)
			}
			if !riskPoliciesEqual(srv.currentConfig().RiskPolicy, origCfg.RiskPolicy) {
				t.Fatalf("in-memory risk_policy changed after rejected %s", tc.name)
			}
		})
	}

	// Sending unchanged risk_policy alongside an editable change is allowed and leaves risk_policy untouched.
	unchangedBody := `{
		"verify": {"test": "go test -v ./...", "lint": "golangci-lint run"},
		"risk_policy": {
			"paths": ["internal/auth/**"],
			"labels": ["security"],
			"max_files_changed": 10,
			"max_lines_changed": 400,
			"honor_agent_risk_flag": true
		}
	}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(unchangedBody))
	req.Header.Set("Authorization", "Bearer tok-op")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when risk_policy is unchanged, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutConfig_RejectsInvalidConfigAndPreservesFile(t *testing.T) {
	srv, cfgPath, _ := setupEditableConfigServer(t, nil)
	origBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		body string
	}{
		{
			name: "unknown harness",
			body: `{"crew": {"max_rounds_per_tier": 2, "planner": {"plugin": "builtin/planner", "harness": "bogus", "tiers": [{"model": "m1"}]}, "coder": {"plugin": "builtin/coder", "harness": "claude-code", "tiers": [{"model": "m1"}]}, "reviewer": {"plugin": "builtin/reviewer", "harness": "claude-code", "tiers": [{"model": "m1"}]}, "release": {"plugin": "builtin/release", "merge_method": "squash"}}}`,
		},
		{
			name: "empty model",
			body: `{"crew": {"max_rounds_per_tier": 2, "planner": {"plugin": "builtin/planner", "harness": "claude-code", "tiers": [{"model": ""}]}, "coder": {"plugin": "builtin/coder", "harness": "claude-code", "tiers": [{"model": "m1"}]}, "reviewer": {"plugin": "builtin/reviewer", "harness": "claude-code", "tiers": [{"model": "m1"}]}, "release": {"plugin": "builtin/release", "merge_method": "squash"}}}`,
		},
		{
			name: "negative step_timeout",
			body: `{"sandbox": {"devcontainer_dir": ".devcontainer", "cpu_limit": "2.0", "memory_limit": "4g", "io_weight": 100, "work_dir": "/workspace", "step_timeout": "-5m"}}`,
		},
		{
			name: "empty verify test",
			body: `{"verify": {"test": "", "lint": "golangci-lint run"}}`,
		},
		{
			name: "unknown top-level field",
			body: `{"unknown_section": {}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(tc.body))
			req.Header.Set("Authorization", "Bearer tok-op")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 Bad Request for %s, got %d: %s", tc.name, rec.Code, rec.Body.String())
			}
			afterBytes, _ := os.ReadFile(cfgPath)
			if string(origBytes) != string(afterBytes) {
				t.Fatalf("factory.yaml was modified after invalid %s", tc.name)
			}
		})
	}
}

func TestPutConfig_EnforcesAuthAndOperatorRole(t *testing.T) {
	srv, _, _ := setupEditableConfigServer(t, nil)
	body := `{"verify": {"test": "go test ./...", "lint": "golangci-lint run"}}`

	// Unauthenticated -> 401
	{
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated PUT: expected 401, got %d", rec.Code)
		}
	}

	// Viewer -> 403
	{
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer tok-viewer")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("viewer PUT: expected 403, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// Hermes -> 403
	{
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer tok-hermes")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("hermes PUT: expected 403, got %d: %s", rec.Code, rec.Body.String())
		}
	}
}

func TestPutConfig_PreservesRedactedPluginSecretsOnRoundTrip(t *testing.T) {
	srv, cfgPath, _ := setupEditableConfigServer(t, nil)

	// Fetch sanitized config via GET.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	getReq.Header.Set("Authorization", "Bearer tok-op")
	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET: expected 200, got %d", getRec.Code)
	}
	var got ConfigResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET: %v", err)
	}

	// Round-trip plugins (which contain [REDACTED]) while editing verify.test.
	payload := map[string]any{
		"verify":  map[string]any{"test": "go test -count=1 ./...", "lint": "golangci-lint run"},
		"plugins": got.Config.Plugins,
	}
	raw, _ := json.Marshal(payload)
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(raw))
	putReq.Header.Set("Authorization", "Bearer tok-op")
	putRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT round-trip: expected 200, got %d: %s", putRec.Code, putRec.Body.String())
	}

	// Disk must still have original plugin secrets, NOT "[REDACTED]".
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load after round-trip: %v", err)
	}
	if reloaded.Plugins[0].Config["token"] != "ghp_superSecretTokenValue123" {
		t.Fatalf("expected original github token preserved on disk, got %v", reloaded.Plugins[0].Config["token"])
	}
	if reloaded.Plugins[1].Config["api_key"] != "sk-literal-secret-999" {
		t.Fatalf("expected original api_key preserved on disk, got %v", reloaded.Plugins[1].Config["api_key"])
	}
	if !strings.Contains(reloaded.Plugins[1].Source, "topsecretpass") {
		t.Fatalf("expected original plugin source credentials preserved on disk, got %q", reloaded.Plugins[1].Source)
	}
}

func TestPutConfig_PreservesNestedURLCredentialsAndRejectsUnresolvedRedacted(t *testing.T) {
	srv, cfgPath, _ := setupEditableConfigServer(t, nil)

	// Seed a plugin with a credentialed webhook URL and a string slice containing a credentialed URL.
	srv.cfgMu.Lock()
	srv.cfg.Plugins[0].Config["webhook_url"] = "https://bot:hookSecret42@hooks.internal/notify"
	srv.cfg.Plugins[0].Config["mirror_urls"] = []string{"https://u:p@mirror.internal/a"}
	srv.cfg.Plugins[0].Config["retries"] = 3
	if err := config.Write(cfgPath, srv.cfg); err != nil {
		srv.cfgMu.Unlock()
		t.Fatal(err)
	}
	srv.cfgMu.Unlock()

	// GET sanitized config.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	getReq.Header.Set("Authorization", "Bearer tok-op")
	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET: expected 200, got %d", getRec.Code)
	}
	if strings.Contains(getRec.Body.String(), "hookSecret42") {
		t.Fatalf("GET leaked webhook URL credential: %s", getRec.Body.String())
	}
	var got ConfigResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET: %v", err)
	}

	// Round-trip sanitized plugins while editing only verify.test.
	payload := map[string]any{
		"verify": map[string]any{
			"test":   "go test -count=1 ./...",
			"lint":   "golangci-lint run",
			"custom": []any{}, // empty slice vs nil in original
		},
		"plugins": got.Config.Plugins,
	}
	raw, _ := json.Marshal(payload)
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(raw))
	putReq.Header.Set("Authorization", "Bearer tok-op")
	putRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT round-trip: expected 200, got %d: %s", putRec.Code, putRec.Body.String())
	}

	var putResp ConfigResponse
	if err := json.Unmarshal(putRec.Body.Bytes(), &putResp); err != nil {
		t.Fatalf("decode PUT: %v", err)
	}
	// No spurious plugins diff (int 3 vs float64 3, nil vs []) and no spurious restart_required.
	if !slices.Equal(putResp.ChangedSections, []string{"verify"}) {
		t.Fatalf("expected only [verify] changed, got %v", putResp.ChangedSections)
	}
	if len(putResp.RestartRequired) != 0 {
		t.Fatalf("expected empty restart_required, got %v", putResp.RestartRequired)
	}

	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load after round-trip: %v", err)
	}
	if reloaded.Plugins[0].Config["webhook_url"] != "https://bot:hookSecret42@hooks.internal/notify" {
		t.Fatalf("expected credentialed webhook_url preserved, got %v", reloaded.Plugins[0].Config["webhook_url"])
	}
	mirrors, ok := reloaded.Plugins[0].Config["mirror_urls"].([]any)
	if !ok || len(mirrors) != 1 || mirrors[0] != "https://u:p@mirror.internal/a" {
		t.Fatalf("expected credentialed mirror_urls preserved, got %#v", reloaded.Plugins[0].Config["mirror_urls"])
	}

	// Renamed/new plugin with unresolved [REDACTED] or %5BREDACTED%5D must be rejected with 400.
	origBytes, _ := os.ReadFile(cfgPath)
	for _, badBody := range []string{
		`{"plugins": [{"name": "renamed-plugin", "source": "https://%5BREDACTED%5D@github.com/acme/p.git"}]}`,
		`{"plugins": [{"name": "new-plugin", "source": "https://github.com/acme/p.git", "config": {"api_key": "[REDACTED]"}}]}`,
	} {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(badBody))
		req.Header.Set("Authorization", "Bearer tok-op")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for unresolved redacted placeholder, got %d: %s", rec.Code, rec.Body.String())
		}
		afterBytes, _ := os.ReadFile(cfgPath)
		if string(origBytes) != string(afterBytes) {
			t.Fatal("factory.yaml modified despite rejected redacted placeholder")
		}
	}
}

func TestPutConfig_ReportsAllRestartRequiredFields(t *testing.T) {
	srv, _, _ := setupEditableConfigServer(t, nil)

	body := `{
		"project": {
			"name": "renamed-app",
			"repo": "acme/demo-app",
			"default_branch": "main",
			"branch_prefix": "factory/",
			"trigger_label": "factory",
			"waiting_label": "factory:waiting-human",
			"risky_label": "factory:needs-human"
		},
		"retro": {
			"enabled": false,
			"plugin": "custom/retro",
			"harness": "claude-code",
			"model": "claude-sonnet-4-6",
			"scan_cron": "0 2 * * *",
			"pr_cron": "0 3 * * 1",
			"max_prs_per_week": 3,
			"min_occurrences": 3,
			"core_repo": "Ali4mini/software-factory"
		},
		"preemption": {
			"enabled": false,
			"poll_interval": "10s",
			"max_load_avg_ratio": 0.85,
			"min_free_mem_mb": 1024,
			"ci_process_patterns": ["Runner.Worker"],
			"ci_lock_files": ["/var/run/ci-active.lock"]
		}
	}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer tok-op")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp ConfigResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode PUT: %v", err)
	}
	for _, want := range []string{"project.name", "retro.enabled", "retro.plugin", "preemption.enabled"} {
		if !slices.Contains(resp.RestartRequired, want) {
			t.Errorf("expected %q in RestartRequired, got %v", want, resp.RestartRequired)
		}
	}
}

func TestPutConfig_SerializesConcurrentUpdatesEndToEnd(t *testing.T) {
	var (
		mu             sync.Mutex
		callbackOrders []string
	)
	srv, cfgPath, _ := setupEditableConfigServer(t, func(updated *config.Config) {
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		callbackOrders = append(callbackOrders, updated.Verify.Test)
		mu.Unlock()
	})

	const workers = 6
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		testCmd := "go test -run TestCase" + string(rune('A'+i))
		go func(cmd string) {
			defer wg.Done()
			raw, _ := json.Marshal(map[string]any{
				"verify": map[string]any{
					"test": cmd,
					"lint": "golangci-lint run",
				},
			})
			req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(raw))
			req.Header.Set("Authorization", "Bearer tok-op")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent PUT failed: %d %s", rec.Code, rec.Body.String())
			}
		}(testCmd)
	}
	wg.Wait()

	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load after concurrent PUTs: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(callbackOrders) != workers {
		t.Fatalf("expected %d callbacks, got %d", workers, len(callbackOrders))
	}
	lastCallback := callbackOrders[len(callbackOrders)-1]
	if lastCallback != reloaded.Verify.Test {
		t.Fatalf("callback order out of sync with disk: lastCallback=%q, disk=%q", lastCallback, reloaded.Verify.Test)
	}
	if srv.currentConfig().Verify.Test != reloaded.Verify.Test {
		t.Fatalf("in-memory config out of sync with disk: mem=%q, disk=%q", srv.currentConfig().Verify.Test, reloaded.Verify.Test)
	}
}
