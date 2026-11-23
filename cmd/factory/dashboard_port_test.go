package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDashboardNginxTemplate_RendersCorePortWithoutClobberingNginxVars(t *testing.T) {
	dockerfilePath := filepath.Join("..", "..", "web", "Dockerfile")
	dfBytes, err := os.ReadFile(dockerfilePath)
	if err != nil {
		t.Fatalf("read web/Dockerfile: %v", err)
	}
	dfText := string(dfBytes)
	for _, want := range []string{
		"FACTORY_CORE_PORT=8080",
		"NGINX_ENVSUBST_FILTER=^FACTORY_CORE_PORT$",
		"COPY nginx.conf.template /etc/nginx/templates/default.conf.template",
	} {
		if !strings.Contains(dfText, want) {
			t.Fatalf("web/Dockerfile missing %q:\n%s", want, dfText)
		}
	}

	tmplPath := filepath.Join("..", "..", "web", "nginx.conf.template")
	tmplBytes, err := os.ReadFile(tmplPath)
	if err != nil {
		t.Fatalf("read web/nginx.conf.template: %v", err)
	}
	tmplText := string(tmplBytes)
	if strings.Contains(tmplText, "core:8080") {
		t.Fatalf("web/nginx.conf.template must not hardcode core:8080:\n%s", tmplText)
	}
	if count := strings.Count(tmplText, "proxy_pass http://core:${FACTORY_CORE_PORT};"); count != 2 {
		t.Fatalf("expected 2 templated proxy_pass directives, got %d:\n%s", count, tmplText)
	}

	envsubstBin, err := exec.LookPath("envsubst")
	if err != nil {
		t.Skipf("envsubst binary not found in PATH: %v", err)
	}

	for _, tc := range []struct {
		name string
		port string
	}{
		{name: "default_8080", port: "8080"},
		{name: "custom_8888", port: "8888"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Mirror official nginx:1.27-alpine 20-envsubst-on-templates.sh with
			// NGINX_ENVSUBST_FILTER=^FACTORY_CORE_PORT$, which passes '${FACTORY_CORE_PORT}'
			// as the substitution list to envsubst.
			cmd := exec.Command(envsubstBin, "${FACTORY_CORE_PORT}")
			cmd.Stdin = bytes.NewReader(tmplBytes)
			cmd.Env = append(os.Environ(),
				"FACTORY_CORE_PORT="+tc.port,
				// Inject env vars matching nginx variables to prove envsubst does not clobber them.
				"host=CLOBBERED",
				"remote_addr=CLOBBERED",
				"proxy_add_x_forwarded_for=CLOBBERED",
				"scheme=CLOBBERED",
				"uri=CLOBBERED",
			)
			outBytes, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("envsubst failed: %v\noutput:\n%s", err, string(outBytes))
			}
			rendered := string(outBytes)

			wantProxy := fmt.Sprintf("proxy_pass http://core:%s;", tc.port)
			if count := strings.Count(rendered, wantProxy); count != 2 {
				t.Fatalf("expected 2 occurrences of %q, got %d:\n%s", wantProxy, count, rendered)
			}
			if tc.port != "8080" && strings.Contains(rendered, "8080") {
				t.Fatalf("rendered nginx config for port %s must not contain hardcoded 8080:\n%s", tc.port, rendered)
			}
			if strings.Contains(rendered, "${FACTORY_CORE_PORT}") {
				t.Fatalf("unsubstituted ${FACTORY_CORE_PORT} remained in rendered config:\n%s", rendered)
			}
			if strings.Contains(rendered, "CLOBBERED") {
				t.Fatalf("nginx variables were clobbered by envsubst:\n%s", rendered)
			}
			for _, nginxVar := range []string{
				"$host",
				"$remote_addr",
				"$proxy_add_x_forwarded_for",
				"$scheme",
				"$uri",
			} {
				if !strings.Contains(rendered, nginxVar) {
					t.Fatalf("rendered nginx config missing preserved variable %q:\n%s", nginxVar, rendered)
				}
			}
			if strings.Count(rendered, "{") != strings.Count(rendered, "}") {
				t.Fatalf("unbalanced braces in rendered nginx config:\n%s", rendered)
			}
		})
	}
}

