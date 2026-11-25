package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// RoleOperator grants full dashboard and runtime mutation permissions.
	RoleOperator = "operator"
	// RoleHermes grants read and task submission permissions for the remote Hermes gateway.
	RoleHermes = "hermes"

	// ActorTypeHuman identifies a human operator in audit events.
	ActorTypeHuman = "human"
	// ActorTypePlugin identifies a plugin/integration actor (such as Hermes) in audit events.
	ActorTypePlugin = "plugin"

	sessionCookieName       = "factory_session"
	oauthStateCookieName    = "factory_oauth_state"
	defaultSessionTTL       = 24 * time.Hour
	defaultGitHubAPIBase    = "https://api.github.com"
	defaultGitHubOAuthBase  = "https://github.com"
	oauthHTTPTimeout        = 10 * time.Second
	oauthStateMaxAgeSeconds = 600
	maxOAuthBodyBytes       = 1 << 20
)

// Principal represents the authenticated actor attached to a request context.
type Principal struct {
	ActorType string `json:"actor_type"`
	ActorID   string `json:"actor_id"`
	Role      string `json:"role"`
}

type principalContextKey struct{}

// WithPrincipal returns a copy of ctx with both Principal and Operator attached.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	ctx = context.WithValue(ctx, principalContextKey{}, p)
	ctx = context.WithValue(ctx, operatorContextKey{}, Operator{
		ActorID: p.ActorID,
		Role:    p.Role,
	})
	return ctx
}

// ActorFromContext retrieves the authenticated Principal from ctx,
// falling back cleanly to OperatorFromContext if only an Operator was stored.
func ActorFromContext(ctx context.Context) (Principal, bool) {
	if p, ok := ctx.Value(principalContextKey{}).(Principal); ok && strings.TrimSpace(p.ActorID) != "" {
		return p, true
	}
	if op, ok := ctx.Value(operatorContextKey{}).(Operator); ok && strings.TrimSpace(op.ActorID) != "" {
		return principalFromValues(op.ActorID, op.Role, strings.TrimSpace(op.Role) != ""), true
	}
	return Principal{}, false
}

// GitHubOAuthConfig configures optional GitHub OAuth operator login and signed session cookies.
type GitHubOAuthConfig struct {
	ClientID        string
	ClientSecret    string
	AllowedUsers    []string
	SessionSecret   []byte
	BaseURL         string
	GitHubAPIBase   string
	GitHubOAuthBase string
	HTTPClient      *http.Client
	CookieSecure    bool
	SessionTTL      time.Duration
	Now             func() time.Time
}

// AuthConfig configures static per-user Bearer tokens, optional GitHub OAuth session auth,
// and signed session cookies (shared by GitHub OAuth and WebAuthn passkeys).
type AuthConfig struct {
	Operators     map[string]Operator
	OperatorsJSON string
	GitHubOAuth   *GitHubOAuthConfig
	SessionSecret []byte
	SessionTTL    time.Duration
	CookieSecure  bool
	Now           func() time.Time
	EnableSession bool
	Logger        *slog.Logger
}

type principalTokenEntry struct {
	token     []byte
	principal Principal
}

type compiledAuth struct {
	tokens        []principalTokenEntry
	oauth         *GitHubOAuthConfig
	sessionSecret []byte
	sessionTTL    time.Duration
	cookieSecure  bool
	now           func() time.Time
	logger        *slog.Logger
}

