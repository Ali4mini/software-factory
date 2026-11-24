package harness

import (
	"errors"
	"fmt"
	"strings"
)

const openCodeHarnessName = "opencode"

// Compile-time interface checks.
var (
	_ Adapter            = (*OpenCodeAdapter)(nil)
	_ CommandSpecAdapter = (*OpenCodeAdapter)(nil)
)

// OpenCodeAdapter implements Adapter and CommandSpecAdapter for the OpenCode CLI (`opencode run`).
type OpenCodeAdapter struct{}

// NewOpenCodeAdapter returns a new OpenCode harness adapter.
func NewOpenCodeAdapter() *OpenCodeAdapter {
	return &OpenCodeAdapter{}
}

// Name returns the canonical harness identifier ("opencode").
func (a *OpenCodeAdapter) Name() string {
	return openCodeHarnessName
}

// BuildCommand builds the non-interactive `opencode run --model <model> --format json` command slice.
func (a *OpenCodeAdapter) BuildCommand(inv Invocation) ([]string, error) {
	spec, err := a.BuildCommandSpec(inv)
	if err != nil {
		return nil, err
	}
	return spec.Command, nil
}

// BuildCommandSpec builds the non-interactive OpenCode CLI command and proxy base URL environment.
func (a *OpenCodeAdapter) BuildCommandSpec(inv Invocation) (CommandSpec, error) {
	if inv.MaxTurns < 0 {
		return CommandSpec{}, fmt.Errorf("opencode adapter: max_turns must be >= 0, got %d", inv.MaxTurns)
	}
	effort, err := validateReasoningEffort(inv.ReasoningEffort)
	if err != nil {
		return CommandSpec{}, fmt.Errorf("opencode adapter: %w", err)
	}
	if effort != "" {
		return CommandSpec{}, fmt.Errorf("opencode adapter: reasoning_effort %q is not supported", effort)
	}
	model := strings.TrimSpace(inv.Model)
	if model == "" {
		return CommandSpec{}, errors.New("opencode adapter: model is required")
	}
	if strings.HasPrefix(model, "-") {
		return CommandSpec{}, fmt.Errorf("opencode adapter: model must not start with '-': %q", model)
	}
	prompt := strings.TrimSpace(inv.Prompt)
	promptFile := strings.TrimSpace(inv.PromptFile)
	if prompt == "" && promptFile == "" {
		return CommandSpec{}, errors.New("opencode adapter: prompt or prompt_file is required")
	}

	env, err := buildProxyEnvMap(inv, "OPENCODE_API_BASE_URL")
	if err != nil {
		return CommandSpec{}, fmt.Errorf("opencode adapter: %w", err)
	}
	env = withMCPConfigEnv(env, inv)

	args := []string{"opencode", "run", "--model", model, "--format", "json"}
	if extra := CompactArgs(inv.HarnessArgs); len(extra) > 0 {
		args = append(args, extra...)
	}
	args = append(args, "--")
	var cmd []string
	if prompt != "" {
		cmd = append(args, prompt)
	} else {
		cmd = wrapCommandWithPromptFileArg(promptFile, args)
	}

	return CommandSpec{
		Command: cmd,
		Env:     env,
	}, nil
}

// ParseOutput parses OpenCode JSON or NDJSON stream stdout into Result,
// falling back cleanly to raw stdout/stderr text if non-JSON.
func (a *OpenCodeAdapter) ParseOutput(stdout, stderr []byte) (Result, error) {
	return parseFlexibleAgentOutput(stdout, stderr)
}
