package toolchain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
)

// ImageInspector abstracts Docker image presence checks and in-container binary probes
// so preflight verification is fully unit-testable without a live Docker daemon.
type ImageInspector interface {
	ImageExists(ctx context.Context, image string) (bool, error)
	ProbeBinary(ctx context.Context, image, binary string) (version string, err error)
}

// DockerCLIInspector implements ImageInspector using the local `docker` CLI.
type DockerCLIInspector struct{}

// ImageExists returns true if image is present in the local Docker image store.
func (DockerCLIInspector) ImageExists(ctx context.Context, image string) (bool, error) {
	cmd := exec.CommandContext(ctx, "docker", "image", "inspect", image)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if isImageNotFoundStderr(stderr.String()) {
			return false, nil
		}
		return false, fmt.Errorf("docker image inspect %s: %w (%s)", image, err, strings.TrimSpace(stderr.String()))
	}
	return true, nil
}

func isImageNotFoundStderr(stderr string) bool {
	msg := strings.ToLower(stderr)
	return strings.Contains(msg, "no such image") ||
		strings.Contains(msg, "no such object") ||
		strings.Contains(msg, "not found")
}

// ProbeBinary checks that binary exists on PATH inside image and succeeds on `--version` or `version`.
func (DockerCLIInspector) ProbeBinary(ctx context.Context, image, binary string) (string, error) {
	script := `if ! command -v "$1" >/dev/null 2>&1; then exit 127; fi; out=$("$1" --version 2>&1) || out=$("$1" version 2>&1) || exit 1; printf '%s\n' "$out" | head -n 1`
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--entrypoint", "sh", image, "-c", script, "_", binary)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("binary %q not available: %v (%s)", binary, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// BuildSandboxImage builds a Docker image tagged imageTag from dockerfileDir/Dockerfile.
func BuildSandboxImage(ctx context.Context, dockerfileDir, imageTag string, stdout, stderr io.Writer) error {
	if strings.TrimSpace(imageTag) == "" {
		return errors.New("sandbox image tag is required")
	}
	dfPath := filepath.Join(dockerfileDir, "Dockerfile")
	cmd := exec.CommandContext(ctx, "docker", "build", "-t", imageTag, "-f", dfPath, dockerfileDir)
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker build -t %s %s: %w", imageTag, dockerfileDir, err)
	}
	return nil
}

// BinaryCheckResult records the preflight probe result for one verify binary.
type BinaryCheckResult struct {
	Binary  string `json:"binary"`
	Found   bool   `json:"found"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

// SandboxPreflightResult captures the outcome of inspecting a sandbox image and its verify tools.
type SandboxPreflightResult struct {
	Configured      bool                `json:"configured"`
	Image           string              `json:"image,omitempty"`
	ImagePresent    bool                `json:"image_present"`
	Ready           bool                `json:"ready"`
	Reason          string              `json:"reason,omitempty"`
	BinaryChecks    []BinaryCheckResult `json:"binary_checks,omitempty"`
	MissingBinaries []string            `json:"missing_binaries,omitempty"`
}

// CheckSandboxImage verifies that image is configured, present locally, and contains
// every required verify binary.
func CheckSandboxImage(ctx context.Context, inspector ImageInspector, image string, requiredBinaries []string) SandboxPreflightResult {
	img := strings.TrimSpace(image)
	if img == "" {
		return SandboxPreflightResult{
			Configured: false,
			Ready:      false,
			Reason:     "no sandbox image configured (set sandbox.image in factory.yaml)",
		}
	}
	if inspector == nil {
		inspector = DockerCLIInspector{}
	}

	exists, err := inspector.ImageExists(ctx, img)
	if err != nil {
		return SandboxPreflightResult{
			Configured:   true,
			Image:        img,
			ImagePresent: false,
			Ready:        false,
			Reason:       fmt.Sprintf("failed to inspect sandbox image %q: %v", img, err),
		}
	}
	if !exists {
		return SandboxPreflightResult{
			Configured:   true,
			Image:        img,
			ImagePresent: false,
			Ready:        false,
			Reason:       fmt.Sprintf("sandbox image %q is not built locally", img),
		}
	}

	res := SandboxPreflightResult{
		Configured:   true,
		Image:        img,
		ImagePresent: true,
		Ready:        true,
	}

	for _, bin := range requiredBinaries {
		ver, probeErr := inspector.ProbeBinary(ctx, img, bin)
		if probeErr != nil {
			res.Ready = false
			res.MissingBinaries = append(res.MissingBinaries, bin)
			res.BinaryChecks = append(res.BinaryChecks, BinaryCheckResult{
				Binary: bin,
				Found:  false,
				Error:  probeErr.Error(),
			})
			continue
		}
		res.BinaryChecks = append(res.BinaryChecks, BinaryCheckResult{
			Binary:  bin,
			Found:   true,
			Version: ver,
		})
	}

	if len(res.MissingBinaries) > 0 {
		quoted := make([]string, len(res.MissingBinaries))
		for i, b := range res.MissingBinaries {
			quoted[i] = fmt.Sprintf("%q", b)
		}
		res.Reason = fmt.Sprintf("missing verify tool %s in sandbox image %q", strings.Join(quoted, ", "), img)
	}

	return res
}