func compileAuthConfig(cfg AuthConfig) *compiledAuth {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	var entries []principalTokenEntry
	switch {
	case cfg.Operators != nil:
		for tok, op := range cfg.Operators {
			if tok == "" || strings.TrimSpace(op.ActorID) == "" {
				continue
			}
			roleExplicit := strings.TrimSpace(op.Role) != ""
			entries = append(entries, principalTokenEntry{
				token:     []byte(tok),
				principal: principalFromValues(op.ActorID, op.Role, roleExplicit),
			})
		}
	case strings.TrimSpace(cfg.OperatorsJSON) != "":
		parsed, err := parseOperatorsWithRoles(cfg.OperatorsJSON)
		if err != nil {
			logger.Error("invalid OperatorsJSON provided to AuthConfig", "error", err)
		} else {
			for _, item := range parsed {
				entries = append(entries, principalTokenEntry{
					token:     []byte(item.token),
					principal: item.principal,
				})
			}
		}
	}

	sessionTTL := cfg.SessionTTL
	if sessionTTL <= 0 {
		sessionTTL = defaultSessionTTL
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	cookieSecure := cfg.CookieSecure

	var oauthCandidate *GitHubOAuthConfig
	if cfg.GitHubOAuth != nil &&
		strings.TrimSpace(cfg.GitHubOAuth.ClientID) != "" &&
		strings.TrimSpace(cfg.GitHubOAuth.ClientSecret) != "" {
		cp := *cfg.GitHubOAuth
		cp.ClientID = strings.TrimSpace(cp.ClientID)
		cp.ClientSecret = strings.TrimSpace(cp.ClientSecret)
		cp.BaseURL = strings.TrimRight(strings.TrimSpace(cp.BaseURL), "/")
		cp.GitHubAPIBase = strings.TrimRight(strings.TrimSpace(cp.GitHubAPIBase), "/")
		if cp.GitHubAPIBase == "" {
			cp.GitHubAPIBase = defaultGitHubAPIBase
		}
		cp.GitHubOAuthBase = strings.TrimRight(strings.TrimSpace(cp.GitHubOAuthBase), "/")
		if cp.GitHubOAuthBase == "" {
			cp.GitHubOAuthBase = defaultGitHubOAuthBase
		}
		if cp.HTTPClient == nil {
			cp.HTTPClient = &http.Client{Timeout: oauthHTTPTimeout}
		}
		if cp.SessionTTL <= 0 {
			cp.SessionTTL = sessionTTL
		}
		if cp.Now == nil {
			cp.Now = nowFn
		}
		sessionTTL = cp.SessionTTL
		nowFn = cp.Now
		if cp.CookieSecure || strings.HasPrefix(strings.ToLower(cp.BaseURL), "https://") {
			cookieSecure = true
		}
		oauthCandidate = &cp
	}

	var sessionSecret []byte
	switch {
	case oauthCandidate != nil && len(oauthCandidate.SessionSecret) > 0:
		sessionSecret = append([]byte(nil), oauthCandidate.SessionSecret...)
	case len(cfg.SessionSecret) > 0:
		sessionSecret = append([]byte(nil), cfg.SessionSecret...)
	case cfg.EnableSession || oauthCandidate != nil:
		generated := make([]byte, 32)
		if _, err := rand.Read(generated); err != nil {
			logger.Error("failed to generate random session secret; disabling session cookies", "error", err)
		} else {
			sessionSecret = generated
		}
	}

	var oauthCfg *GitHubOAuthConfig
	if oauthCandidate != nil && len(sessionSecret) > 0 {
		oauthCandidate.SessionSecret = sessionSecret
		oauthCfg = oauthCandidate
	}

	return &compiledAuth{
		tokens:        entries,
		oauth:         oauthCfg,
		sessionSecret: sessionSecret,
		sessionTTL:    sessionTTL,
		cookieSecure:  cookieSecure,
		now:           nowFn,
		logger:        logger,
	}
}

func (a *compiledAuth) githubOAuthEnabled() bool {
	return a != nil && a.oauth != nil
}

func (a *compiledAuth) authConfigured() bool {
	return a != nil && (len(a.tokens) > 0 || a.githubOAuthEnabled())
}

func (a *compiledAuth) sessionEnabled() bool {
	return a != nil && len(a.sessionSecret) > 0
}

func (a *compiledAuth) isActiveOperator(actorID string) bool {
	if a == nil {
		return false
	}
	clean := strings.TrimSpace(actorID)
	if clean == "" {
		return false
	}
	for _, entry := range a.tokens {
		if entry.principal.Role == RoleOperator && strings.EqualFold(strings.TrimSpace(entry.principal.ActorID), clean) {
			return true
		}
	}
	if a.oauth != nil {
		if _, ok := matchAllowedUser(clean, a.oauth.AllowedUsers); ok {
			return true
		}
	}
	return false
}

func (a *compiledAuth) nowTime() time.Time {
	if a != nil && a.now != nil {
		return a.now().UTC()
	}
	return time.Now().UTC()
}

func (a *compiledAuth) effectiveSessionTTL() time.Duration {
	if a != nil && a.sessionTTL > 0 {
		return a.sessionTTL
	}
	return defaultSessionTTL
}

func (a *compiledAuth) authenticateBearer(candidate string) (Principal, bool) {
	if a == nil || candidate == "" || len(a.tokens) == 0 {
		return Principal{}, false
	}
	candBytes := []byte(candidate)
	var matched Principal
	found := false
	for _, entry := range a.tokens {
		if subtle.ConstantTimeCompare(candBytes, entry.token) == 1 {
			matched = entry.principal
			found = true
		}
	}
	return matched, found
}

type sessionPayload struct {
	ActorID string `json:"actor_id"`
	Role    string `json:"role"`
	Exp     int64  `json:"exp"`
}

func (a *compiledAuth) authenticateRequest(r *http.Request) (Principal, bool) {
	if a == nil {
		return Principal{}, false
	}
	if authHeader := strings.TrimSpace(r.Header.Get("Authorization")); authHeader != "" {
		token, ok := extractBearerToken(authHeader)
		if !ok {
			return Principal{}, false
		}
		return a.authenticateBearer(token)
	}
	if len(a.sessionSecret) > 0 {
		if cookie, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(cookie.Value) != "" {
			if payload, ok := verifySessionToken(cookie.Value, a.sessionSecret, a.nowTime()); ok {
				return principalFromValues(payload.ActorID, payload.Role, true), true
			}
		}
	}
	return Principal{}, false
}

// AuthMiddleware authenticates requests using either a static Bearer token or a signed
// session cookie (GitHub OAuth or WebAuthn), attaching both Principal and Operator to the request context.
func AuthMiddleware(auth AuthConfig) func(http.Handler) http.Handler {
	compiled := compileAuthConfig(auth)
	return compiled.middleware()
}

func (a *compiledAuth) middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := a.authenticateRequest(r)
			if !ok {
				writeUnauthorized(w)
				return
			}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
		})
	}
}

