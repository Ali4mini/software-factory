package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

func TestChatManifest(t *testing.T) {
	if chatManifest.Name != "chat" {
		t.Fatalf("manifest Name = %q, want chat", chatManifest.Name)
	}
	if chatManifest.API != "^1" {
		t.Fatalf("manifest API = %q, want ^1", chatManifest.API)
	}
	if len(chatManifest.Provides) != 1 || chatManifest.Provides[0].Kind != "agent" || chatManifest.Provides[0].Role != "chat" {
		t.Fatalf("manifest Provides = %+v, want [{Kind:agent Role:chat}]", chatManifest.Provides)
	}
	if chatManifest.Permissions.Filesystem != "none" {
		t.Fatalf("manifest Filesystem = %q, want none", chatManifest.Permissions.Filesystem)
	}
}

func TestHandleAgentRun_Prepare(t *testing.T) {
	params := pluginhost.AgentRunParams{
		Mode:         "prepare",
		ChatSnapshot: `{"runs":{"active":[{"id":"run-1","status":"running"}]}}`,
		ChatHistory: []pluginhost.ChatTurn{
			{Role: "user", Content: "Any active runs?"},
			{Role: "assistant", Content: "Yes, run-1 is running."},
		},
		ChatMessage: "What failed recently?",
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}

	resAny, err := handleAgentRun(context.Background(), raw)
	if err != nil {
		t.Fatalf("handleAgentRun(prepare) error = %v", err)
	}
	res := resAny.(pluginhost.AgentRunResult)
	if res.Status != "done" {
		t.Fatalf("Status = %q, want done", res.Status)
	}
	for _, want := range []string{
		"Factory Snapshot",
		"run-1",
		"Conversation History",
		"Any active runs?",
		"What failed recently?",
		pluginhost.FactoryJSONStartMarker,
		pluginhost.FactoryJSONEndMarker,
	} {
		if !strings.Contains(res.Prompt, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}

func TestHandleAgentRun_Parse(t *testing.T) {
	rawOut := `Thinking about the snapshot...
<<<FACTORY_JSON>>>
{
  "status": "done",
  "answer": "Run run-42 failed during verify due to lint error.",
  "citations": [
    {"kind": "RUN", "id": "run-42", "label": "Failed run"},
    {"kind": "artifact", "id": "art-9", "run_id": "run-42"},
    {"kind": "bogus", "id": "skip-me"},
    {"kind": "knob", "id": ""}
  ]
}
<<<END_FACTORY_JSON>>>`

	params := pluginhost.AgentRunParams{
		Mode:           "parse",
		RawAgentOutput: rawOut,
		Usage:          &pluginhost.Usage{TokensIn: 120, TokensOut: 45},
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}

	resAny, err := handleAgentRun(context.Background(), raw)
	if err != nil {
		t.Fatalf("handleAgentRun(parse) error = %v", err)
	}
	res := resAny.(pluginhost.AgentRunResult)
	if res.Status != "done" {
		t.Fatalf("Status = %q, want done (summary=%q)", res.Status, res.Summary)
	}
	if res.ChatAnswer != "Run run-42 failed during verify due to lint error." {
		t.Fatalf("ChatAnswer = %q", res.ChatAnswer)
	}
	if len(res.ChatCitations) != 2 {
		t.Fatalf("len(ChatCitations) = %d, want 2: %+v", len(res.ChatCitations), res.ChatCitations)
	}
	if res.ChatCitations[0].Kind != "run" || res.ChatCitations[0].ID != "run-42" {
		t.Errorf("citation[0] = %+v", res.ChatCitations[0])
	}
	if res.ChatCitations[1].Kind != "artifact" || res.ChatCitations[1].RunID != "run-42" {
		t.Errorf("citation[1] = %+v", res.ChatCitations[1])
	}
	if res.Usage.TokensIn != 120 || res.Usage.TokensOut != 45 {
		t.Errorf("Usage = %+v", res.Usage)
	}
}

func TestHandleAgentRun_ParseFallbackAndErrors(t *testing.T) {
	t.Run("plain text without markers falls back cleanly", func(t *testing.T) {
		raw, _ := json.Marshal(pluginhost.AgentRunParams{
			Mode:           "parse",
			RawAgentOutput: "All 3 runs are healthy.",
		})
		resAny, err := handleAgentRun(context.Background(), raw)
		if err != nil {
			t.Fatalf("unexpected rpc err: %v", err)
		}
		res := resAny.(pluginhost.AgentRunResult)
		if res.Status != "done" || res.ChatAnswer != "All 3 runs are healthy." {
			t.Fatalf("got Status=%q ChatAnswer=%q", res.Status, res.ChatAnswer)
		}
	})

	t.Run("partial malformed markers are stripped in fallback", func(t *testing.T) {
		raw, _ := json.Marshal(pluginhost.AgentRunParams{
			Mode:           "parse",
			RawAgentOutput: "Here is the summary.\n<<<FACTORY_JSON>>>\n{\"status\":\"done\",",
		})
		resAny, err := handleAgentRun(context.Background(), raw)
		if err != nil {
			t.Fatalf("unexpected rpc err: %v", err)
		}
		res := resAny.(pluginhost.AgentRunResult)
		if res.Status != "done" || res.ChatAnswer != "Here is the summary." {
			t.Fatalf("got Status=%q ChatAnswer=%q", res.Status, res.ChatAnswer)
		}
	})

	t.Run("empty output fails", func(t *testing.T) {
		raw, _ := json.Marshal(pluginhost.AgentRunParams{
			Mode:           "parse",
			RawAgentOutput: "   ",
		})
		resAny, err := handleAgentRun(context.Background(), raw)
		if err != nil {
			t.Fatalf("unexpected rpc err: %v", err)
		}
		res := resAny.(pluginhost.AgentRunResult)
		if res.Status != "failed" {
			t.Fatalf("Status = %q, want failed", res.Status)
		}
	})

	t.Run("unsupported mode", func(t *testing.T) {
		raw, _ := json.Marshal(pluginhost.AgentRunParams{Mode: "bogus"})
		_, err := handleAgentRun(context.Background(), raw)
		if err == nil {
			t.Fatalf("expected error for unsupported mode")
		}
	})
}
