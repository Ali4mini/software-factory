package ports

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
)

type fakeContainerLister struct {
	containers []container.Summary
	err        error
}

func (f *fakeContainerLister) ContainerList(_ context.Context, _ container.ListOptions) ([]container.Summary, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.containers, nil
}

func TestAllocatePair_DefaultsWhenFree(t *testing.T) {
	p := &Prober{
		ListenCheck: func(_ string, _ int) error { return nil },
	}
	core, dash, err := p.AllocatePair(context.Background(), DefaultHost, DefaultCorePort, DefaultDashboardPort)
	if err != nil {
		t.Fatalf("AllocatePair error: %v", err)
	}
	if core != 8080 || dash != 8081 {
		t.Fatalf("expected 8080/8081 when free, got %d/%d", core, dash)
	}
}

func TestAllocatePair_KeepsPortsOwnedBySameProject(t *testing.T) {
	p := &Prober{
		ListenCheck: func(_ string, _ int) error { return errors.New("address already in use") },
		Docker: &fakeContainerLister{
			containers: []container.Summary{
				{
					ID:     "core",
					Names:  []string{"/factory-alpha-core"},
					Labels: map[string]string{"factory.project": "alpha", "factory.role": "core"},
					Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
				},
				{
					ID:     "dash",
					Names:  []string{"/factory-alpha-dashboard"},
					Labels: map[string]string{"factory.project": "alpha", "factory.role": "dashboard"},
					Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8081, PrivatePort: 80, Type: "tcp"}},
				},
			},
		},
	}
	core, dash, err := p.AllocatePairExcluding(context.Background(), DefaultHost, DefaultCorePort, DefaultDashboardPort, nil, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if core != 8080 || dash != 8081 {
		t.Fatalf("re-stamp moved off the project's own ports: %d/%d", core, dash)
	}
}

func TestAllocatePair_SkipsBusyPortsAndStaysDistinct(t *testing.T) {
	t.Run("both_defaults_busy_picks_8082_8083", func(t *testing.T) {
		busy := map[int]bool{8080: true, 8081: true}
		p := &Prober{
			ListenCheck: func(_ string, port int) error {
				if busy[port] {
					return errors.New("address already in use")
				}
				return nil
			},
		}
		core, dash, err := p.AllocatePair(context.Background(), DefaultHost, DefaultCorePort, DefaultDashboardPort)
		if err != nil {
			t.Fatalf("AllocatePair error: %v", err)
		}
		if core != 8082 || dash != 8083 {
			t.Fatalf("expected 8082/8083 when 8080/8081 are busy, got %d/%d", core, dash)
		}
	})

	t.Run("only_core_default_busy_picks_distinct_8081_8082", func(t *testing.T) {
		busy := map[int]bool{8080: true}
		p := &Prober{
			ListenCheck: func(_ string, port int) error {
				if busy[port] {
					return errors.New("address already in use")
				}
				return nil
			},
		}
		core, dash, err := p.AllocatePair(context.Background(), DefaultHost, DefaultCorePort, DefaultDashboardPort)
		if err != nil {
			t.Fatalf("AllocatePair error: %v", err)
		}
		if core != 8081 || dash != 8082 {
			t.Fatalf("expected distinct 8081/8082 when only 8080 is busy, got %d/%d", core, dash)
		}
	})

	t.Run("skips_docker_published_ports", func(t *testing.T) {
		docker := &fakeContainerLister{
			containers: []container.Summary{
				{
					ID:     "ctr-alpha-core",
					Names:  []string{"/factory-alpha-core"},
					Labels: map[string]string{"factory.project": "alpha", "factory.role": "core"},
					Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
				},
				{
					ID:     "ctr-alpha-dash",
					Names:  []string{"/factory-alpha-dashboard"},
					Labels: map[string]string{"factory.project": "alpha", "factory.role": "dashboard"},
					Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8081, PrivatePort: 80, Type: "tcp"}},
				},
			},
		}
		p := &Prober{
			ListenCheck: func(_ string, _ int) error { return nil },
			Docker:      docker,
		}
		core, dash, err := p.AllocatePair(context.Background(), DefaultHost, DefaultCorePort, DefaultDashboardPort)
		if err != nil {
			t.Fatalf("AllocatePair error: %v", err)
		}
		if core != 8082 || dash != 8083 {
			t.Fatalf("expected 8082/8083 when Docker holds 8080/8081, got %d/%d", core, dash)
		}
	})
}

