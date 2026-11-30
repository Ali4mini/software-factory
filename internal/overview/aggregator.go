package overview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Ali4mini/software-factory/internal/api"
	"github.com/Ali4mini/software-factory/internal/store"
	"gopkg.in/yaml.v3"
)

const (
	defaultFactoryTimeout = 3 * time.Second
	maxFactoryRespBytes   = 4 << 20 // 4 MiB
	maxRecentRuns         = 10

	StatusOnline   = "online"
	StatusDegraded = "degraded"
	StatusOffline  = "offline"
)

// FactoryTarget configures one project factory endpoint polled by Aggregator.
// ReadOnlyToken is strictly write-only for outbound Authorization headers and is
// never serialized in JSON/YAML or emitted in logs/errors.
type FactoryTarget struct {
	Name          string `json:"name" yaml:"name"`
	URL           string `json:"url" yaml:"url"`
	PublicURL     string `json:"public_url,omitempty" yaml:"public_url,omitempty"`
	ReadOnlyToken string `json:"read_only_token,omitempty" yaml:"read_only_token,omitempty"`
}

type sanitizedTarget struct {
	Name      string `json:"name" yaml:"name"`
	URL       string `json:"url" yaml:"url"`
	PublicURL string `json:"public_url,omitempty" yaml:"public_url,omitempty"`
}

// MarshalJSON omits ReadOnlyToken so credentials are never serialized into responses.
func (t FactoryTarget) MarshalJSON() ([]byte, error) {
	return json.Marshal(sanitizedTarget{
		Name:      t.Name,
		URL:       sanitizeURL(t.URL),
		PublicURL: sanitizeURL(t.PublicURL),
	})
}

// MarshalYAML omits ReadOnlyToken so credentials are never serialized.
func (t FactoryTarget) MarshalYAML() (any, error) {
	return sanitizedTarget{
		Name:      t.Name,
		URL:       sanitizeURL(t.URL),
		PublicURL: sanitizeURL(t.PublicURL),
	}, nil
}

// String implements fmt.Stringer without exposing ReadOnlyToken.
func (t FactoryTarget) String() string {
	return fmt.Sprintf("FactoryTarget{Name:%q, URL:%q}", t.Name, sanitizeURL(t.URL))
}

// GoString implements fmt.GoStringer without exposing ReadOnlyToken.
func (t FactoryTarget) GoString() string {
	return t.String()
}

// LogValue implements slog.LogValuer without exposing ReadOnlyToken.
func (t FactoryTarget) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("name", t.Name),
		slog.String("url", sanitizeURL(t.URL)),
	)
}

// FactorySnapshot captures the latest read-only state fetched from one project factory.
type FactorySnapshot struct {
	Name              string      `json:"name"`
	URL               string      `json:"url"`
	PublicURL         string      `json:"public_url,omitempty"`
	Status            string      `json:"status"`
	Error             string      `json:"error,omitempty"`
	QueuePaused       bool        `json:"queue_paused"`
	Admitting         bool        `json:"admitting"`
	ActiveRuns        int         `json:"active_runs"`
	QueuedRuns        int         `json:"queued_runs"`
	WaitingHumanRuns  int         `json:"waiting_human_runs"`
	HeldForHumanRuns  int         `json:"held_for_human_runs"`
	RecentRuns        []store.Run `json:"recent_runs"`
	RetroPRs7d        int         `json:"retro_prs_7d"`
	RetroCapRemaining int         `json:"retro_cap_remaining"`
	LatencyMS         int64       `json:"latency_ms"`
}

// AgencySummary aggregates snapshots across all configured project factories.
// OnlineFactories counts reachable factories ("online" or "degraded");
// OfflineFactories counts unreachable factories ("offline").
type AgencySummary struct {
	GeneratedAt      time.Time         `json:"generated_at"`
	TotalFactories   int               `json:"total_factories"`
	OnlineFactories  int               `json:"online_factories"`
	OfflineFactories int               `json:"offline_factories"`
	ActiveRuns       int               `json:"active_runs"`
	QueuedRuns       int               `json:"queued_runs"`
	WaitingHumanRuns int               `json:"waiting_human_runs"`
	HeldForHumanRuns int               `json:"held_for_human_runs"`
	TotalRetroPRs7d  int               `json:"total_retro_prs_7d"`
	Factories        []FactorySnapshot `json:"factories"`
}

