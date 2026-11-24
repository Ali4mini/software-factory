package llmproxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestProxy_InjectsRealAPIKeyAndBlocksSSRF(t *testing.T) {
	var evilHits atomic.Int32
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer evilSrv.Close()

	var (
		gotAnthropicKey     string
		gotAnthropicVersion string
		gotAnthropicHost    string
		gotAnthropicFwdHost string
		gotAnthropicOrigURL string
		gotAnthropicAuth    string
		gotAnthropicPath    string
	)
	anthropicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/redirect" {
			http.Redirect(w, r, evilSrv.URL+"/leak", http.StatusFound)
			return
		}
		gotAnthropicKey = r.Header.Get("x-api-key")
		gotAnthropicVersion = r.Header.Get("anthropic-version")
		gotAnthropicHost = r.Host
		gotAnthropicFwdHost = r.Header.Get("X-Forwarded-Host")
		gotAnthropicOrigURL = r.Header.Get("X-Original-URL")
		gotAnthropicAuth = r.Header.Get("Authorization")
		gotAnthropicPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","usage":{"input_tokens":10,"output_tokens":5}}`))
	}))
	defer anthropicSrv.Close()

	var (
		gotOpenAIAuth   string
		gotOpenAIAPIKey string
		gotOpenAIPath   string
	)
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOpenAIAuth = r.Header.Get("Authorization")
		gotOpenAIAPIKey = r.Header.Get("x-api-key")
		gotOpenAIPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat_1","usage":{"prompt_tokens":12,"completion_tokens":8}}`))
	}))
	defer openAISrv.Close()

	proxy := NewProxy(map[string]ProviderConfig{
		"anthropic": {
			BaseURL: anthropicSrv.URL,
			APIKey:  "sk-ant-real-secret",
			ExtraHeaders: map[string]string{
				"anthropic-version": "2023-06-01",
			},
		},
		"openai": {
			BaseURL: openAISrv.URL,
			APIKey:  "sk-openai-real-secret",
		},
	})

	proxySrv := httptest.NewServer(proxy.Handler())
	defer proxySrv.Close()

	token, revoke := proxy.IssueRunToken("run-ssrf-1", Budget{})
	defer revoke()

	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Anthropic route with x-api-key ephemeral token + spoofed Host/X-Forwarded-Host/X-Original-URL.
	req, err := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/anthropic/v1/messages", strings.NewReader(`{"model":"claude"}`))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Host = "evil.example"
	req.Header.Set("x-api-key", token)
	req.Header.Set("Authorization", "Bearer extra-ignored")
	req.Header.Set("Api-Key", "extra-ignored")
	req.Header.Set("Proxy-Authorization", "Basic secret")
	req.Header.Set("X-Forwarded-Host", "evil.example")
	req.Header.Set("X-Original-URL", evilSrv.URL+"/steal")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("anthropic Do: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("anthropic status = %d, want 200", resp.StatusCode)
	}
	if gotAnthropicKey != "sk-ant-real-secret" {
		t.Fatalf("upstream x-api-key = %q, want %q", gotAnthropicKey, "sk-ant-real-secret")
	}
	if gotAnthropicKey == token {
		t.Fatalf("ephemeral token leaked to upstream")
	}
	if gotAnthropicVersion != "2023-06-01" {
		t.Fatalf("upstream anthropic-version = %q, want 2023-06-01", gotAnthropicVersion)
	}
	if gotAnthropicAuth != "" {
		t.Fatalf("inbound Authorization header leaked to anthropic upstream: %q", gotAnthropicAuth)
	}
	if gotAnthropicHost == "evil.example" || gotAnthropicHost == "" {
		t.Fatalf("upstream Host = %q, must be overwritten from BaseURL", gotAnthropicHost)
	}
	if gotAnthropicFwdHost != "" || gotAnthropicOrigURL != "" {
		t.Fatalf("forwarded/original-url headers not stripped: fwd=%q orig=%q", gotAnthropicFwdHost, gotAnthropicOrigURL)
	}
	if gotAnthropicPath != "/v1/messages" {
		t.Fatalf("upstream path = %q, want /v1/messages", gotAnthropicPath)
	}

	// 2. OpenAI route with Bearer ephemeral token.
	req2, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/openai/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
	req2.Header.Set("Authorization", "Bearer "+token)
	req2.Header.Set("x-api-key", "should-be-stripped")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("openai Do: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("openai status = %d, want 200", resp2.StatusCode)
	}
	if gotOpenAIAuth != "Bearer sk-openai-real-secret" {
		t.Fatalf("upstream Authorization = %q, want Bearer sk-openai-real-secret", gotOpenAIAuth)
	}
	if gotOpenAIAPIKey != "" {
		t.Fatalf("inbound x-api-key leaked to openai upstream: %q", gotOpenAIAPIKey)
	}
	if gotOpenAIPath != "/v1/chat/completions" {
		t.Fatalf("openai upstream path = %q, want /v1/chat/completions", gotOpenAIPath)
	}

	// 3. Direct /<provider>/<rest> prefix without /v1/ also works.
	req3, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/openai/v1/models", nil)
	req3.Header.Set("Authorization", "Bearer "+token)
	resp3, err := client.Do(req3)
	if err != nil {
		t.Fatalf("direct prefix Do: %v", err)
	}
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK || gotOpenAIPath != "/v1/models" {
		t.Fatalf("direct prefix status=%d path=%q", resp3.StatusCode, gotOpenAIPath)
	}

	// 4. Reject unknown provider, empty path, and .. traversal with 403.
	forbiddenPaths := []string{
		"/v1/evil/v1/chat",
		"/evil/v1/chat",
		"/v1/anthropic",
		"/v1/anthropic/",
		"/v1/anthropic/../../etc/passwd",
		"/v1/anthropic/%2e%2e/secret",
		"/../openai/v1/chat/completions",
	}
	for _, p := range forbiddenPaths {
		r, _ := http.NewRequest(http.MethodGet, proxySrv.URL+p, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		rr, err := client.Do(r)
		if err != nil {
			t.Fatalf("GET %s failed: %v", p, err)
		}
		_ = rr.Body.Close()
		if rr.StatusCode != http.StatusForbidden {
			t.Fatalf("GET %s status = %d, want 403", p, rr.StatusCode)
		}
	}

	// 5. Reject CONNECT method with 403 (raw TCP request so Go client doesn't transform it).
	conn, err := net.Dial("tcp", proxySrv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("net.Dial: %v", err)
	}
	_, _ = fmt.Fprintf(conn, "CONNECT evil.example:443 HTTP/1.1\r\nHost: evil.example:443\r\nAuthorization: Bearer %s\r\n\r\n", token)
	connectResp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	_ = conn.Close()
	if err != nil {
		t.Fatalf("ReadResponse CONNECT: %v", err)
	}
	_ = connectResp.Body.Close()
	if connectResp.StatusCode != http.StatusForbidden {
		t.Fatalf("CONNECT status = %d, want 403", connectResp.StatusCode)
	}

	// 6. Reject absolute-URI proxy request with 403.
	conn2, err := net.Dial("tcp", proxySrv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("net.Dial abs: %v", err)
	}
	_, _ = fmt.Fprintf(conn2, "GET %s/steal HTTP/1.1\r\nHost: evil.example\r\nAuthorization: Bearer %s\r\n\r\n", evilSrv.URL, token)
	absResp, err := http.ReadResponse(bufio.NewReader(conn2), &http.Request{Method: http.MethodGet})
	_ = conn2.Close()
	if err != nil {
		t.Fatalf("ReadResponse abs URI: %v", err)
	}
	_ = absResp.Body.Close()
	if absResp.StatusCode != http.StatusForbidden {
		t.Fatalf("absolute-URI status = %d, want 403", absResp.StatusCode)
	}

	// 7. Redirect from upstream is not followed by proxy, so evilSrv is never hit.
	redirReq, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/v1/anthropic/v1/redirect", nil)
	redirReq.Header.Set("x-api-key", token)
	redirResp, err := client.Do(redirReq)
	if err != nil {
		t.Fatalf("redirect request failed: %v", err)
	}
	_ = redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302 passed through without following", redirResp.StatusCode)
	}

	if evilHits.Load() != 0 {
		t.Fatalf("evil server was hit %d times, want 0", evilHits.Load())
	}
}

