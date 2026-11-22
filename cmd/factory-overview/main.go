package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Ali4mini/software-factory/internal/overview"
)

const (
	defaultListenAddr     = "127.0.0.1:8090"
	defaultTimeout        = 3 * time.Second
	defaultReadHeaderWait = 10 * time.Second
	defaultWriteTimeout   = 30 * time.Second
	defaultIdleTimeout    = 60 * time.Second
	shutdownGracePeriod   = 10 * time.Second
)

// Version is overridden at build time via -ldflags "-X main.Version=<version>".
var Version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stderr))
}

func run(args []string, getenv func(string) string, stderr io.Writer) int {
	if err := runErr(args, getenv, stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func runErr(args []string, getenv func(string) string, stderr io.Writer) error {
	fs := flag.NewFlagSet("factory-overview", flag.ContinueOnError)
	fs.SetOutput(stderr)

	configPath := fs.String("config", strings.TrimSpace(getenv("FACTORY_OVERVIEW_CONFIG")), "path to YAML or JSON targets config")
	listenAddr := fs.String("listen", envOrDefault(getenv, "FACTORY_OVERVIEW_LISTEN", defaultListenAddr), "listen address (bind strictly to localhost or private VPN IP)")
	timeout := fs.Duration("timeout", defaultTimeout, "per-factory poll timeout")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if strings.TrimSpace(*listenAddr) == "" {
		return errors.New("--listen must not be empty")
	}
	if *timeout <= 0 {
		return fmt.Errorf("--timeout must be > 0, got %s", *timeout)
	}

	logger := slog.New(slog.NewTextHandler(stderr, nil))

	targets, err := loadTargets(*configPath, getenv("FACTORY_OVERVIEW_TARGETS_JSON"))
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		logger.Warn("no factory targets configured; overview will report 0 factories")
	} else {
		logger.Info("loaded factory overview targets", "count", len(targets), "targets", targets)
	}

	agg := overview.NewAggregator(targets, *timeout)

	httpSrv := &http.Server{
		Addr:              strings.TrimSpace(*listenAddr),
		Handler:           agg.Handler(),
		ReadHeaderTimeout: defaultReadHeaderWait,
		WriteTimeout:      defaultWriteTimeout,
		IdleTimeout:       defaultIdleTimeout,
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	logger.Info("factory-overview starting read-only server",
		"listen", httpSrv.Addr,
		"timeout", timeout.String(),
		"version", Version,
	)

	return serveHTTP(sigCtx, httpSrv, logger)
}

func loadTargets(configPath string, envTargetsJSON string) ([]overview.FactoryTarget, error) {
	if p := strings.TrimSpace(configPath); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read --config %q: %w", p, err)
		}
		targets, err := overview.ParseTargetsConfig(raw)
		if err != nil {
			return nil, fmt.Errorf("parse --config %q: %w", p, err)
		}
		return targets, nil
	}

	if rawEnv := strings.TrimSpace(envTargetsJSON); rawEnv != "" {
		targets, err := overview.ParseTargetsConfig([]byte(rawEnv))
		if err != nil {
			return nil, fmt.Errorf("parse FACTORY_OVERVIEW_TARGETS_JSON: %w", err)
		}
		return targets, nil
	}

	return nil, nil
}

func serveHTTP(ctx context.Context, srv *http.Server, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	case <-ctx.Done():
		logger.Info("shutting down factory-overview HTTP server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGracePeriod)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown http server: %w", err)
		}
		if err := <-errCh; err != nil {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	}
}

func envOrDefault(getenv func(string) string, key string, fallback string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return fallback
}
