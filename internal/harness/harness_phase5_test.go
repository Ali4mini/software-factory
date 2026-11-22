package harness

import (
	"slices"
	"strings"
	"testing"
)

func TestOpenCodeAndPiAdapters_BuildCommandWithProxyBaseURL(t *testing.T) {
	t.Run("default registry includes opencode and pi alongside phase 0 adapters", func(t *testing.T) {
		reg := NewDefaultRegistry()
		for _, name := range []string{"claude-code", "codex", "opencode", "pi"} {
			a, err := reg.Get(name)
			if err != nil {
				t.Fatalf("Get(%q) unexpected error = %v", name, err)
			}
			if a == nil || a.Name() != name {
				t.Fatalf("Get(%q) = %v, want adapter with Name() == %q", name, a, name)
			}
		}
	})

	t.Run("opencode adapter validates model and prompt", func(t *testing.T) {
		adapter := NewOpenCodeAdapter()
		if adapter.Name() != "opencode" {
			t.Fatalf("Name() = %q, want opencode", adapter.Name())
		}
		if _, err := adapter.BuildCommand(Invocation{Prompt: "fix bug"}); err == nil {
			t.Fatal("expected error when model is empty")
		}
		if _, err := adapter.BuildCommand(Invocation{Model: "deepseek-reasoner"}); err == nil {
			t.Fatal("expected error when prompt and prompt_file are both empty")
		}
		if _, err := adapter.BuildCommand(Invocation{Model: "deepseek-reasoner", Prompt: "fix", MaxTurns: -1}); err == nil {
			t.Fatal("expected error when max_turns < 0")
		}
		if _, err := adapter.BuildCommand(Invocation{Model: "--bad-model", Prompt: "fix"}); err == nil {
			t.Fatal("expected error when model starts with '-'")
		}
	})

	t.Run("opencode and pi place -- separator before prompt starting with dashes and reject leading-dash model", func(t *testing.T) {
		oc := NewOpenCodeAdapter()
		for _, p := range []string{"--- frontmatter", "--flag-like-prompt"} {
			cmd, err := oc.BuildCommand(Invocation{Model: "deepseek-reasoner", Prompt: p})
			if err != nil {
				t.Fatalf("opencode BuildCommand(%q) error = %v", p, err)
			}
			want := []string{"opencode", "run", "--model", "deepseek-reasoner", "--format", "json", "--", p}
			if !slices.Equal(cmd, want) {
				t.Fatalf("opencode cmd = %v, want %v", cmd, want)
			}
		}

		pi := NewPiAdapter()
		if _, err := pi.BuildCommand(Invocation{Model: "-bad-model", Prompt: "fix"}); err == nil {
			t.Fatal("pi expected error when model starts with '-'")
		}
		for _, p := range []string{"--- frontmatter", "--flag-like-prompt"} {
			cmd, err := pi.BuildCommand(Invocation{Model: "deepseek-chat", Prompt: p})
			if err != nil {
				t.Fatalf("pi BuildCommand(%q) error = %v", p, err)
			}
			want := []string{"pi", "--print", "--model", "deepseek-chat", "--output-format", "json", "--", p}
			if !slices.Equal(cmd, want) {
				t.Fatalf("pi cmd = %v, want %v", cmd, want)
			}
		}
	})

	t.Run("opencode adapter builds non-interactive command and wires proxy base URLs without leaking raw keys", func(t *testing.T) {
		adapter := NewOpenCodeAdapter()
		proxyURL := "http://host.docker.internal:8081/"

		spec, err := adapter.BuildCommandSpec(Invocation{
			Model:        "deepseek-reasoner",
			Prompt:       "Fix the failing unit test in pkg/calc",
			WorkDir:      "/workspace",
			ProxyBaseURL: proxyURL,
			Env: map[string]string{
				"OPENAI_API_KEY":    "sk-raw-openai-secret",
				"ANTHROPIC_API_KEY": "sk-raw-anthropic-secret",
				"DEEPSEEK_API_KEY":  "sk-raw-deepseek-secret",
				"OPENAI_BASE_URL":   "https://api.openai.com/v1",
			},
			ExtraEnv: []string{"OPENROUTER_API_KEY=sk-raw-or-secret"},
		})
		if err != nil {
			t.Fatalf("BuildCommandSpec() error = %v", err)
		}

		wantCmd := []string{
			"opencode", "run",
			"--model", "deepseek-reasoner",
			"--format", "json",
			"--",
			"Fix the failing unit test in pkg/calc",
		}
		if !slices.Equal(spec.Command, wantCmd) {
			t.Fatalf("Command = %v, want %v", spec.Command, wantCmd)
		}

		// BuildCommand delegates to the same command slice.
		cmdOnly, err := adapter.BuildCommand(Invocation{
			Model:        "deepseek-reasoner",
			Prompt:       "Fix the failing unit test in pkg/calc",
			ProxyBaseURL: proxyURL,
		})
		if err != nil {
			t.Fatalf("BuildCommand() error = %v", err)
		}
		if !slices.Equal(cmdOnly, wantCmd) {
			t.Fatalf("BuildCommand() = %v, want %v", cmdOnly, wantCmd)
		}

		wantPrefix := "http://host.docker.internal:8081"
		for _, envKey := range []string{
			"OPENAI_BASE_URL",
			"ANTHROPIC_BASE_URL",
			"DEEPSEEK_BASE_URL",
			"OPENROUTER_BASE_URL",
			"OPENCODE_API_BASE_URL",
		} {
			val, ok := spec.Env[envKey]
			if !ok || !strings.HasPrefix(val, wantPrefix) {
				t.Errorf("%s = %q (ok=%v), want prefix %q", envKey, val, ok, wantPrefix)
			}
		}

		for k, v := range spec.Env {
			if strings.Contains(k, "API_KEY") || strings.Contains(v, "sk-raw-") || strings.Contains(v, "api.openai.com") {
				t.Fatalf("raw key or non-proxy provider URL leaked into env: %s=%q", k, v)
			}
		}
	})

	t.Run("opencode adapter supports prompt_file and FACTORY_LLM_PROXY_URL env", func(t *testing.T) {
		adapter := NewOpenCodeAdapter()
		spec, err := adapter.BuildCommandSpec(Invocation{
			PromptFile: "/workspace/.factory/prompt with spaces.txt",
			Model:      "openrouter/deepseek/deepseek-r1",
			Env: map[string]string{
				"FACTORY_LLM_PROXY_URL": "http://127.0.0.1:9099",
			},
		})
		if err != nil {
			t.Fatalf("BuildCommandSpec() error = %v", err)
		}
		assertSubsequence(t, spec.Command, []string{
			"opencode", "run", "--model", "openrouter/deepseek/deepseek-r1", "--format", "json", "--",
		})
		if !slices.Contains(spec.Command, "/workspace/.factory/prompt with spaces.txt") {
			t.Fatalf("expected prompt file in command %v", spec.Command)
		}
		if spec.Env["DEEPSEEK_BASE_URL"] != "http://127.0.0.1:9099/v1/deepseek" {
			t.Errorf("DEEPSEEK_BASE_URL = %q, want http://127.0.0.1:9099/v1/deepseek", spec.Env["DEEPSEEK_BASE_URL"])
		}
		if !strings.HasPrefix(spec.Env["OPENCODE_API_BASE_URL"], "http://127.0.0.1:9099") {
			t.Errorf("OPENCODE_API_BASE_URL = %q, want prefix http://127.0.0.1:9099", spec.Env["OPENCODE_API_BASE_URL"])
		}
	})

	t.Run("opencode ParseOutput handles usage input_tokens/output_tokens, prompt_tokens/completion_tokens, tokens.input/output, and plain-text fallback", func(t *testing.T) {
		adapter := NewOpenCodeAdapter()

		// Case 1: {usage:{input_tokens, output_tokens}, estimated_cost_usd}
		res1, err := adapter.ParseOutput([]byte(`{
			"result": "Applied patch cleanly.",
			"usage": {"input_tokens": 1100, "output_tokens": 250},
			"estimated_cost_usd": 0.0042
		}`), nil)
		if err != nil {
			t.Fatalf("ParseOutput case 1 error = %v", err)
		}
		if res1.Output != "Applied patch cleanly." || res1.TokensIn != 1100 || res1.TokensOut != 250 || res1.CostUSD != 0.0042 {
			t.Errorf("case 1 got %+v", res1)
		}

		// Case 2: {usage:{prompt_tokens, completion_tokens}, cost_usd}
		res2, err := adapter.ParseOutput([]byte(`{
			"text": "OpenAI-style response.",
			"usage": {"prompt_tokens": 800, "completion_tokens": 120},
			"cost_usd": 0.0019
		}`), nil)
		if err != nil {
			t.Fatalf("ParseOutput case 2 error = %v", err)
		}
		if res2.Output != "OpenAI-style response." || res2.TokensIn != 800 || res2.TokensOut != 120 || res2.CostUSD != 0.0019 {
			t.Errorf("case 2 got %+v", res2)
		}

		// Case 3: NDJSON stream with {tokens:{input, output}} and part.tokens
		ndjson := strings.Join([]string{
			`{"type":"text","part":{"type":"text","text":"Step 1 analysis"}}`,
			`{"type":"step_finish","part":{"type":"step-finish","cost":0.001,"tokens":{"input":300,"output":40}}}`,
			`{"type":"text","part":{"type":"text","text":"Final implementation complete"}}`,
			`{"type":"step_finish","cost":0.002,"tokens":{"input":500,"output":60}}`,
		}, "\n")
		res3, err := adapter.ParseOutput([]byte(ndjson), nil)
		if err != nil {
			t.Fatalf("ParseOutput case 3 error = %v", err)
		}
		if res3.Output != "Final implementation complete" || res3.TokensIn != 800 || res3.TokensOut != 100 {
			t.Errorf("case 3 got %+v", res3)
		}
		if res3.CostUSD < 0.0029 || res3.CostUSD > 0.0031 {
			t.Errorf("case 3 CostUSD = %v, want ~0.003", res3.CostUSD)
		}

		// Case 4: Plain-text fallback
		res4, err := adapter.ParseOutput([]byte("plain opencode stdout\n"), []byte("ignored stderr"))
		if err != nil {
			t.Fatalf("ParseOutput case 4 error = %v", err)
		}
		if res4.Output != "plain opencode stdout" || res4.TokensIn != 0 || res4.TokensOut != 0 || res4.CostUSD != 0 {
			t.Errorf("case 4 got %+v", res4)
		}
	})

	t.Run("pi adapter validates, builds non-interactive command, wires proxy env, and parses JSON/JSONL", func(t *testing.T) {
		adapter := NewPiAdapter()
		if adapter.Name() != "pi" {
			t.Fatalf("Name() = %q, want pi", adapter.Name())
		}
		if _, err := adapter.BuildCommand(Invocation{Prompt: "hello"}); err == nil {
			t.Fatal("expected error when model is empty")
		}
		if _, err := adapter.BuildCommand(Invocation{Model: "deepseek-chat"}); err == nil {
			t.Fatal("expected error when prompt and prompt_file are empty")
		}

		spec, err := adapter.BuildCommandSpec(Invocation{
			Model:        "deepseek-chat",
			Prompt:       "Implement feature X",
			ProxyBaseURL: "http://127.0.0.1:8181",
			Env: map[string]string{
				"DEEPSEEK_API_KEY": "sk-raw-leak",
				"PI_API_BASE_URL":  "https://api.pi.dev",
			},
		})
		if err != nil {
			t.Fatalf("BuildCommandSpec() error = %v", err)
		}

		wantCmd := []string{
			"pi", "--print",
			"--model", "deepseek-chat",
			"--output-format", "json",
			"--",
			"Implement feature X",
		}
		if !slices.Equal(spec.Command, wantCmd) {
			t.Fatalf("Command = %v, want %v", spec.Command, wantCmd)
		}

		for _, envKey := range []string{
			"PI_API_BASE_URL",
			"OPENAI_BASE_URL",
			"ANTHROPIC_BASE_URL",
			"DEEPSEEK_BASE_URL",
			"OPENROUTER_BASE_URL",
		} {
			val, ok := spec.Env[envKey]
			if !ok || !strings.HasPrefix(val, "http://127.0.0.1:8181") {
				t.Errorf("%s = %q (ok=%v), want prefix http://127.0.0.1:8181", envKey, val, ok)
			}
		}
		for k, v := range spec.Env {
			if strings.Contains(k, "API_KEY") || strings.Contains(v, "sk-raw-") || strings.Contains(v, "api.pi.dev") {
				t.Fatalf("raw key or non-proxy URL leaked into pi env: %s=%q", k, v)
			}
		}

		// PromptFile mode
		cmdPF, err := adapter.BuildCommand(Invocation{
			Model:      "deepseek-chat",
			PromptFile: "/workspace/.factory/prompt.txt",
		})
		if err != nil {
			t.Fatalf("BuildCommand(PromptFile) error = %v", err)
		}
		assertSubsequence(t, cmdPF, []string{"pi", "--print", "--model", "deepseek-chat", "--output-format", "json", "--"})
		if !slices.Contains(cmdPF, "/workspace/.factory/prompt.txt") {
			t.Fatalf("expected prompt file in command %v", cmdPF)
		}

		// JSONL parsing (Pi message_end / usage.input / usage.output / usage.cost.total)
		jsonl := strings.Join([]string{
			`{"type":"agent_start"}`,
			`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Pi finished cleanly."}],"usage":{"input":640,"output":180,"cost":{"total":0.0025}}}}`,
		}, "\n")
		resJSONL, err := adapter.ParseOutput([]byte(jsonl), nil)
		if err != nil {
			t.Fatalf("ParseOutput(JSONL) error = %v", err)
		}
		if resJSONL.Output != "Pi finished cleanly." || resJSONL.TokensIn != 640 || resJSONL.TokensOut != 180 || resJSONL.CostUSD != 0.0025 {
			t.Errorf("JSONL got %+v", resJSONL)
		}

		// Single JSON object with estimated_cost_usd
		resJSON, err := adapter.ParseOutput([]byte(`{
			"output": "Single JSON response",
			"usage": {"prompt_tokens": 200, "completion_tokens": 50},
			"estimated_cost_usd": 0.0008
		}`), nil)
		if err != nil {
			t.Fatalf("ParseOutput(JSON) error = %v", err)
		}
		if resJSON.Output != "Single JSON response" || resJSON.TokensIn != 200 || resJSON.TokensOut != 50 || resJSON.CostUSD != 0.0008 {
			t.Errorf("JSON got %+v", resJSON)
		}

		// Plain-text fallback
		resPlain, err := adapter.ParseOutput([]byte("plain pi output\n"), nil)
		if err != nil {
			t.Fatalf("ParseOutput(plain) error = %v", err)
		}
		if resPlain.Output != "plain pi output" {
			t.Errorf("plain got %+v", resPlain)
		}
	})

	t.Run("proxy URL normalizes trailing /v1 and rejects invalid proxy or fallback base URLs", func(t *testing.T) {
		oc := NewOpenCodeAdapter()
		spec, err := oc.BuildCommandSpec(Invocation{
			Model:        "deepseek-reasoner",
			Prompt:       "fix",
			ProxyBaseURL: "http://proxy:8081/v1/",
		})
		if err != nil {
			t.Fatalf("BuildCommandSpec(/v1/) error = %v", err)
		}
		if got := spec.Env["OPENAI_BASE_URL"]; got != "http://proxy:8081/v1/openai" {
			t.Errorf("OPENAI_BASE_URL = %q, want http://proxy:8081/v1/openai", got)
		}
		if got := spec.Env["OPENCODE_API_BASE_URL"]; got != "http://proxy:8081/v1/openai" {
			t.Errorf("OPENCODE_API_BASE_URL = %q, want http://proxy:8081/v1/openai", got)
		}

		invalidURLs := []string{
			"not-a-url",
			"ftp://proxy:8081",
			"http://",
			"http://user:pass@proxy:8081",
			"http://proxy:8081?token=1",
			"http://proxy:8081#frag",
		}
		for _, bad := range invalidURLs {
			if _, err := oc.BuildCommandSpec(Invocation{
				Model:        "deepseek-reasoner",
				Prompt:       "fix",
				ProxyBaseURL: bad,
			}); err == nil {
				t.Errorf("expected error for invalid ProxyBaseURL %q, got nil", bad)
			}
			if _, err := oc.BuildCommandSpec(Invocation{
				Model:  "deepseek-reasoner",
				Prompt: "fix",
				Env:    map[string]string{"OPENAI_BASE_URL": bad},
			}); err == nil {
				t.Errorf("expected error for invalid fallback OPENAI_BASE_URL %q, got nil", bad)
			}
		}
	})

	t.Run("parser handles error objects, skips echoed user lines, handles whitespace message, and updates tokens independently", func(t *testing.T) {
		oc := NewOpenCodeAdapter()

		// Error object payload {error: {message: "..."}}
		resErrObj, err := oc.ParseOutput([]byte(`{"error":{"message":"rate limit exceeded"}}`), nil)
		if err != nil {
			t.Fatalf("ParseOutput(error obj) error = %v", err)
		}
		if resErrObj.Output != "rate limit exceeded" {
			t.Errorf("error obj Output = %q, want %q", resErrObj.Output, "rate limit exceeded")
		}

		// Error string payload {error: "..."}
		resErrStr, err := oc.ParseOutput([]byte(`{"error":"bad request"}`), nil)
		if err != nil {
			t.Fatalf("ParseOutput(error str) error = %v", err)
		}
		if resErrStr.Output != "bad request" {
			t.Errorf("error str Output = %q, want %q", resErrStr.Output, "bad request")
		}

		// Whitespace-only message must not panic, echoed role:"user" lines must be ignored,
		// and summary result must update TokensIn and TokensOut independently.
		ndjson := strings.Join([]string{
			`{"role":"assistant","text":"assistant answer","message":"   ","usage":{"input_tokens":500,"output_tokens":50}}`,
			`{"role":"user","text":"echoed user prompt"}`,
			`{"role":"user","content":"echoed user content"}`,
			`{"role":"user","parts":[{"text":"echoed user part"}]}`,
			`{"type":"result","usage":{"input_tokens":400,"output_tokens":120}}`,
		}, "\n")
		resStream, err := oc.ParseOutput([]byte(ndjson), nil)
		if err != nil {
			t.Fatalf("ParseOutput(ndjson edge cases) error = %v", err)
		}
		if resStream.Output != "assistant answer" {
			t.Errorf("Output = %q, want %q", resStream.Output, "assistant answer")
		}
		if resStream.TokensIn != 500 || resStream.TokensOut != 120 {
			t.Errorf("tokens = (%d, %d), want (500, 120)", resStream.TokensIn, resStream.TokensOut)
		}

		// Unrecognized JSON object falls back to raw stdout rather than empty Result.
		resUnknown, err := oc.ParseOutput([]byte(`{"status":"ok"}`), nil)
		if err != nil {
			t.Fatalf("ParseOutput(unknown json) error = %v", err)
		}
		if resUnknown.Output != `{"status":"ok"}` {
			t.Errorf("unknown json Output = %q, want raw fallback", resUnknown.Output)
		}
	})
}

