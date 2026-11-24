package toolchain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var reUnsafeDockerTag = regexp.MustCompile(`[^a-z0-9._-]+`)

// DefaultSandboxImage returns the canonical local sandbox image tag for a project.
func DefaultSandboxImage(projectName string) string {
	clean := strings.ToLower(strings.TrimSpace(projectName))
	clean = reUnsafeDockerTag.ReplaceAllString(clean, "-")
	clean = strings.Trim(clean, "-._")
	if clean == "" {
		clean = "project"
	}
	return fmt.Sprintf("factory-%s-sandbox:latest", clean)
}

// GenerateDockerfile produces a clean, human-editable .devcontainer/Dockerfile
// containing all detected runtimes at their detected versions, verify helper tools,
// extra apt packages, a non-root dev user, and zero baked secrets.
func GenerateDockerfile(projectName string, dt *DetectedToolchain) string {
	if dt == nil {
		dt = &DetectedToolchain{}
	}

	toolMap := make(map[string]ToolSpec, len(dt.Tools))
	for _, t := range dt.Tools {
		toolMap[t.Name] = t
	}

	// Pick the best base image so shared-library runtimes (python/ruby/rust) are native,
	// while self-contained runtimes (node, go) can be copied cleanly at exact versions.
	baseTool := ""
	baseImage := "debian:bookworm-slim"
	switch {
	case hasTool(toolMap, "python"):
		baseTool = "python"
		baseImage = fmt.Sprintf("python:%s-slim-bookworm", toolVersion(toolMap["python"], "3.12"))
	case hasTool(toolMap, "ruby"):
		baseTool = "ruby"
		baseImage = fmt.Sprintf("ruby:%s-slim-bookworm", toolVersion(toolMap["ruby"], "3.3"))
	case hasTool(toolMap, "rust"):
		baseTool = "rust"
		baseImage = fmt.Sprintf("rust:%s-slim-bookworm", toolVersion(toolMap["rust"], "1.80"))
	case hasTool(toolMap, "node"):
		baseTool = "node"
		baseImage = fmt.Sprintf("node:%s-bookworm-slim", toolVersion(toolMap["node"], "22"))
	case hasTool(toolMap, "go"):
		baseTool = "go"
		baseImage = fmt.Sprintf("golang:%s-bookworm", toolVersion(toolMap["go"], "1.22"))
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("# Auto-generated devcontainer sandbox for %s\n", strings.TrimSpace(projectName)))
	b.WriteString("# Edit freely and rebuild with: docker build -t <sandbox.image> .devcontainer\n")
	if len(dt.Tools) > 0 {
		parts := make([]string, 0, len(dt.Tools))
		for _, t := range dt.Tools {
			label := t.Name
			if t.Version != "" {
				label += "@" + t.Version
			}
			if t.Source != "" {
				label += " (" + t.Source + ")"
			}
			parts = append(parts, label)
		}
		b.WriteString("# Detected toolchains: " + strings.Join(parts, ", ") + "\n")
	}
	b.WriteString("FROM " + baseImage + "\n\n")
	b.WriteString("ARG DEBIAN_FRONTEND=noninteractive\n\n")

	// Install core utilities + any operator extra_packages.
	aptPkgs := []string{"bash", "ca-certificates", "curl", "git"}
	if hasTool(toolMap, "python") || hasTool(toolMap, "ruby") || hasTool(toolMap, "rust") {
		aptPkgs = append(aptPkgs, "build-essential")
	}
	if hasTool(toolMap, "ruby") && baseTool != "ruby" {
		aptPkgs = append(aptPkgs, "ruby-full")
	}
	for _, pkg := range dt.ExtraPackages {
		if !slices.Contains(aptPkgs, pkg) {
			aptPkgs = append(aptPkgs, pkg)
		}
	}
	b.WriteString("RUN apt-get update && apt-get install -y --no-install-recommends \\\n")
	for _, pkg := range aptPkgs {
		b.WriteString("    " + pkg + " \\\n")
	}
	b.WriteString("  && rm -rf /var/lib/apt/lists/*\n\n")

	// Overlay additional runtimes at their exact detected versions.
	if hasTool(toolMap, "node") && baseTool != "node" {
		nodeVer := toolVersion(toolMap["node"], "22")
		nodeImg := fmt.Sprintf("node:%s-bookworm-slim", nodeVer)
		b.WriteString(fmt.Sprintf("# Node.js %s (from %s)\n", nodeVer, toolMap["node"].Source))
		b.WriteString(fmt.Sprintf("COPY --from=%s /usr/local/bin/node /usr/local/bin/node\n", nodeImg))
		b.WriteString(fmt.Sprintf("COPY --from=%s /usr/local/lib/node_modules /usr/local/lib/node_modules\n", nodeImg))
		b.WriteString("RUN ln -sf /usr/local/lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \\\n")
		b.WriteString("  && ln -sf /usr/local/lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx\n\n")
	}

	if hasTool(toolMap, "go") && baseTool != "go" {
		goVer := toolVersion(toolMap["go"], "1.22")
		goImg := fmt.Sprintf("golang:%s-bookworm", goVer)
		b.WriteString(fmt.Sprintf("# Go %s (from %s)\n", goVer, toolMap["go"].Source))
		b.WriteString(fmt.Sprintf("COPY --from=%s /usr/local/go /usr/local/go\n", goImg))
		b.WriteString("ENV PATH=\"/usr/local/go/bin:${PATH}\"\n\n")
	}

	if hasTool(toolMap, "rust") && baseTool != "rust" {
		rustVer := toolVersion(toolMap["rust"], "1.80")
		rustImg := fmt.Sprintf("rust:%s-slim-bookworm", rustVer)
		b.WriteString(fmt.Sprintf("# Rust %s (from %s)\n", rustVer, toolMap["rust"].Source))
		b.WriteString(fmt.Sprintf("COPY --from=%s /usr/local/cargo /usr/local/cargo\n", rustImg))
		b.WriteString(fmt.Sprintf("COPY --from=%s /usr/local/rustup /usr/local/rustup\n", rustImg))
		b.WriteString("ENV CARGO_HOME=/usr/local/cargo RUSTUP_HOME=/usr/local/rustup PATH=\"/usr/local/cargo/bin:${PATH}\"\n\n")
	}

	// Install Python CLI verify tools (pytest, ruff, mypy, flake8, black, poetry, uv) if referenced.
	if hasTool(toolMap, "python") {
		var pipTools []string
		for _, bin := range dt.VerifyBinaries {
			switch bin {
			case "pytest", "ruff", "mypy", "flake8", "black", "poetry", "uv":
				if !slices.Contains(pipTools, bin) {
					pipTools = append(pipTools, bin)
				}
			}
		}
		if len(pipTools) > 0 {
			b.WriteString("RUN pip install --no-cache-dir " + strings.Join(pipTools, " ") + "\n\n")
		}
	}

	// Non-root dev user with uid/gid 1000.
	b.WriteString("RUN deluser --remove-home node >/dev/null 2>&1 || true \\\n")
	b.WriteString("  && groupadd --gid 1000 dev \\\n")
	b.WriteString("  && useradd --uid 1000 --gid 1000 -m -s /bin/bash dev \\\n")
	b.WriteString("  && mkdir -p /workspace \\\n")
	if hasTool(toolMap, "rust") {
		b.WriteString("  && chown -R dev:dev /usr/local/cargo /usr/local/rustup \\\n")
	}
	b.WriteString("  && chown -R dev:dev /workspace\n\n")
	b.WriteString("USER dev\n")
	b.WriteString("WORKDIR /workspace\n")

	return b.String()
}

// GenerateDevcontainerJSON produces a clean, human-editable .devcontainer/devcontainer.json
// pointing to the built sandbox image and Dockerfile.
func GenerateDevcontainerJSON(projectName, imageName string) string {
	type buildSpec struct {
		Dockerfile string `json:"dockerfile"`
		Context    string `json:"context"`
	}
	doc := struct {
		Name            string    `json:"name"`
		Image           string    `json:"image"`
		Build           buildSpec `json:"build"`
		WorkspaceFolder string    `json:"workspaceFolder"`
		RemoteUser      string    `json:"remoteUser"`
	}{
		Name:  strings.TrimSpace(projectName) + " sandbox",
		Image: strings.TrimSpace(imageName),
		Build: buildSpec{
			Dockerfile: "Dockerfile",
			Context:    ".",
		},
		WorkspaceFolder: "/workspace",
		RemoteUser:      "dev",
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "{}\n"
	}
	return string(raw) + "\n"
}

func hasTool(m map[string]ToolSpec, name string) bool {
	_, ok := m[name]
	return ok
}

func toolVersion(spec ToolSpec, fallback string) string {
	if v := strings.TrimSpace(spec.Version); v != "" {
		return v
	}
	return fallback
}
