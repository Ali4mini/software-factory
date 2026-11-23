package backup_test

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/backup"
	"github.com/Ali4mini/software-factory/internal/store"
)

func TestSnapshotAndRestore_KeepsRunHistoryAndOmitsEnv(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "factory.yaml"), []byte("api_version: v1\nproject:\n  name: komak\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docker-compose.yml"), []byte("name: factory-komak\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# komak\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	secret := "FACTORY_GITHUB_TOKEN=ghp_super_secret_token"
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(root, "state", "factory.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open live store: %v", err)
	}
	run := store.Run{
		ID:          "run-komak-1",
		IssueNumber: 7,
		IssueTitle:  "Keep the factory memory",
		IssueURL:    "https://github.com/acme/komak/issues/7",
		Branch:      "factory/issue-7",
		Status:      "merged",
		CurrentStep: "release",
		RiskLevel:   "low",
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	outDir := t.TempDir()
	// Leave the live store open so the snapshot has to be consistent with a writer attached.
	res, err := backup.Snapshot(ctx, backup.Options{
		Root:       root,
		Project:    "komak",
		OutputDir:  outDir,
		RetainDays: 14,
		Now:        time.Date(2026, 11, 23, 3, 30, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	archive, err := os.ReadFile(res.ArchivePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(archive), "ghp_super_secret_token") {
		t.Fatal("archive contains the .env secret")
	}
	names := tarNames(t, res.ArchivePath)
	for _, name := range names {
		if strings.HasSuffix(name, ".env") || strings.Contains(name, ".env") {
			t.Fatalf("archive included secret path %q in %v", name, names)
		}
	}

	dest := t.TempDir()
	if err := backup.Restore(res.ArchivePath, dest); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, ".env")); !os.IsNotExist(err) {
		t.Fatalf("restored .env should be absent, stat err=%v", err)
	}
	restored, err := store.Open(filepath.Join(dest, "state", "factory.db"))
	if err != nil {
		t.Fatalf("open restored store: %v", err)
	}
	defer restored.Close()
	got, err := restored.GetRun(ctx, "run-komak-1")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.IssueTitle != run.IssueTitle || got.Status != "merged" || got.IssueNumber != 7 {
		t.Fatalf("restored run = %+v", got)
	}
	cfg, err := os.ReadFile(filepath.Join(dest, "factory.yaml"))
	if err != nil || !strings.Contains(string(cfg), "komak") {
		t.Fatalf("restored factory.yaml = %q err=%v", cfg, err)
	}
}

func TestSnapshot_PrunesArchivesOlderThanRetention(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "factory.yaml"), []byte("api_version: v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "state", "factory.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, store.Run{
		ID: "run-old", IssueNumber: 1, IssueTitle: "old", Status: "queued", CurrentStep: "spec", RiskLevel: "low",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	oldName := "factory-backup-komak-20261101T030000Z.tar.gz"
	if err := os.WriteFile(filepath.Join(outDir, oldName), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Snapshot(ctx, backup.Options{
		Root:       root,
		Project:    "komak",
		OutputDir:  outDir,
		RetainDays: 14,
		Now:        time.Date(2026, 11, 23, 3, 30, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, oldName)); !os.IsNotExist(err) {
		t.Fatalf("expected old archive to be pruned, stat err=%v", err)
	}
}

func tarNames(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var names []string
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, hdr.Name)
	}
	return names
}
