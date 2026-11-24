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

func TestDashboardNginxStaysOnContainerPort8080(t *testing.T) {
	dockerfilePath := filepath.Join("..", "..", "web", "Dockerfile")
	dfBytes, err := os.ReadFile(dockerfilePath)
	if err != nil {
		t.Fatalf("read web/Dockerfile: %v", err)
	}
	dfText := string(dfBytes)
	if strings.Contains(dfText, "FACTORY_CORE_PORT") || strings.Contains(dfText, "NGINX_ENVSUBST_FILTER") {
		t.Fatalf("dashboard image must not treat FACTORY_CORE_PORT as the nginx upstream:\n%s", dfText)
	}
	if !strings.Contains(dfText, "COPY nginx.conf /etc/nginx/conf.d/default.conf") {
		t.Fatalf("web/Dockerfile missing static nginx.conf copy:\n%s", dfText)
	}

	confPath := filepath.Join("..", "..", "web", "nginx.conf")
	confBytes, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatalf("read web/nginx.conf: %v", err)
	}
	conf := string(confBytes)
	if strings.Contains(conf, "${FACTORY_CORE_PORT}") || strings.Contains(conf, "proxy_pass http://core:$") {
		t.Fatalf("nginx.conf must proxy to core:8080, not FACTORY_CORE_PORT:\n%s", conf)
	}
	if count := strings.Count(conf, "proxy_pass http://core:8080;"); count != 2 {
		t.Fatalf("expected 2 proxy_pass directives to core:8080, got %d:\n%s", count, conf)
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

	if got := core.Environment["FACTORY_BIND_ADDR"]; got != ":8080" {
		t.Fatalf("%s core.environment.FACTORY_BIND_ADDR = %q, want :8080 (container listen port is fixed)", path, got)
	}
	if got := dashboard.Environment["FACTORY_CORE_PORT"]; got != "" {
		t.Fatalf("%s dashboard must not consume FACTORY_CORE_PORT as an upstream port, got %q", path, got)
	}

	wantPortExpr := fmt.Sprintf("${FACTORY_CORE_PORT:-%s}", wantDefaultPort)
	wantPortMapping := fmt.Sprintf("${FACTORY_VPN_BIND_ADDR:-127.0.0.1}:%s:8080", wantPortExpr)
	if len(core.Ports) == 0 || core.Ports[0] != wantPortMapping {
		t.Fatalf("%s core.ports = %v, want [%q]", path, core.Ports, wantPortMapping)
	}

	hcJoined := strings.Join(core.Healthcheck.Test, " ")
	const wantHealthURL = "http://127.0.0.1:8080/api/v1/health"
	if !strings.Contains(hcJoined, wantHealthURL) {
		t.Fatalf("%s core.healthcheck.test = %v, want substring %q", path, core.Healthcheck.Test, wantHealthURL)
	}
	if strings.Contains(hcJoined, "FACTORY_CORE_PORT") {
		t.Fatalf("%s healthcheck follows the host port instead of container 8080: %s", path, hcJoined)
	}
}

func TestComposeConfig_NestedHostPortPublishesOntoContainer8080(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skipf("docker not available: %v", err)
	}

	for _, tc := range []struct {
		name string
		env  string
		want string
	}{
		{
			name: "default nested port",
			env:  "FACTORY_GITHUB_TOKEN=test-token\n",
			want: "127.0.0.1:8080:8080",
		},
		{
			name: "FACTORY_CORE_PORT moves only the host side",
			env:  "FACTORY_GITHUB_TOKEN=test-token\nFACTORY_CORE_PORT=8888\n",
			want: "127.0.0.1:8888:8080",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outDir := filepath.Join(t.TempDir(), "stack")
			var stdout, stderr bytes.Buffer
			if code := runCLI([]string{
				"stamp", "--template", "web", "--project", "port-pilot",
				"--repo", "acme/port-pilot", "--out", outDir,
			}, &stdout, &stderr); code != 0 {
				t.Fatalf("stamp exited %d: %s", code, stderr.String())
			}
			if err := os.WriteFile(filepath.Join(outDir, ".env"), []byte(tc.env), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("docker", "compose", "-f", filepath.Join(outDir, "docker-compose.yml"), "--env-file", filepath.Join(outDir, ".env"), "config")
			cmd.Dir = outDir
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("docker compose config: %v\n%s", err, out)
			}
			rendered := string(out)
			if !strings.Contains(rendered, tc.want) && !composePublishes(rendered, tc.want) {
				t.Fatalf("compose config missing publish %s:\n%s", tc.want, rendered)
			}
			if strings.Contains(rendered, "8888:8888") || strings.Contains(rendered, "published: \"8888\"\n") && strings.Contains(rendered, "target: 8888") {
				t.Fatalf("container port moved with FACTORY_CORE_PORT:\n%s", rendered)
			}
		})
	}
}

// composePublishes reports whether docker compose config's long port form
// matches a short "hostIP:hostPort:containerPort" mapping.
func composePublishes(rendered, short string) bool {
	parts := strings.Split(short, ":")
	if len(parts) != 3 {
		return false
	}
	hostIP, hostPort, containerPort := parts[0], parts[1], parts[2]
	return strings.Contains(rendered, "host_ip: "+hostIP) &&
		(strings.Contains(rendered, "published: \""+hostPort+"\"") || strings.Contains(rendered, "published: "+hostPort)) &&
		(strings.Contains(rendered, "target: "+containerPort) || strings.Contains(rendered, "target: \""+containerPort+"\""))
}
