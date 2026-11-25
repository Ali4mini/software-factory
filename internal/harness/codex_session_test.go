package harness

import (
	"slices"
	"strings"
	"testing"
)

func TestCodexAdapter_SessionPersistAndResume(t *testing.T) {
	adapter := NewCodexAdapter()

	// PersistSession omits --ephemeral.
	cmd, err := adapter.BuildCommand(Invocation{
		Model:          "gpt-6.2-sol",
		WorkDir:        "/workspace",
		Prompt:         "plan this",
		PersistSession: true,
	})
	if err != nil {
		t.Fatalf("BuildCommand persist: %v", err)
	}
	if slices.Contains(cmd, "--ephemeral") {
		t.Fatalf("expected --ephemeral to be omitted when PersistSession=true, got %v", cmd)
	}

	// SessionID builds `codex exec resume ... <sessionID>` without --cd.
	resumeCmd, err := adapter.BuildCommand(Invocation{
		Model:           "gpt-6.2-sol",
		ReasoningEffort: "high",
		WorkDir:         "/workspace",
		PromptFile:      "/workspace/.factory-prompt-step-1.txt",
		SessionID:       "01a20fa8-cf9d-7f91-8d38-4f017919e861",
		PersistSession:  true,
	})
	if err != nil {
		t.Fatalf("BuildCommand resume: %v", err)
	}
	joined := strings.Join(resumeCmd, " ")
	if !strings.Contains(joined, "codex exec resume") {
		t.Fatalf("expected codex exec resume command, got %q", joined)
	}
	if strings.Contains(joined, "--cd") {
		t.Fatalf("codex exec resume must not include --cd, got %q", joined)
	}
	if !strings.Contains(joined, "01a20fa8-cf9d-7f91-8d38-4f017919e861 -") {
		t.Fatalf("expected session ID followed by stdin '-', got %q", joined)
	}

	// ParseOutput extracts thread_id into Result.SessionID.
	stdout := []byte(`{"type":"thread.started","thread_id":"01a20fa8-cf9d-7f91-8d38-4f017919e861"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{"input_tokens":100,"output_tokens":20}}`)
	res, err := adapter.ParseOutput(stdout, nil)
	if err != nil {
		t.Fatalf("ParseOutput: %v", err)
	}
	if res.SessionID != "01a20fa8-cf9d-7f91-8d38-4f017919e861" {
		t.Fatalf("SessionID = %q, want 01a20fa8-cf9d-7f91-8d38-4f017919e861", res.SessionID)
	}
	if res.Output != "done" {
		t.Fatalf("Output = %q, want done", res.Output)
	}
}
