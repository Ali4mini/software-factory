package llmproxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	maxJSONInspectBytes = 2 << 20   // 2 MiB cap for buffering JSON responses
	maxSSELineBytes     = 256 << 10 // 256 KiB cap per SSE line
)

// ProviderConfig describes an allowlisted upstream LLM API provider.
type ProviderConfig struct {
	BaseURL         string
	APIKey          string
	AuthHeader      string
	AuthPrefix      string
	InputCostPer1M  float64
	OutputCostPer1M float64
	ExtraHeaders    map[string]string
}

// Budget defines optional per-run token and USD spend caps (0 means unlimited).
type Budget struct {
	MaxTokens  int64
	MaxCostUSD float64
}

// UsageStats holds accumulated token and cost accounting for a run.
type UsageStats struct {
	RunID            string  `json:"run_id"`
	TokensIn         int64   `json:"tokens_in"`
	TokensOut        int64   `json:"tokens_out"`
	TotalTokens      int64   `json:"total_tokens"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
	RequestCount     int64   `json:"request_count"`
}

type resolvedProvider struct {
	name            string
	baseURL         *url.URL
	apiKey          string
	authHeader      string
	authPrefix      string
	inputCostPer1M  float64
	outputCostPer1M float64
	extraHeaders    map[string]string
}

type runToken struct {
	token   string
	runID   string
	budget  Budget
	revoked bool
}

type requestContextKey struct{}

type requestTarget struct {
	runID    string
	provider resolvedProvider
	restPath string
}

// Proxy is a factory-side HTTP reverse proxy that scopes per-run ephemeral tokens,
// enforces SSRF allowlists, injects real provider API keys, enforces budgets,
// and accounts for token/USD usage across JSON and streaming SSE responses.
type Proxy struct {
	mu           sync.RWMutex
	providers    map[string]resolvedProvider
	tokens       map[string]*runToken
	usage        map[string]*UsageStats
	reverseProxy *httputil.ReverseProxy
}

// NewProxy constructs a Proxy configured with the given allowlisted providers.
func NewProxy(providers map[string]ProviderConfig) *Proxy {
	resolved := make(map[string]resolvedProvider, len(providers))
	for rawName, cfg := range providers {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if name == "" {
			continue
		}
		parsedURL, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
		if err != nil || parsedURL == nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
			continue
		}

		authHeader := strings.TrimSpace(cfg.AuthHeader)
		authPrefix := cfg.AuthPrefix
		if authHeader == "" {
			if name == "anthropic" {
				authHeader = "x-api-key"
				authPrefix = ""
			} else {
				authHeader = "Authorization"
			}
		}
		if strings.EqualFold(authHeader, "Authorization") && authPrefix == "" {
			authPrefix = "Bearer "
		}

		var extra map[string]string
		if len(cfg.ExtraHeaders) > 0 {
			extra = make(map[string]string, len(cfg.ExtraHeaders))
			for k, v := range cfg.ExtraHeaders {
				if trimmedKey := strings.TrimSpace(k); trimmedKey != "" {
					extra[trimmedKey] = v
				}
			}
		}

		resolved[name] = resolvedProvider{
			name:            name,
			baseURL:         parsedURL,
			apiKey:          cfg.APIKey,
			authHeader:      authHeader,
			authPrefix:      authPrefix,
			inputCostPer1M:  cfg.InputCostPer1M,
			outputCostPer1M: cfg.OutputCostPer1M,
			extraHeaders:    extra,
		}
	}

	p := &Proxy{
		providers: resolved,
		tokens:    make(map[string]*runToken),
		usage:     make(map[string]*UsageStats),
	}

	transport := &http.Transport{
		Proxy:                 nil, // Never follow environment HTTP(S)_PROXY for upstream calls.
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	p.reverseProxy = &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			target, ok := pr.In.Context().Value(requestContextKey{}).(requestTarget)
			if !ok {
				return
			}
			prov := target.provider
			pr.Out.URL.Scheme = prov.baseURL.Scheme
			pr.Out.URL.Host = prov.baseURL.Host
			pr.Out.Host = prov.baseURL.Host
			pr.Out.URL.Path = joinURLPath(prov.baseURL.Path, "/"+target.restPath)
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery

			// Strip all inbound credential and forwarding headers.
			for _, h := range []string{
				"Authorization",
				"X-Api-Key",
				"Api-Key",
				"Proxy-Authorization",
				"X-Forwarded-Host",
				"X-Forwarded-For",
				"X-Forwarded-Proto",
				"X-Original-URL",
				"Forwarded",
				"Accept-Encoding",
			} {
				pr.Out.Header.Del(h)
			}

			if prov.apiKey != "" {
				pr.Out.Header.Set(prov.authHeader, prov.authPrefix+prov.apiKey)
			}
			for k, v := range prov.extraHeaders {
				if pr.Out.Header.Get(k) == "" {
					pr.Out.Header.Set(k, v)
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			target, ok := resp.Request.Context().Value(requestContextKey{}).(requestTarget)
			if !ok || resp.Body == nil {
				return nil
			}
			ct := strings.ToLower(resp.Header.Get("Content-Type"))
			isSSE := strings.Contains(ct, "text/event-stream")
			resp.Body = newUsageCaptureReader(resp.Body, isSSE, func(inTokens, outTokens, totalTokens int64) {
				p.recordUsage(target.runID, target.provider, inTokens, outTokens, totalTokens)
			})
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			writeJSONError(w, http.StatusBadGateway, "upstream request failed")
		},
	}

	return p
}

// IssueRunToken issues a cryptographically random ephemeral token scoped to runID
// and returns the token plus an idempotent revoke function.
func (p *Proxy) IssueRunToken(runID string, budget Budget) (token string, revoke func()) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// Fallback should never occur on Linux/modern Go, but avoid silent empty token.
		panic(err)
	}
	tok := "flm_" + hex.EncodeToString(raw[:])

	entry := &runToken{
		token:  tok,
		runID:  runID,
		budget: budget,
	}

	p.mu.Lock()
	if _, exists := p.usage[runID]; !exists {
		p.usage[runID] = &UsageStats{RunID: runID}
	}
	p.tokens[tok] = entry
	p.mu.Unlock()

	var once sync.Once
	revoke = func() {
		once.Do(func() {
			p.mu.Lock()
			entry.revoked = true
			delete(p.tokens, tok)
			p.mu.Unlock()
		})
	}
	return tok, revoke
}

// Usage returns the accumulated UsageStats for runID.
func (p *Proxy) Usage(runID string) UsageStats {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if st, ok := p.usage[runID]; ok {
		return *st
	}
	return UsageStats{RunID: runID}
}

// Handler returns the HTTP handler enforcing SSRF protection, authentication,
// budget caps, key injection, and usage accounting.
func (p *Proxy) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect || isAbsoluteProxyRequest(r) {
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}

		prov, restPath, ok := p.parseProviderRoute(r)
		if !ok {
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}

		candidates := extractInboundTokens(r)
		entry, authed := p.authenticate(candidates)
		if !authed {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		if p.isBudgetExceeded(entry.runID, entry.budget) {
			writeJSONError(w, http.StatusTooManyRequests, "budget exceeded")
			return
		}

		ctx := context.WithValue(r.Context(), requestContextKey{}, requestTarget{
			runID:    entry.runID,
			provider: prov,
			restPath: restPath,
		})
		p.reverseProxy.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (p *Proxy) authenticate(candidates []string) (runToken, bool) {
	if len(candidates) == 0 {
		return runToken{}, false
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	var matched runToken
	found := false
	for _, entry := range p.tokens {
		if entry.revoked {
			continue
		}
		tokBytes := []byte(entry.token)
		for _, candidate := range candidates {
			if subtle.ConstantTimeCompare([]byte(candidate), tokBytes) == 1 {
				matched = *entry
				found = true
			}
		}
	}
	return matched, found
}

func (p *Proxy) isBudgetExceeded(runID string, budget Budget) bool {
	if budget.MaxTokens <= 0 && budget.MaxCostUSD <= 0 {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	st, ok := p.usage[runID]
	if !ok {
		return false
	}
	if budget.MaxTokens > 0 && st.TotalTokens >= budget.MaxTokens {
		return true
	}
	if budget.MaxCostUSD > 0 && st.EstimatedCostUSD >= budget.MaxCostUSD {
		return true
	}
	return false
}

func (p *Proxy) recordUsage(runID string, prov resolvedProvider, inTokens, outTokens, reportedTotal int64) {
	total := inTokens + outTokens
	if total == 0 && reportedTotal > 0 {
		total = reportedTotal
	}
	cost := (float64(inTokens)/1_000_000.0)*prov.inputCostPer1M +
		(float64(outTokens)/1_000_000.0)*prov.outputCostPer1M

	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.usage[runID]
	if !ok {
		st = &UsageStats{RunID: runID}
		p.usage[runID] = st
	}
	st.TokensIn += inTokens
	st.TokensOut += outTokens
	st.TotalTokens += total
	st.EstimatedCostUSD += cost
	st.RequestCount++
}

func (p *Proxy) parseProviderRoute(r *http.Request) (resolvedProvider, string, bool) {
	if hasTraversalOrInvalidSegments(r.URL.Path) {
		return resolvedProvider{}, "", false
	}
	if r.URL.RawPath != "" && hasTraversalOrInvalidSegments(r.URL.RawPath) {
		return resolvedProvider{}, "", false
	}
	if r.RequestURI != "" {
		rawReqPath := r.RequestURI
		if qIdx := strings.IndexByte(rawReqPath, '?'); qIdx >= 0 {
			rawReqPath = rawReqPath[:qIdx]
		}
		if hasTraversalOrInvalidSegments(rawReqPath) {
			return resolvedProvider{}, "", false
		}
	}

	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	if trimmed == "" {
		return resolvedProvider{}, "", false
	}
	if strings.HasPrefix(trimmed, "v1/") {
		trimmed = strings.TrimPrefix(trimmed, "v1/")
	}
	providerName, rest, ok := strings.Cut(trimmed, "/")
	if !ok || providerName == "" || rest == "" {
		return resolvedProvider{}, "", false
	}

	prov, exists := p.providers[strings.ToLower(providerName)]
	if !exists || prov.baseURL == nil {
		return resolvedProvider{}, "", false
	}
	return prov, rest, true
}

func hasTraversalOrInvalidSegments(rawPath string) bool {
	if strings.Contains(rawPath, "\\") || strings.ContainsRune(rawPath, 0) {
		return true
	}
	for _, seg := range strings.Split(rawPath, "/") {
		if seg == "." || seg == ".." {
			return true
		}
		unescaped, err := url.PathUnescape(seg)
		if err != nil {
			return true
		}
		if unescaped == "." || unescaped == ".." || strings.Contains(unescaped, "/") || strings.Contains(unescaped, "\\") || strings.ContainsRune(unescaped, 0) {
			return true
		}
	}
	return false
}

func isAbsoluteProxyRequest(r *http.Request) bool {
	if r.URL == nil || r.URL.IsAbs() || r.URL.Scheme != "" || r.URL.Host != "" {
		return true
	}
	if r.RequestURI != "" {
		reqTarget := r.RequestURI
		if qIdx := strings.IndexByte(reqTarget, '?'); qIdx >= 0 {
			reqTarget = reqTarget[:qIdx]
		}
		lower := strings.ToLower(reqTarget)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(reqTarget, "//") || strings.Contains(reqTarget, "://") {
			return true
		}
	}
	return false
}

func extractInboundTokens(r *http.Request) []string {
	var tokens []string
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") {
			if tok := strings.TrimSpace(auth[7:]); tok != "" {
				tokens = append(tokens, tok)
			}
		}
	}
	if key := strings.TrimSpace(r.Header.Get("X-Api-Key")); key != "" {
		tokens = append(tokens, key)
	}
	return tokens
}

func joinURLPath(basePath, relPath string) string {
	b := strings.TrimSuffix(basePath, "/")
	r := strings.TrimPrefix(relPath, "/")
	if b == "" {
		return "/" + r
	}
	if r == "" {
		return b
	}
	return b + "/" + r
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

type usageCaptureReader struct {
	inner      io.ReadCloser
	isSSE      bool
	onFinalize func(inTokens, outTokens, totalTokens int64)

	once sync.Once

	// JSON buffering (capped at maxJSONInspectBytes)
	jsonBuf   bytes.Buffer
	truncated bool

	// SSE incremental line parsing
	lineBuf      bytes.Buffer
	lineOverflow bool
	sseIn        int64
	sseOut       int64
	sseTotal     int64
}

func newUsageCaptureReader(inner io.ReadCloser, isSSE bool, onFinalize func(inTokens, outTokens, totalTokens int64)) *usageCaptureReader {
	return &usageCaptureReader{
		inner:      inner,
		isSSE:      isSSE,
		onFinalize: onFinalize,
	}
}

func (u *usageCaptureReader) Read(p []byte) (int, error) {
	n, err := u.inner.Read(p)
	if n > 0 {
		u.inspectChunk(p[:n])
	}
	if err == io.EOF {
		u.finalize()
	}
	return n, err
}

func (u *usageCaptureReader) Close() error {
	err := u.inner.Close()
	u.finalize()
	return err
}

func (u *usageCaptureReader) inspectChunk(chunk []byte) {
	if u.isSSE {
		u.feedSSE(chunk)
		return
	}
	if u.truncated {
		return
	}
	remaining := maxJSONInspectBytes - u.jsonBuf.Len()
	if remaining <= 0 {
		u.truncated = true
		return
	}
	if len(chunk) > remaining {
		u.jsonBuf.Write(chunk[:remaining])
		u.truncated = true
		return
	}
	u.jsonBuf.Write(chunk)
}

func (u *usageCaptureReader) feedSSE(chunk []byte) {
	for len(chunk) > 0 {
		nl := bytes.IndexByte(chunk, '\n')
		if nl < 0 {
			u.appendLineBytes(chunk)
			return
		}
		u.appendLineBytes(chunk[:nl])
		u.processSSELine()
		chunk = chunk[nl+1:]
	}
}

func (u *usageCaptureReader) appendLineBytes(b []byte) {
	if u.lineOverflow {
		return
	}
	if u.lineBuf.Len()+len(b) > maxSSELineBytes {
		u.lineBuf.Reset()
		u.lineOverflow = true
		return
	}
	u.lineBuf.Write(b)
}

func (u *usageCaptureReader) processSSELine() {
	if u.lineOverflow {
		u.lineOverflow = false
		u.lineBuf.Reset()
		return
	}
	line := strings.TrimSpace(u.lineBuf.String())
	u.lineBuf.Reset()
	if !strings.HasPrefix(line, "data:") {
		return
	}
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return
	}
	in, out, total := parseUsageJSON([]byte(payload))
	if in > u.sseIn {
		u.sseIn = in
	}
	if out > u.sseOut {
		u.sseOut = out
	}
	if total > u.sseTotal {
		u.sseTotal = total
	}
}

func (u *usageCaptureReader) finalize() {
	u.once.Do(func() {
		if u.isSSE {
			if u.lineBuf.Len() > 0 {
				u.processSSELine()
			}
			u.onFinalize(u.sseIn, u.sseOut, u.sseTotal)
			return
		}
		if u.truncated {
			u.onFinalize(0, 0, 0)
			return
		}
		raw := u.jsonBuf.Bytes()
		in, out, total := parseUsageJSON(raw)
		if in == 0 && out == 0 && total == 0 && bytes.Contains(raw, []byte("data:")) {
			// Fallback if upstream sent SSE without text/event-stream content type.
			u.isSSE = true
			u.feedSSE(raw)
			if u.lineBuf.Len() > 0 {
				u.processSSELine()
			}
			in, out, total = u.sseIn, u.sseOut, u.sseTotal
		}
		u.onFinalize(in, out, total)
	})
}

type usagePayload struct {
	Usage   *usageFields `json:"usage"`
	Message *struct {
		Usage *usageFields `json:"usage"`
	} `json:"message"`
}

type usageFields struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

func parseUsageJSON(data []byte) (inTokens, outTokens, totalTokens int64) {
	if len(bytes.TrimSpace(data)) == 0 {
		return 0, 0, 0
	}
	var payload usagePayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return 0, 0, 0
	}

	var u *usageFields
	if payload.Usage != nil {
		u = payload.Usage
	} else if payload.Message != nil && payload.Message.Usage != nil {
		u = payload.Message.Usage
	}
	if u == nil {
		return 0, 0, 0
	}

	inTokens = u.InputTokens
	if inTokens == 0 {
		inTokens = u.PromptTokens
	}
	outTokens = u.OutputTokens
	if outTokens == 0 {
		outTokens = u.CompletionTokens
	}
	return inTokens, outTokens, u.TotalTokens
}
