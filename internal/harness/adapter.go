package harness

import (
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Invocation describes a single agent harness CLI execution request.
type Invocation struct {
	PromptFile    string
	Model         string
	WorkDir       string
	MCPConfigPath string
	MaxTurns      int
	ExtraEnv      []string
	BaseURL       string
}

// Result contains the normalized output text and token/cost telemetry from a harness run.
type Result struct {
	Output    string
	TokensIn  int
	TokensOut int
	CostUSD   float64
}

// Adapter translates an Invocation into a harness-specific CLI command and
// parses stdout/stderr into a normalized Result.
type Adapter interface {
	Name() string
	BuildCommand(inv Invocation) ([]string, error)
	ParseOutput(stdout, stderr []byte) (Result, error)
}

// Registry maps harness names (such as "claude-code" and "codex") to Adapter implementations.
type Registry struct {
	mu       sync.RWMutex
	adapters map[string]Adapter
}

// NewRegistry returns an empty harness Adapter registry.
func NewRegistry() *Registry {
	return &Registry{
		adapters: make(map[string]Adapter),
	}
}

// NewDefaultRegistry returns a Registry pre-populated with built-in Phase 0 adapters.
func NewDefaultRegistry() *Registry {
	r := NewRegistry()
	_ = r.Register(NewClaudeCodeAdapter())
	_ = r.Register(NewCodexAdapter())
	return r
}

// Register adds or replaces an Adapter keyed by adapter.Name().
func (r *Registry) Register(adapter Adapter) error {
	if r == nil {
		return errors.New("harness registry is nil")
	}
	if adapter == nil {
		return errors.New("harness adapter is nil")
	}
	name := strings.TrimSpace(adapter.Name())
	if name == "" {
		return errors.New("harness adapter name is empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.adapters == nil {
		r.adapters = make(map[string]Adapter)
	}
	r.adapters[name] = adapter
	return nil
}

// Get returns the Adapter registered for name or an error if unknown.
func (r *Registry) Get(name string) (Adapter, error) {
	if r == nil {
		return nil, errors.New("harness registry is nil")
	}
	key := strings.TrimSpace(name)
	if key == "" {
		return nil, errors.New("harness name is required")
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	adapter, ok := r.adapters[key]
	if !ok {
		return nil, fmt.Errorf("unknown harness %q", key)
	}
	return adapter, nil
}

// wrapCommandWithPromptStdin redirects promptFile into stdin via positional sh args
// so arbitrary file paths are passed safely without shell interpolation or host I/O.
func wrapCommandWithPromptStdin(promptFile string, cmd []string) []string {
	wrapped := make([]string, 0, 5+len(cmd))
	wrapped = append(wrapped,
		"sh", "-c",
		`prompt_file="$1"; shift; exec "$@" < "$prompt_file"`,
		"_",
		promptFile,
	)
	wrapped = append(wrapped, cmd...)
	return wrapped
}

func fallbackRawOutput(stdout, stderr []byte) Result {
	if out := strings.TrimSpace(string(stdout)); out != "" {
		return Result{Output: out}
	}
	if errOut := strings.TrimSpace(string(stderr)); errOut != "" {
		return Result{Output: errOut}
	}
	return Result{}
}