// RequireRole enforces that the authenticated Principal holds the required role,
// returning 401 if unauthenticated or 403 Forbidden if the role does not match.
func RequireRole(role string) func(http.Handler) http.Handler {
	required := strings.TrimSpace(role)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := ActorFromContext(r.Context())
			if !ok {
				writeUnauthorized(w)
				return
			}
			if required != "" && p.Role != required {
				writeError(w, http.StatusForbidden, fmt.Sprintf("forbidden: %s role required", required))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

type parsedOperatorToken struct {
	token     string
	principal Principal
}

func parseOperatorsWithRoles(raw string) ([]parsedOperatorToken, error) {
	ops, err := ParseOperatorsJSON(raw)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}

	var entries map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
		return nil, err
	}

	out := make([]parsedOperatorToken, 0, len(ops))
	for tok, op := range ops {
		roleExplicit := false
		if rawVal, ok := entries[tok]; ok {
			v := bytes.TrimSpace(rawVal)
			if len(v) > 0 && v[0] == '{' {
				var obj map[string]json.RawMessage
				if err := json.Unmarshal(v, &obj); err == nil {
					if rawRole, hasRole := obj["role"]; hasRole {
						var roleStr string
						if err := json.Unmarshal(rawRole, &roleStr); err == nil && strings.TrimSpace(roleStr) != "" {
							roleExplicit = true
						}
					}
				}
			}
		}
		out = append(out, parsedOperatorToken{
			token:     tok,
			principal: principalFromValues(op.ActorID, op.Role, roleExplicit),
		})
	}
	return out, nil
}

func principalFromValues(actorID, role string, roleExplicit bool) Principal {
	actorID = strings.TrimSpace(actorID)
	role = strings.TrimSpace(role)
	if !roleExplicit || role == "" {
		if strings.HasPrefix(strings.ToLower(actorID), "hermes:") {
			role = RoleHermes
		} else {
			role = RoleOperator
		}
	}

	actorType := ActorTypeHuman
	if strings.EqualFold(role, RoleHermes) {
		role = RoleHermes
		actorType = ActorTypePlugin
	} else if strings.EqualFold(role, RoleOperator) {
		role = RoleOperator
		actorType = ActorTypeHuman
	}

	return Principal{
		ActorType: actorType,
		ActorID:   actorID,
		Role:      role,
	}
}

func signSessionToken(payload sessionPayload, secret []byte) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(encodedPayload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return encodedPayload + "." + sig, nil
}