// Aggregator concurrently polls project factories over read-only HTTP endpoints
// with bounded per-factory timeouts and serves a strictly read-only overview UI/API.
type Aggregator struct {
	targets []FactoryTarget
	timeout time.Duration
	client  *http.Client
	tmpl    *template.Template
}

// NewAggregator constructs a read-only Aggregator for the given project targets.
// If timeout <= 0, a 3s per-factory timeout is used.
func NewAggregator(targets []FactoryTarget, timeout time.Duration) *Aggregator {
	if timeout <= 0 {
		timeout = defaultFactoryTimeout
	}
	copied := make([]FactoryTarget, len(targets))
	copy(copied, targets)

	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	return &Aggregator{
		targets: copied,
		timeout: timeout,
		client:  client,
		tmpl:    overviewHTMLTemplate,
	}
}

// Targets returns a defensive copy of configured targets (without exposing secrets in logs/JSON).
func (a *Aggregator) Targets() []FactoryTarget {
	out := make([]FactoryTarget, len(a.targets))
	copy(out, a.targets)
	return out
}

// Aggregate polls all configured factories concurrently and returns an AgencySummary
// preserving the exact configured order of targets.
func (a *Aggregator) Aggregate(ctx context.Context) AgencySummary {
	if ctx == nil {
		ctx = context.Background()
	}

	snapshots := make([]FactorySnapshot, len(a.targets))
	var wg sync.WaitGroup
	wg.Add(len(a.targets))
	for i, target := range a.targets {
		go func(idx int, tgt FactoryTarget) {
			defer wg.Done()
			snapshots[idx] = a.pollFactory(ctx, tgt)
		}(i, target)
	}
	wg.Wait()

	summary := AgencySummary{
		GeneratedAt:    time.Now().UTC(),
		TotalFactories: len(snapshots),
		Factories:      snapshots,
	}
	for _, snap := range snapshots {
		if snap.Status == StatusOffline {
			summary.OfflineFactories++
		} else {
			summary.OnlineFactories++
		}
		summary.ActiveRuns += snap.ActiveRuns
		summary.QueuedRuns += snap.QueuedRuns
		summary.WaitingHumanRuns += snap.WaitingHumanRuns
		summary.HeldForHumanRuns += snap.HeldForHumanRuns
		summary.TotalRetroPRs7d += snap.RetroPRs7d
	}
	return summary
}