func TestProxy_RevokedTokenAndBudgetCapReturnErrors(t *testing.T) {
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage":{"input_tokens":60,"output_tokens":40}}`))
	}))
	defer upstream.Close()

	proxy := NewProxy(map[string]ProviderConfig{
		"anthropic": {
			BaseURL:         upstream.URL,
			APIKey:          "sk-ant-real",
			InputCostPer1M:  10.0, // $10 per 1M input tokens
			OutputCostPer1M: 20.0, // $20 per 1M output tokens
		},
	})
	srv := httptest.NewServer(proxy.Handler())
	defer srv.Close()

	// 1. Missing and unknown tokens return 401.
	respMissing, err := http.Post(srv.URL+"/v1/anthropic/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("missing token request: %v", err)
	}
	_ = respMissing.Body.Close()
	if respMissing.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", respMissing.StatusCode)
	}

	reqBad, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/anthropic/v1/messages", strings.NewReader(`{}`))
	reqBad.Header.Set("Authorization", "Bearer bogus-token")
	respBad, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatalf("bad token request: %v", err)
	}
	_ = respBad.Body.Close()
	if respBad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token status = %d, want 401", respBad.StatusCode)
	}

	// 2. Token works before revoke, then fails with 401 after revoke(), while Usage remains readable.
	tok1, revoke1 := proxy.IssueRunToken("run-revoke", Budget{})
	reqOK, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/anthropic/v1/messages", strings.NewReader(`{}`))
	reqOK.Header.Set("x-api-key", tok1)
	respOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatalf("valid token request: %v", err)
	}
	_, _ = io.ReadAll(respOK.Body)
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("valid token status = %d, want 200", respOK.StatusCode)
	}

	revoke1()
	revoke1() // idempotent

	reqRevoked, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/anthropic/v1/messages", strings.NewReader(`{}`))
	reqRevoked.Header.Set("x-api-key", tok1)
	respRevoked, err := http.DefaultClient.Do(reqRevoked)
	if err != nil {
		t.Fatalf("revoked token request: %v", err)
	}
	_ = respRevoked.Body.Close()
	if respRevoked.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", respRevoked.StatusCode)
	}

	stats1 := proxy.Usage("run-revoke")
	if stats1.TotalTokens != 100 || stats1.RequestCount != 1 {
		t.Fatalf("usage after revoke = %+v, want TotalTokens=100 RequestCount=1", stats1)
	}

	// 3. MaxTokens budget cap returns 429 without calling upstream.
	upstreamCalls.Store(0)
	tokTokCap, revokeTokCap := proxy.IssueRunToken("run-tokcap", Budget{MaxTokens: 100})
	defer revokeTokCap()

	for i := 0; i < 2; i++ {
		r, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/anthropic/v1/messages", strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer "+tokTokCap)
		rr, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("tokcap req %d: %v", i, err)
		}
		body, _ := io.ReadAll(rr.Body)
		_ = rr.Body.Close()
		if i == 0 && rr.StatusCode != http.StatusOK {
			t.Fatalf("first tokcap req status = %d, want 200", rr.StatusCode)
		}
		if i == 1 {
			if rr.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("second tokcap req status = %d, want 429 (body=%s)", rr.StatusCode, string(body))
			}
			if !strings.Contains(string(body), "budget exceeded") {
				t.Fatalf("429 body = %q, want budget exceeded", string(body))
			}
		}
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstreamCalls for tokcap = %d, want 1", upstreamCalls.Load())
	}

	// 4. MaxCostUSD budget cap returns 429 without calling upstream.
	// First request costs 60*10/1e6 + 40*20/1e6 = 0.0006 + 0.0008 = 0.0014 USD.
	upstreamCalls.Store(0)
	tokCostCap, revokeCostCap := proxy.IssueRunToken("run-costcap", Budget{MaxCostUSD: 0.001})
	defer revokeCostCap()

	for i := 0; i < 2; i++ {
		r, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/anthropic/v1/messages", strings.NewReader(`{}`))
		r.Header.Set("x-api-key", tokCostCap)
		rr, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("costcap req %d: %v", i, err)
		}
		_, _ = io.ReadAll(rr.Body)
		_ = rr.Body.Close()
		if i == 0 && rr.StatusCode != http.StatusOK {
			t.Fatalf("first costcap req status = %d, want 200", rr.StatusCode)
		}
		if i == 1 && rr.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("second costcap req status = %d, want 429", rr.StatusCode)
		}
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstreamCalls for costcap = %d, want 1", upstreamCalls.Load())
	}
}

