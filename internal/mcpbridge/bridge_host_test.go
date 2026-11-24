package mcpbridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

func TestBridge_WithHostMode_WritesHostPathsInMCPConfig(t *testing.T) {
	host := pluginhost.NewHost()
	toolBin := filepath.Join(t.TempDir(), "factory-tool")
	if err := os.WriteFile(toolBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake factory-tool: %v", err)
	}

	b := NewBridge(host).
		WithBaseDir(t.TempDir()).
		WithHostMode(toolBin)

	// StartForRun validates plugins; test writeMCPConfig + hostMode via a registered dummy or directly
	// checking hostMode fields + StartForRun with empty plugins list (Wait: validateToolPlugins requires >=1?).
	// Let's register a lightweight builtin tool plugin or check validateToolPlugins.
	_ = b
	mcpPath := filepath.Join(t.TempDir(), "mcp.json")
	sockPath := filepath.Join(t.TempDir(), "tool.sock")
	if err := writeMCPConfig(mcpPath, b.containerToolBinaryPath, sockPath, []string{"docs"}); err != nil {
		t.Fatalf("writeMCPConfig: %v", err)
	}

	raw, err := os.ReadFile(mcpPath)
	if err != nil {
		t.Fatalf("read mcp.json: %v", err)
	}
	var parsed mcpConfigFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal mcp.json: %v", err)
	}
	entry, ok := parsed.MCPServers["docs"]
	if !ok {
		t.Fatalf("expected docs entry in mcpServers, got %+v", parsed.MCPServers)
	}
	if entry.Command != toolBin {
		t.Fatalf("entry.Command = %q, want %q", entry.Command, toolBin)
	}
	joinedArgs := strings.Join(entry.Args, " ")
	if !strings.Contains(joinedArgs, sockPath) {
		t.Fatalf("expected args to reference host socket %q, got %v", sockPath, entry.Args)
	}
	if strings.Contains(joinedArgs, DefaultContainerSocketPath) || strings.Contains(entry.Command, DefaultContainerToolBinaryPath) {
		t.Fatalf("host mode must not reference container paths: cmd=%q args=%v", entry.Command, entry.Args)
	}
	if !b.hostMode {
		t.Fatalf("expected b.hostMode == true")
	}

	// Verify StartForRun with cancelled ctx still respects validation before socket creation.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.StartForRun(ctx, "run-host-1", []string{"docs"}); err == nil {
		t.Fatalf("expected error on cancelled context")
	}
}
