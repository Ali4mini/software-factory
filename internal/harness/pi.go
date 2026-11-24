package harness

import (
	"errors"
	"fmt"
	"strings"
)

const piHarnessName = "pi"

// Compile-time interface checks.
var (
	_ Adapter            = (*PiAdapter)(nil)
	_ CommandSpecAdapter = (*PiAdapter)(nil)
)

// PiAdapter implements Adapter and CommandSpecAdapter for the Pi coding agent CLI (`pi --print`).
type PiAdapter struct{}

// NewPiAdapter returns a new Pi coding agent harness adapter.
func NewPiAdapter() *PiAdapter {
	return &PiAdapter{}
}

// Name returns the canonical harness identifier ("pi").
func (a *PiAdapter) Name() string {
	return piHarnessName
}

// BuildCommand builds the non-interactive `pi --print --model <model> --output-format json` command slice.
func (a *PiAdapter) BuildCommand(inv Invocation) ([]string, error) {
	spec, err := a.BuildCommandSpec(inv)
	if err != nil {
		return nil, err
	}
	return spec.Command, nil
}

// BuildCommandSpec builds the non-interactive Pi CLI command and proxy base URL environment.
func (a *PiAdapter) BuildCommandSpec(inv Invocation) (CommandSpec, error) {
	if inv.MaxTurns < 0 {
		return CommandSpec{}, fmt.Errorf("pi adapter: max_turns must be >= 0, got %d", inv.MaxTurns)
	}
	effort, err := validateReasoningEffort(inv.ReasoningEffort)
	if err != nil {
		return CommandSpec{}, fmt.Errorf("pi adapter: %w", err)
	}
	if effort != "" {
		return CommandSpec{}, fmt.Errorf("pi adapter: reasoning_effort %q is not supported", effort)
	}
	model := strings.TrimSpace(inv.Model)
	if model == "" {
		return CommandSpec{}, errors.New("pi adapter: model is required")
	}
	if strings.HasPrefix(model, "-") {
		return CommandSpec{}, fmt.Errorf("pi adapter: model must not start with '-': %q", model)
	}
	prompt := strings.TrimSpace(inv.Prompt)
	promptFile := strings.TrimSpace(inv.PromptFile)
	if prompt == "" && promptFile == "" {
		return CommandSpec{}, errors.New("pi adapter: prompt or prompt_file is required")
	}

	env, err := buildProxyEnvMap(inv, "PI_API_BASE_URL")
	if err != nil {
		return CommandSpec{}, fmt.Errorf("pi adapter: %w", err)
	}
	env = withMCPConfigEnv(env, inv)

	args := []string{"pi", "--print", "--model", model, "--output-format", "json"}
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

// ParseOutput parses Pi JSON or JSONL stream stdout into Result,
// falling back cleanly to raw stdout/stderr text if non-JSON.
func (a *PiAdapter) ParseOutput(stdout, stderr []byte) (Result, error) {
	return parseFlexibleAgentOutput(stdout, stderr)
}