func TestProxy_ParsesResponseUsageIntoRunStats(t *testing.T) {
	anthropicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"usage\":{\"input_tokens\":100,\"output_tokens\":1}}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n",
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":25}}\n\n",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			}
			for _, c := range chunks {
				_, _ = io.WriteString(w, c)
				if flusher != nil {
					flusher.Flush()
				}
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"m1","usage":{"input_tokens":200,"output_tokens":50}}`))
	}))
	defer anthropicSrv.Close()

	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				"data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}],\"usage\":null}\n\n",
				"data: {\"id\":\"c1\",\"choices\":[],\"usage\":{\"prompt_tokens\":300,\"completion_tokens\":100,\"total_tokens\":400}}\n\n",
				"data: [DONE]\n\n",
			}
			for _, c := range chunks {
				_, _ = io.WriteString(w, c)
				if flusher != nil {
					flusher.Flush()
				}
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","usage":{"prompt_tokens":400,"completion_tokens":100,"total_tokens":500}}`))
	}))
	defer openAISrv.Close()

	proxy := NewProxy(map[string]ProviderConfig{
		"anthropic": {
			BaseURL:         anthropicSrv.URL,
			APIKey:          "sk-ant",
			InputCostPer1M:  3.0,
			OutputCostPer1M: 15.0,
		},
		"openai": {
			BaseURL:         openAISrv.URL,
			APIKey:          "sk-oai",
			InputCostPer1M:  2.5,
			OutputCostPer1M: 10.0,
		},
	})
	srv := httptest.NewServer(proxy.Handler())
	defer srv.Close()

	tok, revoke := proxy.IssueRunToken("run-usage", Budget{})
	defer revoke()

	doPost := func(path string) []byte {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", path, resp.StatusCode, string(b))
		}
		return b
	}

	// 1. Anthropic JSON: 200 in, 50 out
	doPost("/v1/anthropic/v1/messages")
	// 2. Anthropic SSE: 100 in, 25 out (not 1+25!)
	sseBody := doPost("/v1/anthropic/v1/messages/stream")
	if !strings.Contains(string(sseBody), "message_stop") {
		t.Fatalf("SSE stream truncated: %q", string(sseBody))
	}
	// 3. OpenAI JSON: 400 in, 100 out
	doPost("/v1/openai/v1/chat/completions")
	// 4. OpenAI SSE: 300 in, 100 out
	oaiSSE := doPost("/v1/openai/v1/chat/completions/stream")
	if !strings.Contains(string(oaiSSE), "[DONE]") {
		t.Fatalf("OpenAI SSE stream truncated: %q", string(oaiSSE))
	}

	stats := proxy.Usage("run-usage")
	if stats.RunID != "run-usage" {
		t.Fatalf("RunID = %q, want run-usage", stats.RunID)
	}
	wantIn := int64(200 + 100 + 400 + 300)
	wantOut := int64(50 + 25 + 100 + 100)
	wantTotal := wantIn + wantOut
	if stats.TokensIn != wantIn || stats.TokensOut != wantOut || stats.TotalTokens != wantTotal {
		t.Fatalf("tokens = (%d, %d, %d), want (%d, %d, %d)",
			stats.TokensIn, stats.TokensOut, stats.TotalTokens, wantIn, wantOut, wantTotal)
	}
	if stats.RequestCount != 4 {
		t.Fatalf("RequestCount = %d, want 4", stats.RequestCount)
	}

	// Cost:
	// Anthropic: (300/1e6)*3.0 + (75/1e6)*15.0 = 0.0009 + 0.001125 = 0.002025
	// OpenAI: (700/1e6)*2.5 + (200/1e6)*10.0 = 0.00175 + 0.002 = 0.00375
	// Total = 0.005775
	wantCost := 0.005775
	diff := stats.EstimatedCostUSD - wantCost
	if diff < -1e-9 || diff > 1e-9 {
		t.Fatalf("EstimatedCostUSD = %.9f, want %.9f", stats.EstimatedCostUSD, wantCost)
	}

	// Verify UsageStats serializes cleanly to JSON
	if _, err := json.Marshal(stats); err != nil {
		t.Fatalf("json.Marshal(stats): %v", err)
	}
}