func TestAllocatePair_RealTCPListener(t *testing.T) {
	// Bind an ephemeral port on 127.0.0.1 to verify real net.Listen probing skips it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral: %v", err)
	}
	defer ln.Close()

	busyPort := ln.Addr().(*net.TCPAddr).Port
	p := NewProber(nil)
	core, dash, err := p.AllocatePair(context.Background(), "127.0.0.1", busyPort, busyPort+1)
	if err != nil {
		t.Fatalf("AllocatePair with real listener: %v", err)
	}
	if core == busyPort {
		t.Fatalf("expected core port to skip busy port %d, got %d", busyPort, core)
	}
	if core == dash {
		t.Fatalf("expected distinct core and dashboard ports, both got %d", core)
	}
}

func TestCheckPortAvailable(t *testing.T) {
	t.Run("free_port_passes", func(t *testing.T) {
		p := &Prober{
			ListenCheck: func(_ string, _ int) error { return nil },
			Docker:      &fakeContainerLister{},
		}
		res := p.CheckPortAvailable(context.Background(), "127.0.0.1", 8080, "alpha")
		if !res.Available || res.OwnedBySelf || res.Conflict != nil {
			t.Fatalf("expected free port to pass, got %+v", res)
		}
	})

	t.Run("owned_by_same_factory_passes", func(t *testing.T) {
		docker := &fakeContainerLister{
			containers: []container.Summary{
				{
					ID:     "ctr-1",
					Names:  []string{"/factory-alpha-core"},
					Labels: map[string]string{"factory.project": "alpha", "factory.role": "core"},
					Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
				},
			},
		}
		p := &Prober{
			ListenCheck: func(_ string, _ int) error { return errors.New("address already in use") },
			Docker:      docker,
		}
		res := p.CheckPortAvailable(context.Background(), "127.0.0.1", 8080, "alpha")
		if !res.Available || !res.OwnedBySelf {
			t.Fatalf("expected same-factory container to pass, got %+v", res)
		}
		if !strings.Contains(res.Detail, "alpha") || !strings.Contains(res.Detail, "factory-alpha-core") {
			t.Fatalf("expected detail to mention own project and container, got %q", res.Detail)
		}
	})

	t.Run("owned_by_another_factory_fails_with_conflict_details", func(t *testing.T) {
		docker := &fakeContainerLister{
			containers: []container.Summary{
				{
					ID:     "ctr-2",
					Names:  []string{"/factory-beta-core"},
					Labels: map[string]string{"factory.project": "beta", "factory.role": "core"},
					Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
				},
			},
		}
		p := &Prober{
			ListenCheck: func(_ string, _ int) error { return errors.New("address already in use") },
			Docker:      docker,
		}
		res := p.CheckPortAvailable(context.Background(), "127.0.0.1", 8080, "alpha")
		if res.Available {
			t.Fatalf("expected conflict with factory beta to fail, got %+v", res)
		}
		if res.Conflict == nil || res.Conflict.Project != "beta" || res.Conflict.ContainerName != "factory-beta-core" {
			t.Fatalf("expected conflict metadata for beta, got %+v", res.Conflict)
		}
		for _, want := range []string{"8080", "beta", "factory-beta-core"} {
			if !strings.Contains(res.Detail, want) {
				t.Fatalf("expected detail %q to contain %q", res.Detail, want)
			}
		}
	})

	t.Run("self_container_matched_by_hostname_when_project_label_missing", func(t *testing.T) {
		docker := &fakeContainerLister{
			containers: []container.Summary{
				{
					ID:     "abcdef1234567890fedcba",
					Names:  []string{"/unlabeled-core"},
					Labels: map[string]string{},
					Ports:  []container.Port{{IP: "10.0.0.5", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
				},
			},
		}
		p := &Prober{
			ListenCheck:  func(_ string, _ int) error { return errors.New("address not available") },
			Docker:       docker,
			SelfHostname: func() (string, error) { return "abcdef123456", nil },
		}
		res := p.CheckDockerPortAvailable(context.Background(), "10.0.0.5", 8080, "alpha")
		if !res.Available || !res.OwnedBySelf {
			t.Fatalf("expected self container matched by hostname prefix to pass, got %+v", res)
		}
	})

	t.Run("docker_only_check_fails_closed_on_docker_error", func(t *testing.T) {
		listenCalled := false
		p := &Prober{
			ListenCheck: func(_ string, _ int) error {
				listenCalled = true
				return errors.New("cannot assign requested address")
			},
			Docker: &fakeContainerLister{err: errors.New("docker socket unreachable")},
		}
		res := p.CheckDockerPortAvailable(context.Background(), "10.99.0.1", 8080, "alpha")
		if res.Available {
			t.Fatalf("expected CheckDockerPortAvailable to fail closed when Docker is unreachable, got %+v", res)
		}
		if listenCalled {
			t.Fatalf("CheckDockerPortAvailable must not fall back to container-namespace net.Listen")
		}
	})

	t.Run("localhost_overlaps_127_0_0_1", func(t *testing.T) {
		docker := &fakeContainerLister{
			containers: []container.Summary{
				{
					ID:     "ctr-beta",
					Names:  []string{"/factory-beta-core"},
					Labels: map[string]string{"factory.project": "beta"},
					Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8080, PrivatePort: 8080, Type: "tcp"}},
				},
			},
		}
		p := &Prober{
			ListenCheck: func(_ string, _ int) error { return nil },
			Docker:      docker,
		}
		res := p.CheckPortAvailable(context.Background(), "localhost", 8080, "alpha")
		if res.Available || res.Conflict == nil || res.Conflict.Project != "beta" {
			t.Fatalf("expected localhost to overlap 127.0.0.1 container binding, got %+v", res)
		}
	})

	t.Run("held_by_non_docker_listener_fails_naming_port", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()
		busyPort := ln.Addr().(*net.TCPAddr).Port

		p := NewProber(&fakeContainerLister{})
		res := p.CheckPortAvailable(context.Background(), "127.0.0.1", busyPort, "alpha")
		if res.Available {
			t.Fatalf("expected busy host listener on %d to fail, got %+v", busyPort, res)
		}
		if !strings.Contains(res.Detail, "127.0.0.1:") {
			t.Fatalf("expected detail to name host:port, got %q", res.Detail)
		}
	})
}