func TestAllAdapters_ForwardMCPConfigEnvInCommandSpec(t *testing.T) {
	t.Run("codex implements CommandSpecAdapter and includes FACTORY_MCP_CONFIG when set", func(t *testing.T) {
		codex := NewCodexAdapter()
		var specAdapter CommandSpecAdapter = codex
		spec, err := specAdapter.BuildCommandSpec(Invocation{
			Model:         "gpt-5-codex",
			PromptFile:    "/workspace/prompt.txt",
			WorkDir:       "/workspace",
			MCPConfigPath: "/run/factory/mcp.json",
			ProxyBaseURL:  "http://127.0.0.1:8082",
		})
		if err != nil {
			t.Fatalf("codex BuildCommandSpec() error = %v", err)
		}
		if spec.Env["FACTORY_MCP_CONFIG"] != "/run/factory/mcp.json" {
			t.Fatalf("codex FACTORY_MCP_CONFIG = %q, want /run/factory/mcp.json", spec.Env["FACTORY_MCP_CONFIG"])
		}
		if spec.Env["OPENAI_BASE_URL"] != "http://127.0.0.1:8082/v1/openai" {
			t.Fatalf("codex OPENAI_BASE_URL = %q, want http://127.0.0.1:8082/v1/openai", spec.Env["OPENAI_BASE_URL"])
		}

		noMCP, err := specAdapter.BuildCommandSpec(Invocation{
			Model:      "gpt-5-codex",
			PromptFile: "/workspace/prompt.txt",
		})
		if err != nil {
			t.Fatalf("codex BuildCommandSpec(no mcp) error = %v", err)
		}
		if _, exists := noMCP.Env["FACTORY_MCP_CONFIG"]; exists {
			t.Fatalf("expected no FACTORY_MCP_CONFIG when MCPConfigPath is empty, got %v", noMCP.Env)
		}
	})

	t.Run("opencode and pi include FACTORY_MCP_CONFIG when MCPConfigPath is set", func(t *testing.T) {
		adapters := []CommandSpecAdapter{
			NewOpenCodeAdapter(),
			NewPiAdapter(),
		}
		for _, a := range adapters {
			spec, err := a.BuildCommandSpec(Invocation{
				Model:         "deepseek-chat",
				Prompt:        "check tools",
				MCPConfigPath: "/run/factory/mcp.json",
			})
			if err != nil {
				t.Fatalf("%s BuildCommandSpec() error = %v", a.Name(), err)
			}
			if spec.Env["FACTORY_MCP_CONFIG"] != "/run/factory/mcp.json" {
				t.Fatalf("%s FACTORY_MCP_CONFIG = %q, want /run/factory/mcp.json", a.Name(), spec.Env["FACTORY_MCP_CONFIG"])
			}

			noMCP, err := a.BuildCommandSpec(Invocation{
				Model:  "deepseek-chat",
				Prompt: "check tools",
			})
			if err != nil {
				t.Fatalf("%s BuildCommandSpec(no mcp) error = %v", a.Name(), err)
			}
			if _, exists := noMCP.Env["FACTORY_MCP_CONFIG"]; exists {
				t.Fatalf("%s expected no FACTORY_MCP_CONFIG when MCPConfigPath is empty, got %v", a.Name(), noMCP.Env)
			}
		}
	})
}