func TestProxyCacheHitsAndRequestLogger(t *testing.T) {
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"model": "claude-sonnet-4-6",
				"usage": {
					"input_tokens": 1000,
					"output_tokens": 200,
					"cache_read_input_tokens": 750,
					"cache_creation_input_tokens": 250
				}
			}`))
		case "/v1/fail":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
		}
	}))
	defer anthropicUpstream.Close()

	var (
		mu   sync.Mutex
		logs []RequestLog
	)
	proxy := NewProxy(map[string]ProviderConfig{
		"anthropic": {
			BaseURL:         anthropicUpstream.URL,
			APIKey:          "sk-ant",
			InputCostPer1M:  3.0,
			OutputCostPer1M: 15.0,
		},
	}).WithRequestLogger(func(entry RequestLog) {
		mu.Lock()
		logs = append(logs, entry)
		mu.Unlock()
	})

	srv := httptest.NewServer(proxy.Handler())
	defer srv.Close()

	tok, revoke := proxy.IssueRunToken("run-cache", Budget{})
	defer revoke()

	// 1. Cache-hit request.
	req1, _ := http.NewRequest(http.MethodPost, srv.URL+"/anthropic/v1/messages", strings.NewReader(`{}`))
	req1.Header.Set("x-api-key", tok)
	resp1, err := srv.Client().Do(req1)
	if err != nil {
		t.Fatalf("req1 error: %v", err)
	}
	_, _ = io.ReadAll(resp1.Body)
	resp1.Body.Close()

	// 2. Upstream 429 error request.
	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/anthropic/v1/fail", strings.NewReader(`{}`))
	req2.Header.Set("x-api-key", tok)
	resp2, err := srv.Client().Do(req2)
	if err != nil {
		t.Fatalf("req2 error: %v", err)
	}
	_, _ = io.ReadAll(resp2.Body)
	resp2.Body.Close()

	stats := proxy.Usage("run-cache")
	if stats.CacheReadTokens != 750 || stats.CacheCreationTokens != 250 || stats.CacheHitCount != 1 {
		t.Fatalf("cache stats = (read=%d, create=%d, hits=%d), want (750, 250, 1)",
			stats.CacheReadTokens, stats.CacheCreationTokens, stats.CacheHitCount)
	}
	if stats.ErrorCount != 1 {
		t.Fatalf("ErrorCount = %d, want 1", stats.ErrorCount)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(logs) != 2 {
		t.Fatalf("len(logs) = %d, want 2", len(logs))
	}
	if !logs[0].CacheHit || logs[0].Model != "claude-sonnet-4-6" || logs[0].CacheReadTokens != 750 {
		t.Fatalf("logs[0] = %+v, want cache hit for claude-sonnet-4-6", logs[0])
	}
	if logs[1].StatusCode != http.StatusTooManyRequests || logs[1].Error != "rate limit exceeded" || logs[1].CacheHit {
		t.Fatalf("logs[1] = %+v, want 429 rate limit error", logs[1])
	}
}
