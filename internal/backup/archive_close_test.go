package backup

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteArchive_ClosesGzipOnMidWriteError(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(t.TempDir(), "partial.tar.gz")
	err := writeArchive(archive, root, filepath.Join(root, "missing.db"), "komak", time.Now().UTC())
	if err == nil {
		t.Fatal("expected mid-write error when factory.yaml is missing")
	}
	f, openErr := os.Open(archive)
	if openErr != nil {
		t.Fatalf("archive was not closed onto disk: %v", openErr)
	}
	defer f.Close()
	gz, gzErr := gzip.NewReader(f)
	if gzErr != nil {
		t.Fatalf("gzip writer was not closed (truncated archive): %v", gzErr)
	}
	if closeErr := gz.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
}
