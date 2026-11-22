package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
	"github.com/Ali4mini/software-factory/internal/retro"
	"github.com/Ali4mini/software-factory/internal/statemachine"
)

func TestAuth_SeparatesOperatorAndHermesRoles(t *testing.T) {
	st := openTestStore(t)
	plugins := &fakePlugins{
		createResult: statemachine.CreateIssueResult{
			IssueNumber: 77,
			URL:         "https://github.com/acme/demo-app/issues/77",
		},
		health: map[string]pluginhost.HealthStatus{
			"github": {OK: true, Detail: "ready"},
		},
	}
	sched := &fakeScheduler{}
	retroRunner := &fakeRetroRunner{
		summary: retro.RetroSummary{RunID: "retro-1", ClustersFound: 1},
	}

	srv := NewServer(ServerDeps{
		Config:      testRetroConfig(),
		Store:       st,
		Scheduler:   sched,
		Plugins:     plugins,
		RetroRunner: retroRunner,
		OperatorsJSON: `{
			"tok-alireza": {"actor_id": "alireza", "role": "operator"},
			"tok-partner": "partner",
			"tok-hermes-short": "hermes:demo-app",
			"tok-hermes-obj": {"actor_id": "hermes:other"},
			"tok-hermes-explicit": {"actor_id": "hermes-bot", "role": "hermes"}
		}`,
	})

	// 1. Public health endpoint succeeds without credentials.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/health without auth: expected 200, got %d", rec.Code)
		}
	}

	// 2. Unauthenticated requests to read & mutating endpoints return 401 when auth is configured.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/me", ""},
		{http.MethodGet, "/api/v1/runs", ""},
		{http.MethodGet, "/api/v1/knobs", ""},
		{http.MethodPost, "/api/v1/submit", `{"title":"No auth"}`},
		{http.MethodPatch, "/api/v1/knobs/concurrency", `{"value":2}`},
		{http.MethodPost, "/api/v1/queue/pause", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without auth: expected 401, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. GET /api/v1/me resolves accurate Principal for operator and all hermes token variants.
	for _, tc := range []struct {
		token     string
		wantID    string
		wantRole  string
		wantAtype string
	}{
		{"tok-alireza", "alireza", RoleOperator, ActorTypeHuman},
		{"tok-partner", "partner", RoleOperator, ActorTypeHuman},
		{"tok-hermes-short", "hermes:demo-app", RoleHermes, ActorTypePlugin},
		{"tok-hermes-obj", "hermes:other", RoleHermes, ActorTypePlugin},
		{"tok-hermes-explicit", "hermes-bot", RoleHermes, ActorTypePlugin},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/me (%s): expected 200, got %d: %s", tc.token, rec.Code, rec.Body.String())
		}
		var p Principal
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("decode /api/v1/me: %v", err)
		}
		if p.ActorID != tc.wantID || p.Role != tc.wantRole || p.ActorType != tc.wantAtype {
			t.Fatalf("GET /api/v1/me (%s): got %+v, want {ActorType:%q ActorID:%q Role:%q}", tc.token, p, tc.wantAtype, tc.wantID, tc.wantRole)
		}
	}

	// 4. Hermes token IS allowed on POST /api/v1/submit and GET read endpoints.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/submit", bytes.NewBufferString(`{"title":"Hermes submitted task"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-hermes-short")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("hermes POST /api/v1/submit: expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp SubmitResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode submit response: %v", err)
		}
		events, err := st.ListEvents(context.Background(), resp.RunID, 0)
		if err != nil {
			t.Fatalf("list events: %v", err)
		}
		if len(events) == 0 || events[0].ActorID != "hermes:demo-app" || events[0].ActorType != ActorTypePlugin {
			t.Fatalf("expected plugin/hermes:demo-app on run_submitted event, got %+v", events)
		}
	}

	for _, path := range []string{"/api/v1/runs", "/api/v1/knobs", "/api/v1/retro", "/api/v1/capacity"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer tok-hermes-short")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("hermes GET %s: expected 200, got %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	// 5. Hermes token MUST be rejected with 403 Forbidden on operator-only mutations (Review Focus #2).
	for _, tc := range []struct {
		token  string
		method string
		path   string
		body   string
	}{
		{"tok-hermes-short", http.MethodPatch, "/api/v1/knobs/concurrency", `{"value":2}`},
		{"tok-hermes-obj", http.MethodPost, "/api/v1/retro/run", `{"mode":"scan"}`},
		{"tok-hermes-explicit", http.MethodPost, "/api/v1/queue/pause", ``},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tc.token)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("hermes %s %s: expected 403 Forbidden, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 6. Operator token succeeds on all operator-only mutations.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPatch, "/api/v1/knobs/concurrency", `{"value":2}`},
		{http.MethodPost, "/api/v1/retro/run", `{"mode":"scan"}`},
		{http.MethodPost, "/api/v1/queue/pause", ``},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-alireza")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("operator %s %s: expected 200 OK, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestAuth_GitHubOAuthSessionResolvesAllowlistedActor(t *testing.T) {
	st := openTestStore(t)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	mockGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/login/oauth/access_token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			code := r.FormValue("code")
			w.Header().Set("Content-Type", "application/json")
			switch code {
			case "good-code":
				_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "gho_allowlisted"})
			case "case-code":
				_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "gho_case"})
			case "unlisted-code":
				_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "gho_stranger"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad_verification_code"})
			}
		case r.Method == http.MethodGet && r.URL.Path == "/user":
			w.Header().Set("Content-Type", "application/json")
			switch r.Header.Get("Authorization") {
			case "Bearer gho_allowlisted":
				_ = json.NewEncoder(w).Encode(map[string]string{"login": "alireza"})
			case "Bearer gho_case":
				_ = json.NewEncoder(w).Encode(map[string]string{"login": "Alireza"})
			case "Bearer gho_stranger":
				_ = json.NewEncoder(w).Encode(map[string]string{"login": "evil-user"})
			default:
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGH.Close()

	srv := NewServer(ServerDeps{
		Config: testConfig(),
		Store:  st,
		Auth: &AuthConfig{
			GitHubOAuth: &GitHubOAuthConfig{
				ClientID:        "gh-client-id",
				ClientSecret:    "gh-client-secret",
				AllowedUsers:    []string{"alireza", "partner"},
				SessionSecret:   []byte("0123456789abcdef0123456789abcdef"),
				BaseURL:         "http://factory.vpn.local:8080",
				GitHubAPIBase:   mockGH.URL,
				GitHubOAuthBase: mockGH.URL,
				HTTPClient:      mockGH.Client(),
				SessionTTL:      1 * time.Hour,
				Now:             func() time.Time { return now },
			},
		},
	})

	// 1. Login endpoint redirects to GitHub OAuth authorize URL and sets state cookie.
	var stateParam string
	var stateCookie *http.Cookie
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/login", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("GET /api/v1/auth/github/login: expected 302, got %d", rec.Code)
		}
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse redirect Location: %v", err)
		}
		if !strings.HasPrefix(loc.String(), mockGH.URL+"/login/oauth/authorize") {
			t.Fatalf("unexpected authorize redirect URL: %s", loc.String())
		}
		if loc.Query().Get("client_id") != "gh-client-id" {
			t.Fatalf("expected client_id=gh-client-id, got %q", loc.Query().Get("client_id"))
		}
		stateParam = loc.Query().Get("state")
		if stateParam == "" {
			t.Fatalf("expected non-empty state query param")
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == oauthStateCookieName {
				stateCookie = c
			}
		}
		if stateCookie == nil || !stateCookie.HttpOnly || stateCookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("expected HttpOnly SameSite=Lax %s cookie, got %+v", oauthStateCookieName, stateCookie)
		}
	}

	// 2. Mismatched, missing state param, or missing OAuth state cookie are all rejected with 400.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=good-code&state=wrong-state", nil)
		req.AddCookie(stateCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("mismatched OAuth state: expected 400, got %d", rec.Code)
		}
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=good-code&state="+url.QueryEscape(stateParam), nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("missing OAuth state cookie: expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=good-code", nil)
		req.AddCookie(stateCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("missing OAuth state query param: expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=good-code&state=", nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: ""})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("empty OAuth state cookie and query param: expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// 3. Non-allowlisted GitHub user gets 403 Forbidden and no session cookie.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=unlisted-code&state="+url.QueryEscape(stateParam), nil)
		req.AddCookie(stateCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-allowlisted GitHub user: expected 403 Forbidden, got %d: %s", rec.Code, rec.Body.String())
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName && c.Value != "" {
				t.Fatalf("expected no session cookie on 403 Forbidden, got %+v", c)
			}
		}
	}

	// 4. Allowlisted GitHub user (matched case-insensitively) gets signed session cookie and redirects to "/".
	var sessionCookie *http.Cookie
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/github/callback?code=case-code&state="+url.QueryEscape(stateParam), nil)
		req.AddCookie(stateCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("allowlisted GitHub callback: expected 302, got %d: %s", rec.Code, rec.Body.String())
		}
		if loc := rec.Header().Get("Location"); loc != "/" {
			t.Fatalf("expected redirect to /, got %q", loc)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName {
				sessionCookie = c
			}
		}
		if sessionCookie == nil || sessionCookie.Value == "" {
			t.Fatalf("expected signed %s cookie", sessionCookieName)
		}
		if !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("expected HttpOnly SameSite=Lax session cookie, got %+v", sessionCookie)
		}
	}

	// 5. Session cookie authenticates GET /api/v1/me and operator mutations with actor_id="alireza".
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/me with session cookie: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var p Principal
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("decode /api/v1/me: %v", err)
		}
		if p != (Principal{ActorType: ActorTypeHuman, ActorID: "alireza", Role: RoleOperator}) {
			t.Fatalf("unexpected principal from OAuth session: %+v", p)
		}
	}

	{
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/knobs/concurrency", bytes.NewBufferString(`{"value":3}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH /api/v1/knobs/concurrency with OAuth session: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var ks KnobState
		if err := json.Unmarshal(rec.Body.Bytes(), &ks); err != nil {
			t.Fatalf("decode knob state: %v", err)
		}
		if ks.UpdatedBy != "alireza" || ks.Value != 3 {
			t.Fatalf("expected updated_by=alireza and value=3, got %+v", ks)
		}
	}

	// 6. Tampered session cookie is rejected with 401.
	{
		tampered := *sessionCookie
		tampered.Value = tampered.Value + "x"
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.AddCookie(&tampered)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("tampered session cookie: expected 401, got %d", rec.Code)
		}
	}

	// 6b. verifySessionToken rejects empty secret even if token was signed with empty secret.
	{
		tok, err := signSessionToken(sessionPayload{
			ActorID: "alireza",
			Role:    RoleOperator,
			Exp:     now.Add(time.Hour).Unix(),
		}, nil)
		if err != nil {
			t.Fatalf("sign with empty secret: %v", err)
		}
		if _, ok := verifySessionToken(tok, nil, now); ok {
			t.Fatalf("expected verifySessionToken to reject empty secret")
		}
	}

	// 7. Expired session cookie is rejected with 401.
	{
		now = now.Add(2 * time.Hour)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expired session cookie: expected 401, got %d", rec.Code)
		}
	}

	// 8. Logout clears session cookie.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/auth/logout: expected 200, got %d", rec.Code)
		}
		var cleared *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName {
				cleared = c
			}
		}
		if cleared == nil || cleared.MaxAge >= 0 {
			t.Fatalf("expected cleared %s cookie with MaxAge < 0, got %+v", sessionCookieName, cleared)
		}
	}
}

