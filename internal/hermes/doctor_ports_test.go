package hermes

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/Ali4mini/software-factory/internal/ports"
	"github.com/docker/docker/api/types/container"
)

type stubPortDocker struct {
	containers []container.Summary
}

func (s *stubPortDocker) ContainerList(_ context.Context, _ container.ListOptions) ([]container.Summary, error) {
	return s.containers, nil
}

func TestDoctor_HostPortChecks(t *testing.T) {
	t.Run("free_ports_pass", func(t *testing.T) {
		prober := &ports.Prober{
			ListenCheck: func(_ string, _ int) error { return nil },
			Docker:      &stubPortDocker{},
		}
		report := RunDoctor(context.Background(), DoctorInput{
			PortsOnly:     true,
			ProjectName:   "alpha",
			CoreBindAddr:  "127.0.0.1:8080",
			DashboardAddr: "127.0.0.1:8081",
			PortProber:    prober,
		})
		if !report.OK {
			t.Fatalf("expected free ports to pass, got %+v", report)
		}
		if len(report.Checks) != 2 {
			t.Fatalf("expected 2 port checks, got %d", len(report.Checks))
		}
	})

	t.Run("owned_by_same_factory_passes", func(t *testing.T) {
		prober := &ports.Prober{
			ListenCheck: func(_ string, _ int) error { return errors.New("address already in use") },
			Docker: &stubPortDocker{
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
		report := RunDoctor(context.Background(), DoctorInput{
			PortsOnly:     true,
			ProjectName:   "alpha",
			CoreBindAddr:  "127.0.0.1:8080",
			DashboardAddr: "127.0.0.1:8081",
			PortProber:    prober,
		})
		if !report.OK {
			t.Fatalf("expected same-factory ports to pass, got %+v", report)
		}
	})

	t.Run("owned_by_another_factory_fails_with_names", func(t *testing.T) {
		prober := &ports.Prober{
			ListenCheck: func(_ string, _ int) error { return errors.New("address already in use") },
			Docker: &stubPortDocker{
				containers: []container.Summary{
					{
						ID:     "c2",
						Names:  []string{"/factory-beta-dashboard"},
						Labels: map[string]string{"factory.project": "beta", "factory.role": "dashboard"},
						Ports:  []container.Port{{IP: "127.0.0.1", PublicPort: 8081, PrivatePort: 80, Type: "tcp"}},
					},
				},
			},
		}
		report := RunDoctor(context.Background(), DoctorInput{
			PortsOnly:     true,
			ProjectName:   "alpha",
			CoreBindAddr:  "127.0.0.1:8080",
			DashboardAddr: "127.0.0.1:8081",
			PortProber:    prober,
		})
		if report.OK {
			t.Fatalf("expected conflict on dashboard port 8081 to fail, got %+v", report)
		}
		var dashCheck *DoctorCheck
		for i := range report.Checks {
			if report.Checks[i].Name == "host_port_dashboard" {
				dashCheck = &report.Checks[i]
			}
		}
		if dashCheck == nil || dashCheck.Passed {
			t.Fatalf("expected host_port_dashboard to fail, got %+v", report.Checks)
		}
		for _, want := range []string{"8081", "beta", "factory-beta-dashboard"} {
			if !strings.Contains(dashCheck.Detail, want) {
				t.Fatalf("expected detail %q to contain %q", dashCheck.Detail, want)
			}
		}
	})

	t.Run("held_by_non_docker_listener_fails_naming_port", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()
		busyPort := ln.Addr().(*net.TCPAddr).Port

		report := RunDoctor(context.Background(), DoctorInput{
			PortsOnly:     true,
			ProjectName:   "alpha",
			CoreBindAddr:  "127.0.0.1:" + strconv.Itoa(busyPort),
			DashboardAddr: "127.0.0.1:" + strconv.Itoa(busyPort+1),
			PortProber:    ports.NewProber(&stubPortDocker{}),
		})
		if report.OK {
			t.Fatalf("expected busy host port %d to fail, got %+v", busyPort, report)
		}
		if report.Checks[0].Passed || !strings.Contains(report.Checks[0].Detail, strconv.Itoa(busyPort)) {
			t.Fatalf("expected host_port_core failure naming %d, got %+v", busyPort, report.Checks[0])
		}
	})

	t.Run("inside_container_uses_docker_only_check", func(t *testing.T) {
		inside := true
		prober := &ports.Prober{
			ListenCheck: func(_ string, _ int) error { return errors.New("cannot assign requested address") },
			Docker:      &stubPortDocker{},
		}
		report := RunDoctor(context.Background(), DoctorInput{
			PortsOnly:       true,
			InsideContainer: &inside,
			ProjectName:     "alpha",
			CoreBindAddr:    "10.8.0.1:8080",
			DashboardAddr:   "10.8.0.1:8081",
			PortProber:      prober,
		})
		if !report.OK {
			t.Fatalf("inside a container, a listen failure must not fail doctor when Docker shows the port free: %+v", report)
		}
	})

	t.Run("identical_core_and_dashboard_ports_fail", func(t *testing.T) {
		prober := &ports.Prober{
			ListenCheck: func(_ string, _ int) error { return nil },
			Docker:      &stubPortDocker{},
		}
		report := RunDoctor(context.Background(), DoctorInput{
			PortsOnly:     true,
			ProjectName:   "alpha",
			CoreBindAddr:  "127.0.0.1:8085",
			DashboardAddr: "127.0.0.1:8085",
			PortProber:    prober,
		})
		if report.OK {
			t.Fatalf("expected identical core/dashboard ports to fail, got %+v", report)
		}
	})
}
