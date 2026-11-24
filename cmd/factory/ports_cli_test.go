package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/ports"
	"github.com/docker/docker/api/types/container"
)

type stubDockerLister struct {
	containers []container.Summary
	err        error
}

func (s *stubDockerLister) ContainerList(_ context.Context, _ container.ListOptions) ([]container.Summary, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.containers, nil
}

func TestStamp_AutoAssignsPortsAndWritesDotEnv(t *testing.T) {
	origProber := stampPortProber
	t.Cleanup(func() { stampPortProber = origProber })

	// 1. Single-factory host: 8080/8081 are free -> keeps defaults untouched.
	busy := map[int]bool{}
	stampPortProber = func() *ports.Prober {
		return &ports.Prober{
			ListenCheck: func(_ string, port int) error {
				if busy[port] {
					return errors.New("address already in use")
				}
				return nil
			},
			Docker: &stubDockerLister{},
		}
	}

	dir1 := filepath.Join(t.TempDir(), "factory-one")
	var out1, err1 bytes.Buffer
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "alpha", "--repo", "acme/alpha", "--out", dir1,
	}, &out1, &err1); code != 0 {
		t.Fatalf("first stamp failed (%d): %s", code, err1.String())
	}

	env1, err := ports.ParseDotEnv(filepath.Join(dir1, ".env"))
	if err != nil {
		t.Fatalf("read first .env: %v", err)
	}
	if env1["FACTORY_BIND_ADDR"] != "127.0.0.1:8080" || env1["FACTORY_CORE_PORT"] != "8080" || env1["FACTORY_DASHBOARD_PORT"] != "8081" {
		t.Fatalf("expected default 8080/8081 in first .env, got %+v", env1)
	}
	if !strings.Contains(out1.String(), "127.0.0.1:8080") || !strings.Contains(out1.String(), "8081") {
		t.Fatalf("expected stdout to print chosen ports 8080/8081, got:\n%s", out1.String())
	}

	// 2. Back-to-back second factory while 8080/8081 are bound -> automatically picks 8082/8083.
	busy[8080] = true
	busy[8081] = true

	dir2 := filepath.Join(t.TempDir(), "factory-two")
	var out2, err2 bytes.Buffer
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "beta", "--repo", "acme/beta", "--out", dir2,
	}, &out2, &err2); code != 0 {
		t.Fatalf("second stamp failed (%d): %s", code, err2.String())
	}

	env2, err := ports.ParseDotEnv(filepath.Join(dir2, ".env"))
	if err != nil {
		t.Fatalf("read second .env: %v", err)
	}
	if env2["FACTORY_BIND_ADDR"] != "127.0.0.1:8082" || env2["FACTORY_CORE_PORT"] != "8082" || env2["FACTORY_DASHBOARD_PORT"] != "8083" {
		t.Fatalf("expected auto-assigned 8082/8083 in second .env, got %+v", env2)
	}
	if !strings.Contains(out2.String(), "127.0.0.1:8082") || !strings.Contains(out2.String(), "8083") {
		t.Fatalf("expected stdout to print chosen ports 8082/8083, got:\n%s", out2.String())
	}
}

func TestStamp_BackToBackOfflineStampingReservesSiblingPorts(t *testing.T) {
	origProber := stampPortProber
	t.Cleanup(func() { stampPortProber = origProber })

	// No listeners running at all — every live port probe succeeds.
	stampPortProber = func() *ports.Prober {
		return &ports.Prober{
			ListenCheck: func(_ string, _ int) error { return nil },
			Docker:      &stubDockerLister{},
		}
	}

	parent := t.TempDir()
	dirA := filepath.Join(parent, "a")
	dirB := filepath.Join(parent, "b")

	var outA, errA bytes.Buffer
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "factory-a", "--repo", "acme/a", "--out", dirA,
	}, &outA, &errA); code != 0 {
		t.Fatalf("stamp a failed (%d): %s", code, errA.String())
	}

	var outB, errB bytes.Buffer
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "factory-b", "--repo", "acme/b", "--out", dirB,
	}, &outB, &errB); code != 0 {
		t.Fatalf("stamp b failed (%d): %s", code, errB.String())
	}

	envA, err := ports.ParseDotEnv(filepath.Join(dirA, ".env"))
	if err != nil {
		t.Fatalf("read a/.env: %v", err)
	}
	envB, err := ports.ParseDotEnv(filepath.Join(dirB, ".env"))
	if err != nil {
		t.Fatalf("read b/.env: %v", err)
	}

	if envA["FACTORY_BIND_ADDR"] != "127.0.0.1:8080" || envA["FACTORY_CORE_PORT"] != "8080" || envA["FACTORY_DASHBOARD_PORT"] != "8081" {
		t.Fatalf("expected factory a to get 8080/8081, got %+v", envA)
	}
	if envB["FACTORY_BIND_ADDR"] != "127.0.0.1:8082" || envB["FACTORY_CORE_PORT"] != "8082" || envB["FACTORY_DASHBOARD_PORT"] != "8083" {
		t.Fatalf("expected factory b to get 8082/8083 without starting a, got %+v", envB)
	}

	// Re-stamping factory a with --force ignores a's own .env and keeps 8080/81 (skipping b's 8082/8083).
	outA.Reset()
	errA.Reset()
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "factory-a", "--repo", "acme/a", "--out", dirA, "--force",
	}, &outA, &errA); code != 0 {
		t.Fatalf("re-stamp a --force failed (%d): %s", code, errA.String())
	}
	envAForce, err := ports.ParseDotEnv(filepath.Join(dirA, ".env"))
	if err != nil {
		t.Fatalf("read a/.env after --force: %v", err)
	}
	if envAForce["FACTORY_CORE_PORT"] != "8080" || envAForce["FACTORY_DASHBOARD_PORT"] != "8081" {
		t.Fatalf("expected re-stamp a --force to keep 8080/8081, got %+v", envAForce)
	}
}