func TestAuth_ContextInterop(t *testing.T) {
	ctxWithPrincipal := WithPrincipal(context.Background(), Principal{
		ActorType: ActorTypeHuman,
		ActorID:   "partner",
		Role:      RoleOperator,
	})
	op, ok := OperatorFromContext(ctxWithPrincipal)
	if !ok || op.ActorID != "partner" || op.Role != RoleOperator {
		t.Fatalf("OperatorFromContext from Principal failed: %+v, ok=%v", op, ok)
	}

	ctxWithOp := context.WithValue(context.Background(), operatorContextKey{}, Operator{
		ActorID: "hermes:proj",
		Role:    RoleHermes,
	})
	p, ok := ActorFromContext(ctxWithOp)
	if !ok || p.ActorID != "hermes:proj" || p.Role != RoleHermes || p.ActorType != ActorTypePlugin {
		t.Fatalf("ActorFromContext from Operator failed: %+v, ok=%v", p, ok)
	}
}

func TestAuth_AllAPIRoutesFailClosedWithoutCredentialsOrConfiguredAuth(t *testing.T) {
	st := openTestStore(t)
	srvNoAuth := NewServer(ServerDeps{
		Config: testConfig(),
		Store:  st,
	})
	srvWithAuth := NewServer(ServerDeps{
		Config:        testConfig(),
		Store:         st,
		OperatorsJSON: `{"tok-op": {"actor_id": "alireza", "role": "operator"}}`,
	})

	protected := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/runs"},
		{http.MethodGet, "/api/v1/runs/run-1"},
		{http.MethodGet, "/api/v1/runs/run-1/events"},
		{http.MethodGet, "/api/v1/events/stream"},
		{http.MethodGet, "/api/v1/capacity"},
	}

	for _, tc := range protected {
		for label, srv := range map[string]*Server{"no-auth-configured": srvNoAuth, "auth-configured": srvWithAuth} {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s (%s) without credentials: expected 401 Unauthorized, got %d: %s", tc.method, tc.path, label, rec.Code, rec.Body.String())
			}
		}
	}

	// /api/v1/health stays public even with auth configured.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	rec := httptest.NewRecorder()
	srvWithAuth.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/health: expected 200, got %d", rec.Code)
	}
}