func TestParseHostPort(t *testing.T) {
	tests := []struct {
		raw      string
		defHost  string
		defPort  int
		wantHost string
		wantPort int
		wantErr  bool
	}{
		{"", "127.0.0.1", 8080, "127.0.0.1", 8080, false},
		{"8082", "127.0.0.1", 8080, "127.0.0.1", 8082, false},
		{":8082", "127.0.0.1", 8080, "0.0.0.0", 8082, false},
		{"10.0.0.5:9090", "127.0.0.1", 8080, "10.0.0.5", 9090, false},
		{"[::1]:8085", "127.0.0.1", 8080, "::1", 8085, false},
		{"127.0.0.1:0", "127.0.0.1", 8080, "", 0, true},
		{"127.0.0.1:70000", "127.0.0.1", 8080, "", 0, true},
		{"not-a-port", "127.0.0.1", 8080, "", 0, true},
	}

	for _, tc := range tests {
		h, p, err := ParseHostPort(tc.raw, tc.defHost, tc.defPort)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseHostPort(%q): expected error, got %s:%d", tc.raw, h, p)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseHostPort(%q): unexpected error: %v", tc.raw, err)
			continue
		}
		if h != tc.wantHost || p != tc.wantPort {
			t.Errorf("ParseHostPort(%q) = %s:%d, want %s:%d", tc.raw, h, p, tc.wantHost, tc.wantPort)
		}
	}
}

func TestParseDotEnv(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	content := `
# comment
FACTORY_PROJECT=pilot-web
export FACTORY_BIND_ADDR="127.0.0.1:8082"
FACTORY_DASHBOARD_PORT='8083'
EMPTY=
`
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	got, err := ParseDotEnv(envPath)
	if err != nil {
		t.Fatalf("ParseDotEnv: %v", err)
	}
	if got["FACTORY_PROJECT"] != "pilot-web" ||
		got["FACTORY_BIND_ADDR"] != "127.0.0.1:8082" ||
		got["FACTORY_DASHBOARD_PORT"] != "8083" ||
		got["EMPTY"] != "" {
		t.Fatalf("unexpected parsed .env: %+v", got)
	}
}
