package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

func TestRetroPlugin_ManifestAndHealthViaStdio(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"plugin.manifest","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"plugin.health","params":{}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	handlers := map[string]pluginhost.RPCHandler{
		pluginhost.MethodAgentRun: handleAgentRun,
	}
	if err := pluginhost.ServeStdio(context.Background(), strings.NewReader(input), &out, retroManifest, handlers); err != nil {
		t.Fatalf("ServeStdio() error = %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d response lines, want 2:\n%s", len(lines), out.String())
	}

	byID := make(map[string]pluginhost.RPCResponse, len(lines))
	for _, line := range lines {
		var resp pluginhost.RPCResponse
		dec := json.NewDecoder(strings.NewReader(line))
		dec.UseNumber()
		if err := dec.Decode(&resp); err != nil {
			t.Fatalf("unmarshal response line %q: %v", line, err)
		}
		byID[fmt.Sprint(resp.ID)] = resp
	}

	manifestResp, ok := byID["1"]
	if !ok {
		t.Fatalf("missing response for id 1: %+v", byID)
	}
	if manifestResp.Error != nil {
		t.Fatalf("manifest error = %+v", manifestResp.Error)
	}
	var m pluginhost.Manifest
	if err := json.Unmarshal(manifestResp.Result, &m); err != nil {
		t.Fatalf("unmarshal manifest result: %v", err)
	}
	if m.Name != "retro" || m.API != "^1" {
		t.Fatalf("manifest = %+v, want name=retro api=^1", m)
	}
	if len(m.Provides) != 1 || m.Provides[0].Kind != "agent" || m.Provides[0].Role != "retro" {
		t.Fatalf("manifest.Provides = %+v, want [{Kind:agent Role:retro}]", m.Provides)
	}

	healthResp, ok := byID["2"]
	if !ok {
		t.Fatalf("missing response for id 2: %+v", byID)
	}
	if healthResp.Error != nil {
		t.Fatalf("health error = %+v", healthResp.Error)
	}
	var hs pluginhost.HealthStatus
	if err := json.Unmarshal(healthResp.Result, &hs); err != nil {
		t.Fatalf("unmarshal health result: %v", err)
	}
	if !hs.OK {
		t.Fatalf("health.OK = false, want true (%+v)", hs)
	}

	// Verify invalid mode returns ErrCodeInvalidParams.
	badParams, _ := json.Marshal(pluginhost.AgentRunParams{Mode: "bogus"})
	_, rpcErr := handleAgentRun(context.Background(), badParams)
	if rpcErr == nil {
		t.Fatalf("expected RPC error for unsupported mode")
	}
}

func TestRetroPlugin_PreparePromptEncodesPrincipleP2(t *testing.T) {
	t.Parallel()

	remaining := 2
	params := pluginhost.AgentRunParams{
		Mode:            "prepare",
		RunID:           "retro-run-1",
		Step:            "retro",
		ProjectRepo:     "Ali4mini/pilot-app",
		CoreRepo:        "Ali4mini/software-factory",
		ProjectRules:    "Use structured JSON errors.",
		VerifySummary:   "test: go test ./... | lint: golangci-lint run",
		MaxPRsRemaining: &remaining,
		Clusters: []pluginhost.RetroCluster{
			{
				PatternHash:              "hash-lint-01",
				Category:                 "review_rule_violation",
				Signature:                "review_rule: missing context.Context first arg",
				Occurrences:              4,
				RunIDs:                   []string{"run-1", "run-2", "run-3", "run-4"},
				SampleLogs:               []string{"[rule] api/handler.go: missing ctx parameter"},
				PreferDeterministicCheck: true,
			},
		},
	}

	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	anyRes, err := handleAgentRun(context.Background(), raw)
	if err != nil {
		t.Fatalf("handleAgentRun(prepare) error = %v", err)
	}
	res, ok := anyRes.(pluginhost.AgentRunResult)
	if !ok {
		t.Fatalf("unexpected result type %T", anyRes)
	}
	if res.Status != "done" {
		t.Fatalf("Status = %q, want done", res.Status)
	}

	lowerPrompt := strings.ToLower(res.Prompt)
	for _, want := range []string{
		"deterministic",
		"verify",
		"lint",
		"template",
		"prose",
		"project_pr",
		"project_issue",
		"core_issue",
		"ali4mini/pilot-app",
		"ali4mini/software-factory",
		"hash-lint-01",
		"review_rule: missing context.context first arg",
		"never propose a pr",
	} {
		if !strings.Contains(lowerPrompt, want) {
			t.Errorf("retro prompt missing %q\nprompt:\n%s", want, res.Prompt)
		}
	}
	for _, marker := range []string{
		pluginhost.FactoryJSONStartMarker,
		pluginhost.FactoryJSONEndMarker,
		`"proposals"`,
		`"pattern_hash"`,
		`"action_type"`,
		`"target_repo"`,
	} {
		if !strings.Contains(res.Prompt, marker) {
			t.Errorf("retro prompt missing marker/field %q", marker)
		}
	}
}