func (a *Aggregator) pollFactory(ctx context.Context, target FactoryTarget) FactorySnapshot {
	start := time.Now()
	cleanURL := sanitizeURL(target.URL)
	name := strings.TrimSpace(target.Name)
	if name == "" {
		name = cleanURL
	}

	snap := FactorySnapshot{
		Name:       name,
		URL:        cleanURL,
		PublicURL:  sanitizeURL(target.PublicURL),
		Status:     StatusOffline,
		RecentRuns: []store.Run{},
	}

	baseURL, err := parseFactoryBaseURL(target.URL)
	if err != nil {
		snap.Error = sanitizeError(err, target.ReadOnlyToken, target.URL)
		snap.LatencyMS = time.Since(start).Milliseconds()
		return snap
	}

	fctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	var (
		runsRes  api.ListRunsResponse
		runsErr  error
		capRes   api.CapacityResponse
		capErr   error
		retroRes api.RetroStatusResponse
		retroErr error
	)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		runsErr = a.fetchJSON(fctx, baseURL, "/api/v1/runs", target.ReadOnlyToken, &runsRes)
	}()
	go func() {
		defer wg.Done()
		capErr = a.fetchJSON(fctx, baseURL, "/api/v1/capacity", target.ReadOnlyToken, &capRes)
	}()
	go func() {
		defer wg.Done()
		retroErr = a.fetchJSON(fctx, baseURL, "/api/v1/retro", target.ReadOnlyToken, &retroRes)
	}()
	wg.Wait()

	snap.LatencyMS = time.Since(start).Milliseconds()

	okCount := 0
	var errMsgs []string

	var runningFromList int
	if runsErr == nil {
		okCount++
		for _, run := range runsRes.Runs {
			switch run.Status {
			case "running":
				runningFromList++
			case "queued":
				snap.QueuedRuns++
			case "waiting_human":
				snap.WaitingHumanRuns++
			case "held_for_human":
				snap.HeldForHumanRuns++
			}
		}
		limit := len(runsRes.Runs)
		if limit > maxRecentRuns {
			limit = maxRecentRuns
		}
		if limit > 0 {
			snap.RecentRuns = make([]store.Run, limit)
			copy(snap.RecentRuns, runsRes.Runs[:limit])
		}
	} else {
		errMsgs = append(errMsgs, "runs: "+sanitizeError(runsErr, target.ReadOnlyToken, target.URL))
	}

	if capErr == nil {
		okCount++
		snap.QueuePaused = capRes.QueuePaused
		snap.Admitting = capRes.Preemption.Admitting
		snap.ActiveRuns = capRes.ActiveRuns
	} else {
		errMsgs = append(errMsgs, "capacity: "+sanitizeError(capErr, target.ReadOnlyToken, target.URL))
		if runsErr == nil {
			snap.ActiveRuns = runningFromList
		}
	}

	if retroErr == nil {
		okCount++
		snap.RetroPRs7d = retroRes.PRsUsedLast7d
		snap.RetroCapRemaining = retroRes.CapRemaining
	} else {
		errMsgs = append(errMsgs, "retro: "+sanitizeError(retroErr, target.ReadOnlyToken, target.URL))
	}

	switch okCount {
	case 3:
		snap.Status = StatusOnline
	case 0:
		snap.Status = StatusOffline
	default:
		snap.Status = StatusDegraded
	}
	if len(errMsgs) > 0 {
		snap.Error = strings.Join(errMsgs, "; ")
	}

	return snap
}

func (a *Aggregator) fetchJSON(ctx context.Context, baseURL *url.URL, path string, token string, out any) error {
	endpoint := *baseURL
	endpoint.Path = strings.TrimRight(baseURL.Path, "/") + path
	endpoint.RawQuery = ""
	endpoint.Fragment = ""

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if tok := strings.TrimSpace(token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFactoryRespBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode JSON: %w", err)
	}
	return nil
}

// Handler returns a strictly read-only http.Handler serving:
//   - GET /healthz
//   - GET /api/v1/overview
//   - GET /
//
// Any non-GET/HEAD method on any path is rejected with 405 Method Not Allowed
// and Allow: GET, HEAD (Principle P7).
func (a *Aggregator) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.handleHealthz)
	mux.HandleFunc("GET /api/v1/overview", a.handleOverviewJSON)
	mux.HandleFunc("GET /", a.handleOverviewHTML)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeJSON(w, r, http.StatusMethodNotAllowed, map[string]string{
				"error": "method not allowed: factory-overview is strictly read-only",
			})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *Aggregator) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, http.StatusOK, map[string]any{
		"status":    "ok",
		"read_only": true,
	})
}

func (a *Aggregator) handleOverviewJSON(w http.ResponseWriter, r *http.Request) {
	summary := a.Aggregate(r.Context())
	writeJSON(w, r, http.StatusOK, summary)
}

func (a *Aggregator) handleOverviewHTML(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	summary := a.Aggregate(r.Context())
	var buf bytes.Buffer
	if err := a.tmpl.Execute(&buf, summary); err != nil {
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "render overview page"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(buf.Bytes())
	}
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r != nil && r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func parseFactoryBaseURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty factory URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid factory URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported URL scheme %q (expected http or https)", u.Scheme)
	}
	if strings.TrimSpace(u.Host) == "" {
		return nil, errors.New("factory URL missing host")
	}
	u.User = nil
	return u, nil
}

func sanitizeURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	u.User = nil
	return strings.TrimRight(u.String(), "/")
}

func sanitizeError(err error, token string, rawURL string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if tok := strings.TrimSpace(token); tok != "" {
		msg = strings.ReplaceAll(msg, tok, "[REDACTED]")
	}
	if raw := strings.TrimSpace(rawURL); raw != "" {
		if u, parseErr := url.Parse(raw); parseErr == nil && u.User != nil {
			msg = strings.ReplaceAll(msg, u.User.String(), "[REDACTED]")
			if pass, hasPass := u.User.Password(); hasPass && pass != "" {
				msg = strings.ReplaceAll(msg, pass, "[REDACTED]")
			}
		}
	}
	return msg
}

