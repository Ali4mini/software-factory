package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadTargets_ConfigFileAndEnv(t *testing.T) {
	t.Run("YAML config file", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "overview.yaml")
		raw := `targets:
  - name: web-app
    url: http://10.8.0.2:8080/
    read_only_token: secret-web-tok
  - name: android-app
    url: http://10.8.0.3:8080
    read_only_token: secret-android-tok
`
		if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}

		targets, err := loadTargets(cfgPath, "")
		if err != nil {
			t.Fatalf("loadTargets() error = %v", err)
		}
		if len(targets) != 2 {
			t.Fatalf("len(targets) = %d, want 2", len(targets))
		}
		if targets[0].Name != "web-app" || targets[0].URL != "http://10.8.0.2:8080" || targets[0].ReadOnlyToken != "secret-web-tok" {
			t.Fatalf("unexpected target[0]: %+v", targets[0])
		}
		if targets[1].Name != "android-app" || targets[1].URL != "http://10.8.0.3:8080" {
			t.Fatalf("unexpected target[1]: %+v", targets[1])
		}
	})

	t.Run("JSON env var", func(t *testing.T) {
		rawJSON := `[{"name":"cpp-core","url":"http://10.8.0.4:8080","read_only_token":"tok-cpp"}]`
		targets, err := loadTargets("", rawJSON)
		if err != nil {
			t.Fatalf("loadTargets() error = %v", err)
		}
		if len(targets) != 1 || targets[0].Name != "cpp-core" || targets[0].ReadOnlyToken != "tok-cpp" {
			t.Fatalf("unexpected targets: %+v", targets)
		}
	})

	t.Run("invalid JSON returns error", func(t *testing.T) {
		if _, err := loadTargets("", `{not-json`); err == nil {
			t.Fatal("expected error for invalid JSON")
		}
	})

	t.Run("empty config returns nil without error", func(t *testing.T) {
		targets, err := loadTargets("", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(targets) != 0 {
			t.Fatalf("expected 0 targets, got %d", len(targets))
		}
	})
}

func TestRunErr_RejectsInvalidFlagsAndShutsDownCleanly(t *testing.T) {
	var stderr bytes.Buffer
	code := run([]string{"--timeout", "0s"}, func(string) string { return "" }, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "--timeout must be > 0") {
		t.Fatalf("unexpected stderr: %s", stderr.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv := &http.Server{
		Addr:              "127.0.0.1:0",
		ReadHeaderTimeout: time.Second,
	}
	if err := serveHTTP(ctx, srv, nil); err != nil {
		// nil logger is only hit if ctx is already cancelled before ListenAndServe;
		// verify serveHTTP handles cancellation cleanly when logger is provided.
		t.Fatalf("serveHTTP error = %v", err)
	}
}
