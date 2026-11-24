package statemachine

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/store"
)

func TestSaveRawAgentOutput_CapturedOnlyAfterPersistAndCapsBody(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "factory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.DiscardHandler)

	t.Run("write failure is not captured", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "not-a-directory")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		eng := &Engine{store: st, artifactDir: blocker, logger: logger}
		ref := eng.saveRawAgentOutput(ctx, "run-cap", nil, store.RawAgentOutput{
			StepName: "spec",
			Stdout:   "hello",
		})
		if ref.Captured || ref.ArtifactID != "" {
			t.Fatalf("failed save reported captured output: %+v", ref)
		}
	})

	t.Run("stored body is capped, mode 0600, and marked truncated", func(t *testing.T) {
		eng := &Engine{store: st, artifactDir: t.TempDir(), logger: logger}
		huge := strings.Repeat("A", store.MaxStoredRawOutputBytes+32) + "TAIL"
		ref := eng.saveRawAgentOutput(ctx, "run-cap", nil, store.RawAgentOutput{
			StepName: "build",
			Stdout:   huge,
			Stderr:   "side",
		})
		if !ref.Captured || ref.ArtifactID == "" {
			t.Fatalf("expected captured artifact, got %+v", ref)
		}
		info, err := os.Stat(ref.ArtifactPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %o, want 0600", info.Mode().Perm())
		}
		body, err := os.ReadFile(ref.ArtifactPath)
		if err != nil {
			t.Fatal(err)
		}
		var payload store.RawAgentOutput
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(payload.Stdout, "TAIL") || len(payload.Stdout) > store.MaxStoredRawOutputBytes {
			t.Fatalf("stored stdout was not capped: len=%d", len(payload.Stdout))
		}
		art, err := st.GetArtifact(ctx, ref.ArtifactID)
		if err != nil {
			t.Fatal(err)
		}
		var meta map[string]any
		if err := json.Unmarshal([]byte(art.MetadataJSON), &meta); err != nil {
			t.Fatal(err)
		}
		if meta["truncated"] != true {
			t.Fatalf("artifact metadata truncated = %v, want true", meta["truncated"])
		}
	})
}