func verifySessionToken(token string, secret []byte, now time.Time) (sessionPayload, bool) {
	if len(secret) == 0 {
		return sessionPayload{}, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return sessionPayload{}, false
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return sessionPayload{}, false
	}

	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(parts[0]))
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(sigBytes, expectedSig) {
		return sessionPayload{}, false
	}

	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return sessionPayload{}, false
	}
	var payload sessionPayload
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		return sessionPayload{}, false
	}
	if strings.TrimSpace(payload.ActorID) == "" || strings.TrimSpace(payload.Role) == "" {
		return sessionPayload{}, false
	}
	if payload.Exp <= now.UTC().Unix() {
		return sessionPayload{}, false
	}
	return payload, true
}

func loadGitHubOAuthFromEnv() *GitHubOAuthConfig {
	clientID := strings.TrimSpace(os.Getenv("FACTORY_GITHUB_OAUTH_CLIENT_ID"))
	clientSecret := strings.TrimSpace(os.Getenv("FACTORY_GITHUB_OAUTH_CLIENT_SECRET"))
	if clientID == "" || clientSecret == "" {
		return nil
	}

	var allowed []string
	for _, item := range strings.Split(os.Getenv("FACTORY_GITHUB_OAUTH_ALLOWED_USERS"), ",") {
		if u := strings.TrimSpace(item); u != "" {
			allowed = append(allowed, u)
		}
	}

	var secret []byte
	if s := strings.TrimSpace(os.Getenv("FACTORY_GITHUB_OAUTH_SESSION_SECRET")); s != "" {
		secret = []byte(s)
	}

	return &GitHubOAuthConfig{
		ClientID:        clientID,
		ClientSecret:    clientSecret,
		AllowedUsers:    allowed,
		SessionSecret:   secret,
		BaseURL:         strings.TrimSpace(os.Getenv("FACTORY_GITHUB_OAUTH_BASE_URL")),
		GitHubAPIBase:   strings.TrimSpace(os.Getenv("FACTORY_GITHUB_OAUTH_API_BASE")),
		GitHubOAuthBase: strings.TrimSpace(os.Getenv("FACTORY_GITHUB_OAUTH_BASE")),
	}
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	p, ok := ActorFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleGitHubLogin(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil || s.auth.oauth == nil {
		writeError(w, http.StatusNotFound, "github oauth not configured")
		return
	}
	oauth := s.auth.oauth

	state, err := randomOAuthState()
	if err != nil {
		s.logger.Error("failed to generate OAuth state", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to initiate github oauth")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    state,
		Path:     "/",
		MaxAge:   oauthStateMaxAgeSeconds,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isCookieSecure(oauth, r),
	})

	redirectURI := oauthCallbackURL(oauth, r)
	q := url.Values{}
	q.Set("client_id", oauth.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", "read:user")
	q.Set("state", state)

	target := oauth.GitHubOAuthBase + "/login/oauth/authorize?" + q.Encode()
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Server) handleGitHubCallback(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil || s.auth.oauth == nil {
		writeError(w, http.StatusNotFound, "github oauth not configured")
		return
	}
	oauth := s.auth.oauth

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		writeError(w, http.StatusBadRequest, "missing oauth code")
		return
	}

	stateCookie, err := r.Cookie(oauthStateCookieName)
	queryState := r.URL.Query().Get("state")
	if err != nil || stateCookie.Value == "" || queryState == "" || subtle.ConstantTimeCompare([]byte(queryState), []byte(stateCookie.Value)) != 1 {
		writeError(w, http.StatusBadRequest, "invalid or missing oauth state")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oauthStateCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isCookieSecure(oauth, r),
	})

	accessToken, err := exchangeGitHubOAuthCode(r.Context(), oauth, code, oauthCallbackURL(oauth, r))
	if err != nil {
		s.logger.Warn("github oauth token exchange failed", "error", err)
		writeError(w, http.StatusUnauthorized, fmt.Sprintf("github oauth exchange failed: %v", err))
		return
	}

	login, err := fetchGitHubUserLogin(r.Context(), oauth, accessToken)
	if err != nil {
		s.logger.Warn("github oauth user lookup failed", "error", err)
		writeError(w, http.StatusBadGateway, fmt.Sprintf("github user lookup failed: %v", err))
		return
	}

	matchedActor, allowed := matchAllowedUser(login, oauth.AllowedUsers)
	if !allowed {
		s.logger.Warn("rejected non-allowlisted GitHub OAuth login", "github_login", login)
		writeError(w, http.StatusForbidden, fmt.Sprintf("forbidden: GitHub user %q is not allowlisted", login))
		return
	}

	if err := s.issueSessionCookie(w, r, matchedActor, RoleOperator); err != nil {
		s.logger.Error("failed to sign session cookie", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create session")
		return
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

// WebAuthnEnabled reports whether WebAuthn passkey authentication is enabled
// (requires an initialized store and at least one configured authentication provider).
func (s *Server) WebAuthnEnabled() bool {
	return s != nil && s.store != nil && s.auth != nil && s.auth.authConfigured()
}

func (s *Server) issueSessionCookie(w http.ResponseWriter, r *http.Request, actorID, role string) error {
	if s.auth == nil || len(s.auth.sessionSecret) == 0 {
		return errors.New("session secret not configured")
	}
	now := s.auth.nowTime()
	ttl := s.auth.effectiveSessionTTL()
	exp := now.Add(ttl)
	signedToken, err := signSessionToken(sessionPayload{
		ActorID: actorID,
		Role:    role,
		Exp:     exp.Unix(),
	}, s.auth.sessionSecret)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    signedToken,
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(ttl.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSessionCookieSecure(r),
	})
	return nil
}

func (s *Server) isSessionCookieSecure(r *http.Request) bool {
	if s.auth != nil {
		if s.auth.cookieSecure {
			return true
		}
		if s.auth.oauth != nil && isCookieSecure(s.auth.oauth, r) {
			return true
		}
	}
	if r != nil {
		if r.TLS != nil {
			return true
		}
		if strings.EqualFold(firstCommaValue(r.Header.Get("X-Forwarded-Proto")), "https") {
			return true
		}
	}
	return false
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSessionCookieSecure(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func exchangeGitHubOAuthCode(ctx context.Context, oauth *GitHubOAuthConfig, code, redirectURI string) (string, error) {
	form := url.Values{}
	form.Set("client_id", oauth.ClientID)
	form.Set("client_secret", oauth.ClientSecret)
	form.Set("code", code)
	if redirectURI != "" {
		form.Set("redirect_uri", redirectURI)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, oauth.GitHubOAuthBase+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := oauth.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthBodyBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d from token endpoint", resp.StatusCode)
	}

	var parsed struct {
		AccessToken      string `json:"access_token"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("decode token response: %w", err)
	}
	if parsed.Error != "" {
		return "", fmt.Errorf("%s: %s", parsed.Error, parsed.ErrorDescription)
	}
	if strings.TrimSpace(parsed.AccessToken) == "" {
		return "", errors.New("empty access_token in response")
	}
	return parsed.AccessToken, nil
}

func fetchGitHubUserLogin(ctx context.Context, oauth *GitHubOAuthConfig, accessToken string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, oauth.GitHubAPIBase+"/user", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "software-factory")

	resp, err := oauth.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthBodyBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d from github user endpoint", resp.StatusCode)
	}

	var user struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(raw, &user); err != nil {
		return "", fmt.Errorf("decode github user: %w", err)
	}
	if strings.TrimSpace(user.Login) == "" {
		return "", errors.New("github user login is empty")
	}
	return user.Login, nil
}

func matchAllowedUser(login string, allowed []string) (string, bool) {
	clean := strings.TrimSpace(login)
	if clean == "" {
		return "", false
	}
	for _, candidate := range allowed {
		c := strings.TrimSpace(candidate)
		if c != "" && strings.EqualFold(clean, c) {
			return c, true
		}
	}
	return "", false
}

func oauthCallbackURL(oauth *GitHubOAuthConfig, r *http.Request) string {
	if oauth != nil && oauth.BaseURL != "" {
		return oauth.BaseURL + "/api/v1/auth/github/callback"
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if r.Host == "" {
		return "/api/v1/auth/github/callback"
	}
	return scheme + "://" + r.Host + "/api/v1/auth/github/callback"
}

func isCookieSecure(oauth *GitHubOAuthConfig, r *http.Request) bool {
	if oauth != nil {
		if oauth.CookieSecure {
			return true
		}
		if strings.HasPrefix(strings.ToLower(oauth.BaseURL), "https://") {
			return true
		}
	}
	return r != nil && r.TLS != nil
}

func randomOAuthState() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