func TestStamp_ExplicitPortOverridesAndValidation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "factory-custom")
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "gamma", "--repo", "acme/gamma", "--out", dir,
		"--bind-host", "10.0.0.5", "--api-port", "9080", "--dashboard-port", "9081",
	}, &stdout, &stderr); code != 0 {
		t.Fatalf("custom port stamp failed (%d): %s", code, stderr.String())
	}

	envVals, err := ports.ParseDotEnv(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatalf("read .env: %v", err)
	}
	if envVals["FACTORY_BIND_ADDR"] != "10.0.0.5:9080" ||
		envVals["FACTORY_CORE_PORT"] != "9080" ||
		envVals["FACTORY_VPN_BIND_ADDR"] != "10.0.0.5" ||
		envVals["FACTORY_DASHBOARD_PORT"] != "9081" {
		t.Fatalf("unexpected custom .env values: %+v", envVals)
	}

	parent := t.TempDir()
	first := filepath.Join(parent, "one")
	second := filepath.Join(parent, "two")
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "one", "--repo", "acme/one", "--out", first,
		"--api-port", "18080", "--dashboard-port", "18081",
	}, &stdout, &stderr); code != 0 {
		t.Fatalf("first explicit stamp failed (%d): %s", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "two", "--repo", "acme/two", "--out", second,
		"--api-port", "18080", "--dashboard-port", "18081",
	}, &stdout, &stderr); code == 0 {
		t.Fatal("expected a second stamp with the same explicit ports to fail")
	}
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "two", "--repo", "acme/two", "--out", second,
		"--api-port", "18080", "--dashboard-port", "18081", "--allow-port-conflict",
	}, &stdout, &stderr); code != 0 {
		t.Fatalf("expected --allow-port-conflict to permit the collision (%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "sibling .env scan only sees directories next to") {
		t.Fatalf("stamp output should describe the sibling .env limit, got %s", stdout.String())
	}

	// Reject colliding explicit ports.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{
		"stamp", "--template", "web", "--project", "dup", "--repo", "acme/dup", "--out", filepath.Join(t.TempDir(), "dup"),
		"--api-port", "9090", "--dashboard-port", "9090",
	}, &stdout, &stderr); code == 0 {
		t.Fatalf("expected identical --api-port and --dashboard-port to fail")
	}
}

func TestDoctorCLI_PortPreflightChecks(t *testing.T) {
	origProber := doctorPortProber
	t.Cleanup(func() { doctorPortProber = origProber })

	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte(
		"FACTORY_PROJECT=alpha\nFACTORY_BIND_ADDR=127.0.0.1:8080\nFACTORY_DASHBOARD_PORT=8081\n",
	), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	t.Run("passes_when_ports_free", func(t *testing.T) {
		doctorPortProber = func() *ports.Prober {
			return &ports.Prober{
				ListenCheck: func(_ string, _ int) error { return nil },
				Docker:      &stubDockerLister{},
			}
		}
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"doctor", "--ports-only", "--env-file", envPath}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected doctor --ports-only to pass, got %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "host_port_core") || !strings.Contains(stdout.String(), "host_port_dashboard") {
			t.Fatalf("expected both port checks in output:\n%s", stdout.String())
		}
	})

	t.Run("passes_when_owned_by_same_factory", func(t *testing.T) {
		doctorPortProber = func() *ports.Prober {
			return &ports.Prober{
				ListenCheck: func(_ string, _ int) error { return errors.New("address already in use") },
				Docker: &stubDockerLister{
					containers: []container.Summary{
						{
							ID:     "c1",
							Names:  []string{"/factory-alpha-core"},
							Labels: map[string]string{"factory.project": "alpha", "factory.role": "core"},
							Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
						},
						{
							ID:     "c2",
							Names:  []string{"/factory-alpha-dashboard"},
							Labels: map[string]string{"factory.project": "alpha", "factory.role": "dashboard"},
							Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8081, PrivatePort: 80, Type: "tcp"}},
						},
					},
				},
			}
		}
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"doctor", "--ports-only", "--env-file", envPath}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected doctor to pass for own containers, got %d; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
	})

	t.Run("fails_naming_conflicting_factory_and_container", func(t *testing.T) {
		doctorPortProber = func() *ports.Prober {
			return &ports.Prober{
				ListenCheck: func(_ string, _ int) error { return errors.New("address already in use") },
				Docker: &stubDockerLister{
					containers: []container.Summary{
						{
							ID:     "c-other",
							Names:  []string{"/factory-beta-core"},
							Labels: map[string]string{"factory.project": "beta", "factory.role": "core"},
							Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
						},
					},
				},
			}
		}
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{"doctor", "--ports-only", "--env-file", envPath}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected doctor to fail when factory beta holds port 8080, stdout=%s", stdout.String())
		}
		out := stdout.String()
		for _, want := range []string{"8080", "beta", "factory-beta-core"} {
			if !strings.Contains(out, want) {
				t.Fatalf("expected doctor output to contain %q, got:\n%s", want, out)
			}
		}
	})
}

