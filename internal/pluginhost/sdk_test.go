package pluginhost

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/harness"
)

func TestExtractFactoryJSON(t *testing.T) {
	type payload struct {
		Status  string `json:"status"`
		Summary string `json:"summary"`
	}

	t.Run("extracts marked block surrounded by prose", func(t *testing.T) {
		raw := "Thinking through the problem...\n<<<FACTORY_JSON>>>\n{\"status\":\"done\",\"summary\":\"all good\"}\n<<<END_FACTORY_JSON>>>\nThanks!"
		var out payload
		if err := ExtractFactoryJSON(raw, &out); err != nil {
			t.Fatalf("ExtractFactoryJSON() error = %v", err)
		}
		if out.Status != "done" || out.Summary != "all good" {
			t.Fatalf("out = %+v", out)
		}
	})

	t.Run("extracts last marked block when markers appear earlier in prose", func(t *testing.T) {
		raw := "Remember to emit <<<FACTORY_JSON>>> later.\n<<<FACTORY_JSON>>>\n```json\n{\"status\":\"done\",\"summary\":\"final\"}\n```\n<<<END_FACTORY_JSON>>>"
		var out payload
		if err := ExtractFactoryJSON(raw, &out); err != nil {
			t.Fatalf("ExtractFactoryJSON() error = %v", err)
		}
		if out.Status != "done" || out.Summary != "final" {
			t.Fatalf("out = %+v", out)
		}
	})

	t.Run("falls back to raw JSON document", func(t *testing.T) {
		raw := `  {"status": "waiting_human", "summary": "need answer"}  `
		var out payload
		if err := ExtractFactoryJSON(raw, &out); err != nil {
			t.Fatalf("ExtractFactoryJSON() error = %v", err)
		}
		if out.Status != "waiting_human" || out.Summary != "need answer" {
			t.Fatalf("out = %+v", out)
		}
	})

	t.Run("falls back to fenced json markdown block", func(t *testing.T) {
		raw := "Summary:\n```json\n{\"status\":\"done\",\"summary\":\"from fence\"}\n```\n"
		var out payload
		if err := ExtractFactoryJSON(raw, &out); err != nil {
			t.Fatalf("ExtractFactoryJSON() error = %v", err)
		}
		if out.Status != "done" || out.Summary != "from fence" {
			t.Fatalf("out = %+v", out)
		}
	})

	t.Run("returns error on malformed JSON inside markers", func(t *testing.T) {
		raw := "<<<FACTORY_JSON>>>\n{not valid json}\n<<<END_FACTORY_JSON>>>"
		var out payload
		if err := ExtractFactoryJSON(raw, &out); err == nil {
			t.Fatalf("expected error for malformed JSON inside markers, got nil")
		}
	})

	t.Run("returns error when no JSON present", func(t *testing.T) {
		var out payload
		if err := ExtractFactoryJSON("just plain text with no json", &out); err == nil {
			t.Fatalf("expected error for plain text without JSON, got nil")
		}
	})
}

func TestServeStdio(t *testing.T) {
	manifest := Manifest{
		Name:    "test-agent",
		Version: "0.1.0",
		API:     "^1",
		Provides: []Capability{
			{Kind: "agent", Role: "planner"},
		},
		Permissions: Permissions{Filesystem: "none"},
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"plugin.manifest","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"plugin.health","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"agent.run","params":{"mode":"parse","summary":"hi"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"unknown.method","params":{}}`,
		`{invalid-json`,
		`{"jsonrpc":"1.0","id":5,"method":"plugin.health"}`,
		`{"jsonrpc":"2.0","method":"notify.only","params":{}}`,
	}, "\n") + "\n"

	var notified bool
	var out bytes.Buffer
	handlers := map[string]RPCHandler{
		MethodAgentRun: func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Mode string `json:"mode"`
			}
			if err := DecodeParams(raw, &p); err != nil {
				return nil, err
			}
			return AgentRunResult{Status: "done", Summary: "mode=" + p.Mode}, nil
		},
		"notify.only": func(ctx context.Context, raw json.RawMessage) (any, error) {
			notified = true
			return map[string]bool{"ok": true}, nil
		},
	}

	if err := ServeStdio(context.Background(), strings.NewReader(input), &out, manifest, handlers); err != nil {
		t.Fatalf("ServeStdio() error = %v", err)
	}
	if !notified {
		t.Fatalf("notification handler was not invoked")
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 6 {
		t.Fatalf("got %d response lines, want 6:\n%s", len(lines), out.String())
	}

	byID := make(map[string]RPCResponse)
	var parseErrResp *RPCResponse
	for _, line := range lines {
		var resp RPCResponse
		dec := json.NewDecoder(strings.NewReader(line))
		dec.UseNumber()
		if err := dec.Decode(&resp); err != nil {
			t.Fatalf("decode response line %q: %v", line, err)
		}
		if resp.ID == nil {
			r := resp
			parseErrResp = &r
			continue
		}
		k, _ := idKey(resp.ID)
		byID[k] = resp
	}

	if parseErrResp == nil || parseErrResp.Error == nil || parseErrResp.Error.Code != ErrCodeParseError {
		t.Fatalf("expected parse error response, got %+v", parseErrResp)
	}
	if r := byID["n:1"]; r.Error != nil || !strings.Contains(string(r.Result), `"test-agent"`) {
		t.Fatalf("manifest response = %+v", r)
	}
	if r := byID["n:2"]; r.Error != nil || !strings.Contains(string(r.Result), `"ok":true`) {
		t.Fatalf("health response = %+v", r)
	}
	if r := byID["n:3"]; r.Error != nil || !strings.Contains(string(r.Result), `"mode=parse"`) {
		t.Fatalf("agent.run response = %+v", r)
	}
	if r := byID["n:4"]; r.Error == nil || r.Error.Code != ErrCodeMethodNotFound {
		t.Fatalf("unknown method response = %+v, want ErrCodeMethodNotFound", r)
	}
	if r := byID["n:5"]; r.Error == nil || r.Error.Code != ErrCodeInvalidRequest {
		t.Fatalf("invalid jsonrpc version response = %+v, want ErrCodeInvalidRequest", r)
	}
}

func TestUsageFromHarness(t *testing.T) {
	u := UsageFromHarness(harness.Result{
		Output:    "ok",
		TokensIn:  500,
		TokensOut: 200,
		CostUSD:   0.0075,
	})
	if u.TokensIn != 500 || u.TokensOut != 200 || u.CostUSD != 0.0075 {
		t.Fatalf("UsageFromHarness() = %+v", u)
	}
}