func TestStamp_WiresCorePortConsistentlyBetweenCoreAndDashboard(t *testing.T) {
	for _, tmpl := range []string{"web", "android", "cpp"} {
		for _, tc := range []struct {
			name     string
			extraArg []string
			wantPort string
		}{
			{name: "default_port", extraArg: nil, wantPort: "8080"},
			{name: "custom_port_8888", extraArg: []string{"--core-port", "8888"}, wantPort: "8888"},
		} {
			t.Run(tmpl+"/"+tc.name, func(t *testing.T) {
				outDir := filepath.Join(t.TempDir(), "stamped-"+tmpl)
				args := []string{
					"stamp",
					"--template", tmpl,
					"--project", "pilot-" + tmpl,
					"--repo", "acme/pilot-" + tmpl,
					"--out", outDir,
				}
				args = append(args, tc.extraArg...)

				var stdout, stderr bytes.Buffer
				if code := runCLI(args, &stdout, &stderr); code != 0 {
					t.Fatalf("stamp %s exited %d, stderr=%s", tmpl, code, stderr.String())
				}

				composePath := filepath.Join(outDir, "docker-compose.yml")
				raw, err := os.ReadFile(composePath)
				if err != nil {
					t.Fatalf("read %s: %v", composePath, err)
				}
				assertComposeCorePortWiring(t, composePath, raw, tc.wantPort)

				readmePath := filepath.Join(outDir, "README.md")
				readmeBytes, err := os.ReadFile(readmePath)
				if err != nil {
					t.Fatalf("read %s: %v", readmePath, err)
				}
				wantEnvLine := "FACTORY_CORE_PORT=" + tc.wantPort
				if !strings.Contains(string(readmeBytes), wantEnvLine) {
					t.Fatalf("%s missing %q:\n%s", readmePath, wantEnvLine, string(readmeBytes))
				}
			})
		}
	}

	for _, badPort := range []string{"0", "-1", "65536"} {
		t.Run("invalid_core_port_"+badPort, func(t *testing.T) {
			outDir := filepath.Join(t.TempDir(), "stamped-bad")
			var stdout, stderr bytes.Buffer
			code := runCLI([]string{
				"stamp",
				"--template", "web",
				"--project", "pilot-bad",
				"--repo", "acme/pilot-bad",
				"--core-port", badPort,
				"--out", outDir,
			}, &stdout, &stderr)
			if code == 0 {
				t.Fatalf("expected stamp to reject --core-port=%s, stdout=%s", badPort, stdout.String())
			}
			if !strings.Contains(stderr.String(), "--core-port") {
				t.Fatalf("expected error message mentioning --core-port, got: %s", stderr.String())
			}
		})
	}
}

func assertComposeCorePortWiring(t *testing.T, path string, raw []byte, wantDefaultPort string) {
	t.Helper()

	var parsed struct {
		Services map[string]struct {
			Ports       []string          `yaml:"ports"`
			Environment map[string]string `yaml:"environment"`
			Healthcheck struct {
				Test []string `yaml:"test"`
			} `yaml:"healthcheck"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal %s: %v\n---\n%s", path, err, string(raw))
	}

	core, ok := parsed.Services["core"]
	if !ok {
		t.Fatalf("%s missing core service", path)
	}
	dashboard, ok := parsed.Services["dashboard"]
	if !ok {
		t.Fatalf("%s missing dashboard service", path)
	}

	wantPortExpr := fmt.Sprintf("${FACTORY_CORE_PORT:-%s}", wantDefaultPort)
	wantBindAddr := ":" + wantPortExpr
	if got := core.Environment["FACTORY_BIND_ADDR"]; got != wantBindAddr {
		t.Fatalf("%s core.environment.FACTORY_BIND_ADDR = %q, want %q", path, got, wantBindAddr)
	}
	if got := dashboard.Environment["FACTORY_CORE_PORT"]; got != wantPortExpr {
		t.Fatalf("%s dashboard.environment.FACTORY_CORE_PORT = %q, want %q", path, got, wantPortExpr)
	}

	wantPortMapping := fmt.Sprintf("${FACTORY_BIND_ADDR:-127.0.0.1:%s}:%s", wantPortExpr, wantPortExpr)
	if len(core.Ports) == 0 || core.Ports[0] != wantPortMapping {
		t.Fatalf("%s core.ports = %v, want [%q]", path, core.Ports, wantPortMapping)
	}

	hcJoined := strings.Join(core.Healthcheck.Test, " ")
	wantHealthURL := fmt.Sprintf("http://127.0.0.1:%s/api/v1/health", wantPortExpr)
	if !strings.Contains(hcJoined, wantHealthURL) {
		t.Fatalf("%s core.healthcheck.test = %v, want substring %q", path, core.Healthcheck.Test, wantHealthURL)
	}
}