func TestRetroPlugin_ParseProposalsAndValidation(t *testing.T) {
	t.Parallel()

	t.Run("parses project_pr with files array, project_issue, and core_issue", func(t *testing.T) {
		rawOut := `Analysis complete. Here are the proposed actions:
<<<FACTORY_JSON>>>
{
  "status": "done",
  "summary": "Classified 3 recurring failure clusters",
  "proposals": [
    {
      "pattern_hash": "hash-1",
      "action_type": "project_pr",
      "title": "Add contextcheck linter to verify.lint",
      "body": "Enforces context.Context parameter via deterministic lint check.",
      "target_repo": "Ali4mini/pilot-app",
      "files": [
        {"path": "factory.yaml", "content": "verify:\n  lint: golangci-lint run --enable=contextcheck\n"}
      ],
      "summary": "Add contextcheck deterministic lint rule"
    },
    {
      "pattern_hash": "hash-2",
      "action_type": "core_issue",
      "title": "Fix sandbox cleanup race on preemption",
      "body": "Shared core sandbox runner should wait for container stop.",
      "target_repo": "Ali4mini/software-factory",
      "summary": "Report core sandbox cleanup race"
    },
    {
      "pattern_hash": "hash-3",
      "action_type": "project_issue",
      "title": "Clarify retry backoff semantics in billing client",
      "body": "Requires product decision on idempotency key TTL.",
      "target_repo": "Ali4mini/pilot-app",
      "summary": "Open human judgment issue"
    }
  ]
}
<<<END_FACTORY_JSON>>>`

		params := pluginhost.AgentRunParams{
			RunID:          "retro-run-2",
			RawAgentOutput: rawOut, // empty Mode exercises auto-detect -> parse
			Usage:          &pluginhost.Usage{TokensIn: 800, TokensOut: 320, CostUSD: 0.01},
		}
		rawParams, _ := json.Marshal(params)
		anyRes, err := handleAgentRun(context.Background(), rawParams)
		if err != nil {
			t.Fatalf("handleAgentRun(auto parse) error = %v", err)
		}
		res := anyRes.(pluginhost.AgentRunResult)
		if res.Status != "done" {
			t.Fatalf("Status = %q, want done (summary=%q)", res.Status, res.Summary)
		}
		if len(res.Proposals) != 3 {
			t.Fatalf("len(Proposals) = %d, want 3", len(res.Proposals))
		}
		if res.Proposals[0].ActionType != "project_pr" || len(res.Proposals[0].Files) != 1 || res.Proposals[0].Files[0].Path != "factory.yaml" {
			t.Errorf("proposal[0] = %+v", res.Proposals[0])
		}
		if res.Proposals[1].ActionType != "core_issue" || res.Proposals[1].TargetRepo != "Ali4mini/software-factory" {
			t.Errorf("proposal[1] = %+v", res.Proposals[1])
		}
		if res.Proposals[2].ActionType != "project_issue" {
			t.Errorf("proposal[2] = %+v", res.Proposals[2])
		}
		if res.Usage.TokensIn != 800 || res.Usage.TokensOut != 320 {
			t.Errorf("Usage = %+v", res.Usage)
		}
	})

	t.Run("parses project_pr with files map or patch", func(t *testing.T) {
		rawOut := `<<<FACTORY_JSON>>>
{
  "status": "done",
  "summary": "Two PRs",
  "proposals": [
    {
      "pattern_hash": "hash-map",
      "action_type": "project_pr",
      "title": "Update verify script",
      "body": "Add strict flag",
      "target_repo": "Ali4mini/pilot-app",
      "files": {"scripts/verify.sh": "#!/bin/sh\nset -eu\n"},
      "summary": "Update verify.sh"
    },
    {
      "pattern_hash": "hash-patch",
      "action_type": "project_pr",
      "title": "Patch Makefile",
      "body": "Add lint target",
      "target_repo": "Ali4mini/pilot-app",
      "patch": "diff --git a/Makefile b/Makefile\n--- a/Makefile\n+++ b/Makefile\n@@ -1 +1,2 @@\n test:\n+lint:\n",
      "summary": "Add lint target"
    }
  ]
}
<<<END_FACTORY_JSON>>>`

		params := pluginhost.AgentRunParams{
			Mode:           "parse",
			RawAgentOutput: rawOut,
		}
		rawParams, _ := json.Marshal(params)
		anyRes, err := handleAgentRun(context.Background(), rawParams)
		if err != nil {
			t.Fatalf("handleAgentRun(parse) error = %v", err)
		}
		res := anyRes.(pluginhost.AgentRunResult)
		if res.Status != "done" || len(res.Proposals) != 2 {
			t.Fatalf("got status=%q len=%d, want done/2 (summary=%q)", res.Status, len(res.Proposals), res.Summary)
		}
		if len(res.Proposals[0].Files) != 1 || res.Proposals[0].Files[0].Path != "scripts/verify.sh" {
			t.Errorf("map files = %+v", res.Proposals[0].Files)
		}
		if !strings.Contains(res.Proposals[1].Patch, "diff --git") {
			t.Errorf("patch = %q", res.Proposals[1].Patch)
		}
	})

	t.Run("rejects invalid action_type and missing changes on project_pr", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  string
		}{
			{
				name: "invalid action_type",
				raw:  `<<<FACTORY_JSON>>>{"status":"done","proposals":[{"pattern_hash":"h1","action_type":"core_pr","title":"Bad","body":"x","target_repo":"Ali4mini/software-factory"}]}<<<END_FACTORY_JSON>>>`,
			},
			{
				name: "missing pattern_hash",
				raw:  `<<<FACTORY_JSON>>>{"status":"done","proposals":[{"action_type":"project_issue","title":"No hash","body":"x","target_repo":"Ali4mini/pilot-app"}]}<<<END_FACTORY_JSON>>>`,
			},
			{
				name: "project_pr without files or patch",
				raw:  `<<<FACTORY_JSON>>>{"status":"done","proposals":[{"pattern_hash":"h1","action_type":"project_pr","title":"Empty PR","body":"x","target_repo":"Ali4mini/pilot-app"}]}<<<END_FACTORY_JSON>>>`,
			},
			{
				name: "non-json output",
				raw:  `no structured json at all`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				params := pluginhost.AgentRunParams{Mode: "parse", RawAgentOutput: tc.raw}
				rawParams, _ := json.Marshal(params)
				anyRes, err := handleAgentRun(context.Background(), rawParams)
				if err != nil {
					t.Fatalf("handleAgentRun error = %v", err)
				}
				res := anyRes.(pluginhost.AgentRunResult)
				if res.Status != "failed" {
					t.Fatalf("Status = %q, want failed (%+v)", res.Status, res)
				}
			})
		}
	})
}
