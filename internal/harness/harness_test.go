package harness

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestClaudeAdapter_BuildCommandAndParseJSON(t *testing.T) {
	adapter := NewClaudeCodeAdapter()
	if adapter.Name() != "claude-code" {
		t.Fatalf("Name() = %q, want %q", adapter.Name(), "claude-code")
	}

	t.Run("full invocation with mcp-config max-turns and prompt file", func(t *testing.T) {
		cmd, err := adapter.BuildCommand(Invocation{
			PromptFile:    "/workspace/.factory/prompt with spaces.md",
			Model:         "claude-sonnet-4-6",
			WorkDir:       "/workspace",
			MCPConfigPath: "/workspace/.factory/mcp.json",
			MaxTurns:      12,
			ExtraEnv:      []string{"FOO=bar"},
			BaseURL:       "http://127.0.0.1:9000",
		})
		if err != nil {
			t.Fatalf("BuildCommand() error = %v", err)
		}

		assertSubsequence(t, cmd, []string{
			"claude", "--print", "--output-format", "json",
			"--model", "claude-sonnet-4-6",
			"--mcp-config", "/workspace/.factory/mcp.json",
			"--max-turns", "12",
		})
		if !slices.Contains(cmd, "/workspace/.factory/prompt with spaces.md") {
			t.Fatalf("expected command %v to pass prompt file cleanly as an argument", cmd)
		}
	})

	t.Run("omits optional flags when unset", func(t *testing.T) {
		cmd, err := adapter.BuildCommand(Invocation{
			Model: "claude-opus-4-6",
		})
		if err != nil {
			t.Fatalf("BuildCommand() error = %v", err)
		}

		want := []string{"claude", "--print", "--output-format", "json", "--model", "claude-opus-4-6"}
		if !slices.Equal(cmd, want) {
			t.Fatalf("BuildCommand() = %v, want %v", cmd, want)
		}
		if slices.Contains(cmd, "--mcp-config") {
			t.Fatalf("did not expect --mcp-config in %v", cmd)
		}
		if slices.Contains(cmd, "--max-turns") {
			t.Fatalf("did not expect --max-turns in %v", cmd)
		}
	})

	t.Run("negative max-turns returns error", func(t *testing.T) {
		if _, err := adapter.BuildCommand(Invocation{Model: "claude-sonnet-4-6", MaxTurns: -1}); err == nil {
			t.Fatal("expected error for negative MaxTurns, got nil")
		}
	})

	t.Run("parses standard claude json output", func(t *testing.T) {
		stdout := []byte(`{
			"type": "result",
			"subtype": "success",
			"is_error": false,
			"result": "Implemented the change cleanly.",
			"total_cost_usd": 0.0425,
			"usage": {
				"input_tokens": 1250,
				"output_tokens": 340
			}
		}`)

		res, err := adapter.ParseOutput(stdout, nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "Implemented the change cleanly." {
			t.Errorf("Output = %q, want %q", res.Output, "Implemented the change cleanly.")
		}
		if res.TokensIn != 1250 {
			t.Errorf("TokensIn = %d, want 1250", res.TokensIn)
		}
		if res.TokensOut != 340 {
			t.Errorf("TokensOut = %d, want 340", res.TokensOut)
		}
		if res.CostUSD != 0.0425 {
			t.Errorf("CostUSD = %v, want 0.0425", res.CostUSD)
		}
	})

	t.Run("falls back to cost_usd when total_cost_usd omitted", func(t *testing.T) {
		stdout := []byte(`{
			"result": "Done.",
			"cost_usd": 0.015,
			"usage": {"input_tokens": 100, "output_tokens": 50}
		}`)

		res, err := adapter.ParseOutput(stdout, nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.CostUSD != 0.015 {
			t.Errorf("CostUSD = %v, want 0.015", res.CostUSD)
		}
		if res.TokensIn != 100 || res.TokensOut != 50 {
			t.Errorf("tokens = (%d, %d), want (100, 50)", res.TokensIn, res.TokensOut)
		}
	})

	t.Run("non-json stdout falls back cleanly to raw text", func(t *testing.T) {
		res, err := adapter.ParseOutput([]byte("plain text fallback\n"), []byte("ignored stderr"))
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "plain text fallback" {
			t.Errorf("Output = %q, want %q", res.Output, "plain text fallback")
		}
		if res.TokensIn != 0 || res.TokensOut != 0 || res.CostUSD != 0 {
			t.Errorf("expected zero telemetry on raw fallback, got %+v", res)
		}
	})
}

func TestCodexAdapter_BuildCommandAndParseOutput(t *testing.T) {
	adapter := NewCodexAdapter()
	if adapter.Name() != "codex" {
		t.Fatalf("Name() = %q, want %q", adapter.Name(), "codex")
	}

	t.Run("builds codex exec command with model json and prompt file", func(t *testing.T) {
		cmd, err := adapter.BuildCommand(Invocation{
			PromptFile: "/workspace/.factory/spec.md",
			Model:      "gpt-5.3-codex",
			WorkDir:    "/workspace",
		})
		if err != nil {
			t.Fatalf("BuildCommand() error = %v", err)
		}

		assertSubsequence(t, cmd, []string{
			"codex", "exec",
			"--dangerously-bypass-approvals-and-sandbox",
			"--ephemeral",
			"--ignore-user-config",
			"--skip-git-repo-check",
			"--model", "gpt-5.3-codex", "--json", "--cd", "/workspace", "-",
		})
		if !slices.Contains(cmd, "/workspace/.factory/spec.md") {
			t.Fatalf("expected command %v to include prompt file path", cmd)
		}
	})

	t.Run("builds minimal codex exec command without prompt file", func(t *testing.T) {
		cmd, err := adapter.BuildCommand(Invocation{
			Model: "gpt-5.3-codex",
		})
		if err != nil {
			t.Fatalf("BuildCommand() error = %v", err)
		}

		want := []string{
			"codex", "exec",
			"--dangerously-bypass-approvals-and-sandbox",
			"--ephemeral",
			"--ignore-user-config",
			"--skip-git-repo-check",
			"--model", "gpt-5.3-codex", "--json",
		}
		if !slices.Equal(cmd, want) {
			t.Fatalf("BuildCommand() = %v, want %v", cmd, want)
		}
	})

	t.Run("parses jsonl stream keeping final assistant message and summed usage", func(t *testing.T) {
		jsonl := strings.Join([]string{
			`{"type":"thread.started","thread_id":"thr_123"}`,
			`{"type":"turn.started"}`,
			`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"Inspecting repository..."}}`,
			`{"type":"turn.completed","usage":{"input_tokens":500,"cached_input_tokens":100,"output_tokens":80}}`,
			`{"type":"turn.started"}`,
			`{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"Final patch applied and verified."}}`,
			`{"type":"turn.completed","usage":{"input_tokens":700,"output_tokens":120}}`,
		}, "\n")

		res, err := adapter.ParseOutput([]byte(jsonl), nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "Final patch applied and verified." {
			t.Errorf("Output = %q, want %q", res.Output, "Final patch applied and verified.")
		}
		if res.TokensIn != 1200 {
			t.Errorf("TokensIn = %d, want 1200", res.TokensIn)
		}
		if res.TokensOut != 200 {
			t.Errorf("TokensOut = %d, want 200", res.TokensOut)
		}
	})

	t.Run("parses assistant_message content array and cost", func(t *testing.T) {
		jsonl := strings.Join([]string{
			`{"type":"item.completed","item":{"type":"assistant_message","content":[{"type":"output_text","text":"Part A"},{"type":"output_text","text":"Part B"}]}}`,
			`{"type":"turn.completed","cost_usd":0.021,"usage":{"input_tokens":300,"output_tokens":90}}`,
		}, "\n")

		res, err := adapter.ParseOutput([]byte(jsonl), nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "Part A\nPart B" {
			t.Errorf("Output = %q, want %q", res.Output, "Part A\nPart B")
		}
		if res.TokensIn != 300 || res.TokensOut != 90 {
			t.Errorf("tokens = (%d, %d), want (300, 90)", res.TokensIn, res.TokensOut)
		}
		if res.CostUSD != 0.021 {
			t.Errorf("CostUSD = %v, want 0.021", res.CostUSD)
		}
	})

	t.Run("non-json stdout falls back cleanly to raw text", func(t *testing.T) {
		res, err := adapter.ParseOutput([]byte("raw codex stdout\n"), nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "raw codex stdout" {
			t.Errorf("Output = %q, want %q", res.Output, "raw codex stdout")
		}
	})
}

func TestAntigravityAdapter_BuildCommandAndParseOutput(t *testing.T) {
	adapter := NewAntigravityAdapter()
	if adapter.Name() != "antigravity" {
		t.Fatalf("Name() = %q, want %q", adapter.Name(), "antigravity")
	}

	t.Run("builds headless stream-json command with inline prompt and model", func(t *testing.T) {
		spec, err := adapter.BuildCommandSpec(Invocation{
			Prompt:        "Implement issue #1",
			Model:         "gemini-4-neon",
			WorkDir:       "/workspace",
			MCPConfigPath: "/run/factory/mcp.json",
		})
		if err != nil {
			t.Fatalf("BuildCommandSpec() error = %v", err)
		}

		wantCmd := []string{
			"agy",
			"--output-format", "stream-json",
			"--dangerously-skip-permissions",
			"--model", "gemini-4-neon",
			"--add-dir", "/workspace",
			"-p", "Implement issue #1",
		}
		if !slices.Equal(spec.Command, wantCmd) {
			t.Fatalf("Command = %v, want %v", spec.Command, wantCmd)
		}
		if spec.Env["FACTORY_MCP_CONFIG"] != "/run/factory/mcp.json" {
			t.Fatalf("Env[FACTORY_MCP_CONFIG] = %q, want /run/factory/mcp.json", spec.Env["FACTORY_MCP_CONFIG"])
		}
	})

	t.Run("wraps prompt_file safely via sh positional args", func(t *testing.T) {
		cmd, err := adapter.BuildCommand(Invocation{
			PromptFile: "/workspace/.factory/prompt with spaces.md",
			Model:      "gemini-3.8-flash",
		})
		if err != nil {
			t.Fatalf("BuildCommand() error = %v", err)
		}

		assertSubsequence(t, cmd, []string{
			"agy",
			"--output-format", "stream-json",
			"--dangerously-skip-permissions",
			"--model", "gemini-3.8-flash",
			"-p",
		})
		if !slices.Contains(cmd, "/workspace/.factory/prompt with spaces.md") {
			t.Fatalf("expected command %v to include prompt_file path", cmd)
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		if _, err := adapter.BuildCommand(Invocation{Model: "gemini-4-neon"}); err == nil {
			t.Fatal("expected error when both Prompt and PromptFile are empty")
		}
		if _, err := adapter.BuildCommand(Invocation{Prompt: "hi", MaxTurns: -1}); err == nil {
			t.Fatal("expected error for negative MaxTurns")
		}
		if _, err := adapter.BuildCommand(Invocation{Prompt: "hi", Model: "-bad-flag"}); err == nil {
			t.Fatal("expected error for model starting with '-'")
		}
	})

	t.Run("parses real agy stream-json NDJSON with result event and zero subscription cost", func(t *testing.T) {
		ndjson := strings.Join([]string{
			`{"event":"init","session_id":"sess-1","tools":["bash","edit_file"]}`,
			`{"event":"step_update","status":"in_progress","delta":"Inspecting repo...","usage":{"input_tokens":400,"output_tokens":30}}`,
			`{"event":"result","result":{"conversation_id":"conv-1","status":"COMPLETED","response":"Patch applied and verified.","error":"","duration_seconds":4.2,"num_turns":2,"usage":{"input_tokens":1850,"output_tokens":410,"thinking_tokens":120,"cache_read_tokens":500,"total_tokens":2380},"finished_reason":"stop"}}`,
		}, "\n")

		res, err := adapter.ParseOutput([]byte(ndjson), nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "Patch applied and verified." {
			t.Errorf("Output = %q, want %q", res.Output, "Patch applied and verified.")
		}
		if res.TokensIn != 1850 || res.TokensOut != 410 {
			t.Errorf("tokens = (%d, %d), want (1850, 410)", res.TokensIn, res.TokensOut)
		}
		if res.CostUSD != 0 {
			t.Errorf("CostUSD = %v, want 0 (subscription)", res.CostUSD)
		}
	})

	t.Run("parses type-based NDJSON stream and falls back to step_update usage when result omits usage", func(t *testing.T) {
		ndjson := strings.Join([]string{
			`{"type":"init","session_id":"sess-2"}`,
			`{"type":"step_update","delta":"Working...","usage":{"input_tokens":600,"output_tokens":95}}`,
			`{"type":"result","result":"All tests passing."}`,
		}, "\n")

		res, err := adapter.ParseOutput([]byte(ndjson), nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "All tests passing." {
			t.Errorf("Output = %q, want %q", res.Output, "All tests passing.")
		}
		if res.TokensIn != 600 || res.TokensOut != 95 {
			t.Errorf("tokens = (%d, %d), want (600, 95)", res.TokensIn, res.TokensOut)
		}
		if res.CostUSD != 0 {
			t.Errorf("CostUSD = %v, want 0", res.CostUSD)
		}
	})

	t.Run("non-json stdout falls back cleanly to raw text", func(t *testing.T) {
		res, err := adapter.ParseOutput([]byte("plain agy text\n"), nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "plain agy text" {
			t.Errorf("Output = %q, want %q", res.Output, "plain agy text")
		}
		if res.CostUSD != 0 {
			t.Errorf("CostUSD = %v, want 0", res.CostUSD)
		}
	})
}

func TestAntigravityAdapter_ClassifyQuotaError(t *testing.T) {
	adapter := NewAntigravityAdapter()

	cases := []struct {
		name      string
		exitCode  int
		stdout    string
		stderr    string
		wantQuota bool
	}{
		{
			name:      "HTTP 429 in stderr with non-zero exit",
			exitCode:  1,
			stderr:    "API request failed with HTTP 429 Too Many Requests",
			wantQuota: true,
		},
		{
			name:      "quota exhausted in NDJSON result error even with exit 0",
			exitCode:  0,
			stdout:    `{"event":"result","result":{"status":"ERROR","error":"Quota exhausted for Gemini pool; resets in 5-hour refresh window.","finished_reason":"error"}}`,
			wantQuota: true,
		},
		{
			name:      "weekly limit in stderr",
			exitCode:  1,
			stderr:    "Error: weekly limit reached for Google AI Pro subscription",
			wantQuota: true,
		},
		{
			name:      "RESOURCE_EXHAUSTED in NDJSON error",
			exitCode:  1,
			stdout:    `{"event":"error","error":{"message":"rpc error: code = RESOURCE_EXHAUSTED"}}`,
			wantQuota: true,
		},
		{
			name:      "non-quota error does not classify as quota",
			exitCode:  1,
			stdout:    `{"event":"result","result":{"status":"ERROR","error":"Eligibility check failed: not available in your location."}}`,
			wantQuota: false,
		},
		{
			name:      "successful response mentioning 429 and rate limit is not a quota error",
			exitCode:  0,
			stdout:    `{"event":"result","result":{"status":"COMPLETED","response":"Added HTTP 429 rate limit retry middleware.","finished_reason":"stop"}}`,
			wantQuota: false,
		},
		{
			name:      "line number 1429 in stderr is not HTTP 429",
			exitCode:  1,
			stderr:    "syntax error at main.go:1429",
			wantQuota: false,
		},
		{
			name:      "exit zero stderr mentioning a rate limit is not exhaustion",
			exitCode:  0,
			stdout:    `{"event":"result","result":{"status":"COMPLETED","response":"done","finished_reason":"stop"}}`,
			stderr:    "note: rate limit headers were present",
			wantQuota: false,
		},
		{
			name:      "non-zero exit tool output mentioning 429 is not exhaustion",
			exitCode:  1,
			stdout:    `{"event":"result","result":{"status":"COMPLETED","response":"tool said HTTP 429 while probing","finished_reason":"stop"}}`,
			stderr:    "build failed",
			wantQuota: false,
		},
		{
			name:      "bare refresh window is not the agy quota sentence",
			exitCode:  1,
			stderr:    "cache refresh window elapsed",
			wantQuota: false,
		},
		{
			name:      "agy 5-hour refresh window sentence is exhaustion",
			exitCode:  1,
			stderr:    "Quota exhausted for Gemini pool; resets in 5-hour refresh window.",
			wantQuota: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qErr := adapter.ClassifyQuotaError(tc.exitCode, []byte(tc.stdout), []byte(tc.stderr))
			if tc.wantQuota {
				if qErr == nil {
					t.Fatalf("ClassifyQuotaError() = nil, want *QuotaError")
				}
				if !errors.Is(qErr, ErrQuotaExhausted) {
					t.Errorf("errors.Is(qErr, ErrQuotaExhausted) = false")
				}
				if qErr.Harness != "antigravity" {
					t.Errorf("qErr.Harness = %q, want antigravity", qErr.Harness)
				}
			} else if qErr != nil {
				t.Fatalf("ClassifyQuotaError() = %v, want nil", qErr)
			}
		})
	}
}

func TestCursorAdapter_BuildCommandParseAndPool(t *testing.T) {
	adapter := NewCursorAdapter()
	if adapter.Name() != "cursor" {
		t.Fatalf("Name() = %q, want cursor", adapter.Name())
	}

	t.Run("pins standard model and always passes force and trust", func(t *testing.T) {
		spec, err := adapter.BuildCommandSpec(Invocation{
			Prompt:  "Implement the billing fix",
			Model:   "composer-2.5",
			WorkDir: "/workspace",
			Env:     map[string]string{"CURSOR_API_KEY": "cursor_test_key"},
		})
		if err != nil {
			t.Fatalf("BuildCommandSpec() error = %v", err)
		}
		want := []string{
			"agent", "-p",
			"--output-format", "stream-json",
			"--force", "--trust",
			"--model", "composer-2.5",
			"--workspace", "/workspace",
			"Implement the billing fix",
		}
		if !slices.Equal(spec.Command, want) {
			t.Fatalf("Command = %v, want %v", spec.Command, want)
		}
		if slices.Contains(spec.Command, "--approve-mcps") {
			t.Fatalf("did not expect --approve-mcps without MCP config: %v", spec.Command)
		}
		if slices.Contains(spec.Command, "composer-2.5-fast") {
			t.Fatalf("standard model was rewritten to Fast: %v", spec.Command)
		}
		if spec.Env["CURSOR_API_KEY"] != "cursor_test_key" {
			t.Fatalf("CURSOR_API_KEY = %q", spec.Env["CURSOR_API_KEY"])
		}
	})

	t.Run("approve-mcps only when MCP config is set and fast is explicit", func(t *testing.T) {
		spec, err := adapter.BuildCommandSpec(Invocation{
			PromptFile:    "/workspace/.factory/prompt with spaces.md",
			Model:         "grok-4.7-fast",
			WorkDir:       "/workspace",
			MCPConfigPath: "/run/factory/mcp.json",
		})
		if err != nil {
			t.Fatalf("BuildCommandSpec() error = %v", err)
		}
		assertSubsequence(t, spec.Command, []string{"--force", "--trust"})
		assertSubsequence(t, spec.Command, []string{"--model", "grok-4.7-fast"})
		assertSubsequence(t, spec.Command, []string{"--workspace", "/workspace"})
		if !slices.Contains(spec.Command, "--approve-mcps") {
			t.Fatalf("expected --approve-mcps in %v", spec.Command)
		}
		if spec.Env["FACTORY_MCP_CONFIG"] != "/run/factory/mcp.json" {
			t.Fatalf("FACTORY_MCP_CONFIG = %q", spec.Env["FACTORY_MCP_CONFIG"])
		}
		if !slices.Contains(spec.Command, "/workspace/.factory/prompt with spaces.md") {
			t.Fatalf("expected prompt file in %v", spec.Command)
		}
	})

	t.Run("rejects empty model so the CLI cannot default to Fast", func(t *testing.T) {
		if _, err := adapter.BuildCommand(Invocation{Prompt: "hi"}); err == nil {
			t.Fatal("expected error when model is empty")
		}
		if _, err := adapter.BuildCommand(Invocation{Model: "composer-2.5"}); err == nil {
			t.Fatal("expected error when prompt is empty")
		}
		if _, err := adapter.BuildCommand(Invocation{Prompt: "hi", Model: "-fast"}); err == nil {
			t.Fatal("expected error when model starts with '-'")
		}
	})

	t.Run("parses stream-json result usage", func(t *testing.T) {
		ndjson := strings.Join([]string{
			`{"type":"system","subtype":"init","model":"Composer 2.5","session_id":"s1"}`,
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Working"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"duration_ms":1500,"request_id":"req_1","result":"Implemented the change.","usage":{"input_tokens":1250,"output_tokens":340}}`,
		}, "\n")
		res, err := adapter.ParseOutput([]byte(ndjson), nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "Implemented the change." {
			t.Errorf("Output = %q", res.Output)
		}
		if res.TokensIn != 1250 || res.TokensOut != 340 {
			t.Errorf("tokens = (%d, %d), want (1250, 340)", res.TokensIn, res.TokensOut)
		}
		if res.CostUSD != 0 {
			t.Errorf("CostUSD = %v, want 0", res.CostUSD)
		}
	})

	t.Run("accepts camelCase usage on the result event", func(t *testing.T) {
		raw := `{"type":"result","subtype":"success","is_error":false,"duration_ms":10,"request_id":"req_2","result":"Done.","usage":{"inputTokens":8,"outputTokens":3}}`
		res, err := adapter.ParseOutput([]byte(raw), nil)
		if err != nil {
			t.Fatalf("ParseOutput() error = %v", err)
		}
		if res.Output != "Done." || res.TokensIn != 8 || res.TokensOut != 3 {
			t.Fatalf("result = %+v", res)
		}
	})
}

func TestCursorAdapter_ClassifyPoolExhaustion(t *testing.T) {
	adapter := NewCursorAdapter()
	cases := []struct {
		name      string
		exitCode  int
		stdout    string
		stderr    string
		wantQuota bool
	}{
		{
			name:      "weekly pool in stderr",
			exitCode:  1,
			stderr:    "Error: weekly usage pool exhausted for Cursor models",
			wantQuota: true,
		},
		{
			name:      "usage limit on is_error result",
			exitCode:  0,
			stdout:    `{"type":"result","subtype":"error","is_error":true,"request_id":"req_q","result":"You've hit your usage limit for included Cursor models"}`,
			wantQuota: true,
		},
		{
			name:      "non-quota failure stays a failure",
			exitCode:  1,
			stdout:    `{"type":"result","subtype":"error","is_error":true,"result":"tests failed"}`,
			wantQuota: false,
		},
		{
			name:      "successful text that mentions the pool is not exhaustion",
			exitCode:  0,
			stdout:    `{"type":"result","subtype":"success","is_error":false,"result":"Documented the weekly usage pool in the README."}`,
			wantQuota: false,
		},
		{
			name:      "exit zero stderr mentioning cursor models is not exhaustion",
			exitCode:  0,
			stdout:    `{"type":"result","subtype":"success","is_error":false,"result":"done"}`,
			stderr:    "using cursor models",
			wantQuota: false,
		},
		{
			name:      "exit zero stderr usage limit without is_error is not exhaustion",
			exitCode:  0,
			stdout:    `{"type":"result","subtype":"success","is_error":false,"result":"done"}`,
			stderr:    "usage limit mentioned in a side channel",
			wantQuota: false,
		},
		{
			name:      "cursor models phrase alone is not a quota signal",
			exitCode:  1,
			stderr:    "Error: failed while selecting cursor models",
			wantQuota: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qErr := adapter.ClassifyQuotaError(tc.exitCode, []byte(tc.stdout), []byte(tc.stderr))
			if tc.wantQuota {
				if qErr == nil {
					t.Fatal("ClassifyQuotaError() = nil, want *QuotaError")
				}
				if !errors.Is(qErr, ErrQuotaExhausted) {
					t.Fatal("expected ErrQuotaExhausted")
				}
				if qErr.Harness != "cursor" {
					t.Fatalf("Harness = %q, want cursor", qErr.Harness)
				}
			} else if qErr != nil {
				t.Fatalf("ClassifyQuotaError() = %v, want nil", qErr)
			}
		})
	}
}

func TestRegistry_UnknownHarnessReturnsError(t *testing.T) {
	reg := NewDefaultRegistry()

	for _, name := range []string{"claude-code", "codex", "antigravity", "cursor"} {
		a, err := reg.Get(name)
		if err != nil {
			t.Fatalf("Get(%q) unexpected error = %v", name, err)
		}
		if a == nil || a.Name() != name {
			t.Fatalf("Get(%q) = %v, want adapter with Name() == %q", name, a, name)
		}
	}

	if _, err := reg.Get("unknown-harness"); err == nil {
		t.Fatal("Get(\"unknown-harness\") expected error, got nil")
	}
	if _, err := reg.Get(""); err == nil {
		t.Fatal("Get(\"\") expected error, got nil")
	}
}

func assertSubsequence(t *testing.T, haystack []string, needle []string) {
	t.Helper()
	for i := 0; i <= len(haystack)-len(needle); i++ {
		if slices.Equal(haystack[i:i+len(needle)], needle) {
			return
		}
	}
	t.Fatalf("command %v does not contain contiguous subsequence %v", haystack, needle)
}

func TestAdapters_ReasoningEffortAndHarnessArgs(t *testing.T) {
	t.Run("codex maps reasoning_effort and appends harness_args before prompt", func(t *testing.T) {
		adapter := NewCodexAdapter()

		lowCmd, err := adapter.BuildCommand(Invocation{
			Model:           "sol-6.2",
			ReasoningEffort: "low",
			HarnessArgs:     []string{"--no-daemon"},
			WorkDir:         "/workspace",
			PromptFile:      "/workspace/.factory/prompt.txt",
		})
		if err != nil {
			t.Fatalf("BuildCommand(low) error = %v", err)
		}
		highCmd, err := adapter.BuildCommand(Invocation{
			Model:           "sol-6.2",
			ReasoningEffort: "high",
			HarnessArgs:     []string{"--no-daemon"},
			WorkDir:         "/workspace",
			PromptFile:      "/workspace/.factory/prompt.txt",
		})
		if err != nil {
			t.Fatalf("BuildCommand(high) error = %v", err)
		}

		if slices.Equal(lowCmd, highCmd) {
			t.Fatalf("expected low and high reasoning_effort invocations to differ, both got %v", lowCmd)
		}
		assertSubsequence(t, lowCmd, []string{
			"--model", "sol-6.2",
			"-c", "model_reasoning_effort=low",
			"--json",
			"--cd", "/workspace",
			"--no-daemon",
			"-",
		})
		assertSubsequence(t, highCmd, []string{
			"--model", "sol-6.2",
			"-c", "model_reasoning_effort=high",
			"--json",
			"--cd", "/workspace",
			"--no-daemon",
			"-",
		})
	})

	t.Run("claude-code maps reasoning_effort to --effort and appends harness_args", func(t *testing.T) {
		adapter := NewClaudeCodeAdapter()

		lowCmd, err := adapter.BuildCommand(Invocation{
			Model:           "claude-sonnet-4-6",
			ReasoningEffort: "low",
			HarnessArgs:     []string{"--verbose"},
		})
		if err != nil {
			t.Fatalf("BuildCommand(low) error = %v", err)
		}
		highCmd, err := adapter.BuildCommand(Invocation{
			Model:           "claude-sonnet-4-6",
			ReasoningEffort: "high",
			HarnessArgs:     []string{"--verbose"},
		})
		if err != nil {
			t.Fatalf("BuildCommand(high) error = %v", err)
		}
		if slices.Equal(lowCmd, highCmd) {
			t.Fatalf("expected claude low and high invocations to differ, both got %v", lowCmd)
		}
		assertSubsequence(t, lowCmd, []string{"--model", "claude-sonnet-4-6", "--effort", "low", "--verbose"})
		assertSubsequence(t, highCmd, []string{"--model", "claude-sonnet-4-6", "--effort", "high", "--verbose"})
	})

	t.Run("opencode refuses reasoning_effort and inserts harness_args before separator", func(t *testing.T) {
		adapter := NewOpenCodeAdapter()
		if _, err := adapter.BuildCommand(Invocation{
			Model:           "deepseek-reasoner",
			Prompt:          "fix tests",
			ReasoningEffort: "high",
		}); err == nil {
			t.Fatal("expected opencode to reject reasoning_effort")
		}
		cmd, err := adapter.BuildCommand(Invocation{
			Model:       "deepseek-reasoner",
			Prompt:      "fix tests",
			HarnessArgs: []string{"--no-daemon", "", "--timeout", "60"},
		})
		if err != nil {
			t.Fatalf("BuildCommand() error = %v", err)
		}
		want := []string{
			"opencode", "run",
			"--model", "deepseek-reasoner",
			"--format", "json",
			"--no-daemon", "--timeout", "60",
			"--", "fix tests",
		}
		if !slices.Equal(cmd, want) {
			t.Fatalf("BuildCommand() = %v, want %v", cmd, want)
		}
	})

	t.Run("pi refuses reasoning_effort and inserts harness_args before separator", func(t *testing.T) {
		adapter := NewPiAdapter()
		if _, err := adapter.BuildCommand(Invocation{
			Model:           "deepseek-chat",
			Prompt:          "fix tests",
			ReasoningEffort: "medium",
		}); err == nil {
			t.Fatal("expected pi to reject reasoning_effort")
		}
		cmd, err := adapter.BuildCommand(Invocation{
			Model:       "deepseek-chat",
			Prompt:      "fix tests",
			HarnessArgs: []string{"--no-daemon"},
		})
		if err != nil {
			t.Fatalf("BuildCommand() error = %v", err)
		}
		want := []string{
			"pi", "--print",
			"--model", "deepseek-chat",
			"--output-format", "json",
			"--no-daemon",
			"--", "fix tests",
		}
		if !slices.Equal(cmd, want) {
			t.Fatalf("BuildCommand() = %v, want %v", cmd, want)
		}
	})

	t.Run("all adapters reject invalid reasoning_effort", func(t *testing.T) {
		adapters := []Adapter{
			NewCodexAdapter(),
			NewClaudeCodeAdapter(),
			NewOpenCodeAdapter(),
			NewPiAdapter(),
		}
		for _, a := range adapters {
			if _, err := a.BuildCommand(Invocation{
				Model:           "sol-6.2",
				Prompt:          "hello",
				ReasoningEffort: "ultra",
			}); err == nil {
				t.Errorf("%s: expected error for invalid reasoning_effort, got nil", a.Name())
			}
		}
	})
}

func TestCodexAdapter_ClassifyQuotaError(t *testing.T) {
	adapter := NewCodexAdapter()

	cases := []struct {
		name      string
		exitCode  int
		stdout    string
		stderr    string
		wantQuota bool
	}{
		{
			name:     "chatgpt usage limit turn.failed",
			exitCode: 1,
			stdout: `{"type":"thread.started","thread_id":"01a22f55"}
{"type":"turn.started"}
{"type":"error","message":"You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or try again at 4:52 AM."}
{"type":"turn.failed","error":{"message":"You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or try again at 4:52 AM."}}`,
			wantQuota: true,
		},
		{
			name:     "rate limit 429 error",
			exitCode: 1,
			stdout: `{"type":"turn.failed","error":{"message":"HTTP 429: rate limit exceeded"}}`,
			wantQuota: true,
		},
		{
			name:      "ordinary task failure is not quota",
			exitCode:  1,
			stdout:    `{"type":"turn.failed","error":{"message":"compilation failed in main.go"}}`,
			wantQuota: false,
		},
		{
			name:      "exit zero with assistant message mentioning usage limit is not quota",
			exitCode:  0,
			stdout:    `{"type":"item.completed","item":{"type":"agent_message","text":"handled usage limit error"}}`,
			wantQuota: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qErr := adapter.ClassifyQuotaError(tc.exitCode, []byte(tc.stdout), []byte(tc.stderr))
			if tc.wantQuota {
				if qErr == nil {
					t.Fatal("ClassifyQuotaError() = nil, want *QuotaError")
				}
				if !errors.Is(qErr, ErrQuotaExhausted) {
					t.Errorf("errors.Is(qErr, ErrQuotaExhausted) = false")
				}
				if qErr.Harness != "codex" {
					t.Errorf("qErr.Harness = %q, want codex", qErr.Harness)
				}
			} else if qErr != nil {
				t.Fatalf("ClassifyQuotaError() = %v, want nil", qErr)
			}
		})
	}
}