func TestPreflightServePort(t *testing.T) {
	t.Run("fails_fast_when_another_factory_holds_port", func(t *testing.T) {
		prober := &ports.Prober{
			ListenCheck: func(_ string, _ int) error { return errors.New("bind: address already in use") },
			Docker: &stubDockerLister{
				containers: []container.Summary{
					{
						ID:     "c-beta",
						Names:  []string{"/factory-beta-core"},
						Labels: map[string]string{"factory.project": "beta", "factory.role": "core"},
						Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
					},
				},
			},
		}
		err := preflightServePort(context.Background(), prober, "127.0.0.1:8080", "", "alpha")
		if err == nil || !errors.Is(err, ports.ErrPortConflict) {
			t.Fatalf("expected ErrPortConflict, got %v", err)
		}
		for _, want := range []string{"8080", "beta", "factory-beta-core"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("expected error %q to contain %q", err.Error(), want)
			}
		}
	})

	t.Run("fails_fast_when_non_docker_listener_holds_port", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()
		busyPort := ln.Addr().(*net.TCPAddr).Port

		prober := ports.NewProber(&stubDockerLister{})
		err = preflightServePort(context.Background(), prober, "127.0.0.1:"+strconv.Itoa(busyPort), "", "alpha")
		if err == nil || !errors.Is(err, ports.ErrPortConflict) {
			t.Fatalf("expected ErrPortConflict for busy host listener, got %v", err)
		}
		if !strings.Contains(err.Error(), strconv.Itoa(busyPort)) {
			t.Fatalf("expected error %q to name busy port %d", err.Error(), busyPort)
		}
	})

	t.Run("inside_container_with_host_bind_addr_avoids_false_positive_on_container_8080", func(t *testing.T) {
		// Factory beta holds host port 8080; factory alpha holds host port 8082 and binds :8080 inside its container.
		prober := &ports.Prober{
			ListenCheck: func(_ string, _ int) error { return nil },
			Docker: &stubDockerLister{
				containers: []container.Summary{
					{
						ID:     "c-beta",
						Names:  []string{"/factory-beta-core"},
						Labels: map[string]string{"factory.project": "beta", "factory.role": "core"},
						Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
					},
					{
						ID:     "c-alpha",
						Names:  []string{"/factory-alpha-core"},
						Labels: map[string]string{"factory.project": "alpha", "factory.role": "core"},
						Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8082, PrivatePort: 8080, Type: "tcp"}},
					},
				},
			},
		}
		if err := preflightServePort(context.Background(), prober, ":8080", "127.0.0.1:8082", "alpha"); err != nil {
			t.Fatalf("expected no false positive inside container when host port 8082 is owned by alpha, got: %v", err)
		}
	})

	t.Run("inside_container_fails_closed_when_docker_inspection_fails", func(t *testing.T) {
		listenCalled := false
		prober := &ports.Prober{
			ListenCheck: func(host string, _ int) error {
				listenCalled = true
				if host == "10.10.0.5" {
					return errors.New("bind: cannot assign requested address")
				}
				return nil
			},
			Docker: &stubDockerLister{err: errors.New("docker daemon unavailable")},
		}
		err := preflightServePort(context.Background(), prober, ":8080", "10.10.0.5:8082", "alpha")
		if err == nil || !errors.Is(err, ports.ErrPortConflict) {
			t.Fatalf("expected fail-closed port conflict when Docker cannot be listed, got %v", err)
		}
		if !strings.Contains(err.Error(), "docker daemon unavailable") {
			t.Fatalf("expected docker inspection failure, got %v", err)
		}
		if listenCalled {
			t.Fatalf("docker failure must not fall back to a listen probe")
		}
	})
}