// ParseTargetsConfig parses factory targets from either a JSON/YAML array of FactoryTarget
// or a config object containing a "targets" field.
func ParseTargetsConfig(raw []byte) ([]FactoryTarget, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}

	if trimmed[0] == '[' {
		var list []FactoryTarget
		if err := yaml.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("parse targets array: %w", err)
		}
		return validateTargets(list)
	}

	var list []FactoryTarget
	if err := yaml.Unmarshal(trimmed, &list); err == nil && len(list) > 0 {
		return validateTargets(list)
	}

	var doc struct {
		Targets []FactoryTarget `json:"targets" yaml:"targets"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(trimmed))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse targets config: %w", err)
	}
	return validateTargets(doc.Targets)
}

func validateTargets(targets []FactoryTarget) ([]FactoryTarget, error) {
	out := make([]FactoryTarget, 0, len(targets))
	for i, tgt := range targets {
		if strings.TrimSpace(tgt.URL) == "" {
			return nil, fmt.Errorf("target[%d] (%q): url is required", i, tgt.Name)
		}
		if _, err := parseFactoryBaseURL(tgt.URL); err != nil {
			return nil, fmt.Errorf("target[%d] (%q): %w", i, tgt.Name, err)
		}
		var cleanPublicURL string
		if strings.TrimSpace(tgt.PublicURL) != "" {
			if _, err := parseFactoryBaseURL(tgt.PublicURL); err != nil {
				return nil, fmt.Errorf("target[%d] (%q) public_url: %w", i, tgt.Name, err)
			}
			cleanPublicURL = sanitizeURL(tgt.PublicURL)
		}
		out = append(out, FactoryTarget{
			Name:          strings.TrimSpace(tgt.Name),
			URL:           sanitizeURL(tgt.URL),
			PublicURL:     cleanPublicURL,
			ReadOnlyToken: strings.TrimSpace(tgt.ReadOnlyToken),
		})
	}
	return out, nil
}

var overviewHTMLTemplate = template.Must(template.New("overview").Funcs(template.FuncMap{
	"isSafeURL": func(raw string) bool {
		u, err := url.Parse(strings.TrimSpace(raw))
		return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
	},
}).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Software Factory — Read-Only Agency Overview</title>
  <style>
    :root {
      color-scheme: dark;
      --bg: #0f1419;
      --card: #171e26;
      --border: #26313d;
      --text: #e6edf3;
      --muted: #8b949e;
      --green: #2ea043;
      --amber: #d29922;
      --red: #f85149;
      --link: #58a6ff;
    }
    body { margin: 0; font-family: system-ui, -apple-system, sans-serif; background: var(--bg); color: var(--text); }
    main { max-width: 1120px; margin: 0 auto; padding: 24px 16px 48px; }
    header { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: baseline; gap: 12px; margin-bottom: 20px; }
    h1 { font-size: 1.4rem; margin: 0; }
    .ro-pill { font-size: 0.75rem; text-transform: uppercase; letter-spacing: 0.06em; padding: 4px 10px; border-radius: 999px; border: 1px solid var(--border); color: var(--muted); }
    .stats { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 12px; margin-bottom: 24px; }
    .stat { background: var(--card); border: 1px solid var(--border); border-radius: 8px; padding: 12px 14px; }
    .stat-label { font-size: 0.78rem; color: var(--muted); }
    .stat-value { font-size: 1.45rem; font-weight: 600; margin-top: 4px; }
    .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(320px, 1fr)); gap: 16px; }
    .card { background: var(--card); border: 1px solid var(--border); border-radius: 10px; padding: 16px; }
    .card-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; margin-bottom: 10px; }
    .card-title { font-weight: 600; font-size: 1.05rem; }
    .badge { font-size: 0.75rem; font-weight: 600; padding: 2px 9px; border-radius: 999px; text-transform: lowercase; }
    .badge-online { background: rgba(46,160,67,0.18); color: #56d364; border: 1px solid rgba(46,160,67,0.4); }
    .badge-degraded { background: rgba(210,153,34,0.18); color: #e3b341; border: 1px solid rgba(210,153,34,0.4); }
    .badge-offline { background: rgba(248,81,73,0.18); color: #ff7b72; border: 1px solid rgba(248,81,73,0.4); }
    a { color: var(--link); text-decoration: none; }
    a:hover { text-decoration: underline; }
    .meta { font-size: 0.85rem; color: var(--muted); margin-bottom: 10px; word-break: break-all; }
    .kv { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 6px 12px; font-size: 0.88rem; }
    .err { margin-top: 10px; padding: 8px 10px; border-radius: 6px; background: rgba(248,81,73,0.1); border: 1px solid rgba(248,81,73,0.3); color: #ffa198; font-size: 0.82rem; word-break: break-word; }
    ul.runs { margin: 12px 0 0; padding-left: 18px; font-size: 0.84rem; color: var(--muted); }
    ul.runs li { margin: 3px 0; }
    .empty { color: var(--muted); font-size: 0.92rem; }
  </style>
</head>
<body>
  <main>
    <header>
      <div>
        <h1>Software Factory — Agency Overview</h1>
        <div class="meta">Generated at {{.GeneratedAt.Format "2006-01-02 15:04:05 UTC"}}</div>
      </div>
      <span class="ro-pill">Read-Only View</span>
    </header>

    <section class="stats">
      <div class="stat"><div class="stat-label">Factories</div><div class="stat-value">{{.TotalFactories}}</div></div>
      <div class="stat"><div class="stat-label">Online / Reachable</div><div class="stat-value">{{.OnlineFactories}}</div></div>
      <div class="stat"><div class="stat-label">Offline</div><div class="stat-value">{{.OfflineFactories}}</div></div>
      <div class="stat"><div class="stat-label">Active Runs</div><div class="stat-value">{{.ActiveRuns}}</div></div>
      <div class="stat"><div class="stat-label">Queued Runs</div><div class="stat-value">{{.QueuedRuns}}</div></div>
      <div class="stat"><div class="stat-label">Waiting Human</div><div class="stat-value">{{.WaitingHumanRuns}}</div></div>
      <div class="stat"><div class="stat-label">Held For Human</div><div class="stat-value">{{.HeldForHumanRuns}}</div></div>
      <div class="stat"><div class="stat-label">Retro PRs (7d)</div><div class="stat-value">{{.TotalRetroPRs7d}}</div></div>
    </section>

    {{if .Factories}}
    <section class="grid">
      {{range .Factories}}
      <article class="card">
        <div class="card-head">
          <div class="card-title">{{.Name}}</div>
          <span class="badge badge-{{.Status}}">{{.Status}}</span>
        </div>
        <div class="meta">
          {{$displayURL := .URL}}{{if .PublicURL}}{{$displayURL = .PublicURL}}{{end}}
          {{if isSafeURL $displayURL}}<a href="{{$displayURL}}" rel="noopener noreferrer">{{$displayURL}}</a>{{else}}{{$displayURL}}{{end}}
          · {{.LatencyMS}} ms
        </div>
        <div class="kv">
          <div>Active: <strong>{{.ActiveRuns}}</strong></div>
          <div>Queued: <strong>{{.QueuedRuns}}</strong></div>
          <div>Waiting Human: <strong>{{.WaitingHumanRuns}}</strong></div>
          <div>Held For Human: <strong>{{.HeldForHumanRuns}}</strong></div>
          <div>Admitting: <strong>{{.Admitting}}</strong></div>
          <div>Queue Paused: <strong>{{.QueuePaused}}</strong></div>
          <div>Retro PRs (7d): <strong>{{.RetroPRs7d}}</strong></div>
          <div>Retro Cap Left: <strong>{{.RetroCapRemaining}}</strong></div>
        </div>
        {{if .Error}}
        <div class="err">{{.Error}}</div>
        {{end}}
        {{if .RecentRuns}}
        <ul class="runs">
          {{range .RecentRuns}}
          <li>#{{.IssueNumber}} [{{.Status}}] {{.IssueTitle}}</li>
          {{end}}
        </ul>
        {{end}}
      </article>
      {{end}}
    </section>
    {{else}}
    <p class="empty">No project factories configured.</p>
    {{end}}
  </main>
</body>
</html>
`))
