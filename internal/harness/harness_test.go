package harness

import (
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

func TestRegistry_UnknownHarnessReturnsError(t *testing.T) {
	reg := NewDefaultRegistry()

	for _, name := range []string{"claude-code", "codex"} {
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
