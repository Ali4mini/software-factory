package ports

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

const (
	// DefaultHost is the default loopback host interface for per-project factory ports.
	DefaultHost = "127.0.0.1"
	// DefaultCorePort is the default host port for the factory core HTTP API.
	DefaultCorePort = 8080
	// DefaultDashboardPort is the default host port for the factory dashboard UI.
	DefaultDashboardPort = 8081
	// MaxPort is the highest valid TCP port number.
	MaxPort = 65535
)

// ContainerLister is the minimal Docker Engine surface needed to inspect published host ports.
type ContainerLister interface {
	ContainerList(ctx context.Context, options container.ListOptions) ([]container.Summary, error)
}

// PortOwner describes a running Docker container publishing a host TCP port.
type PortOwner struct {
	ContainerID   string `json:"container_id,omitempty"`
	ContainerName string `json:"container_name,omitempty"`
	Project       string `json:"project,omitempty"`
	Role          string `json:"role,omitempty"`
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      int    `json:"host_port"`
}

// PortCheckResult describes the outcome of a host port availability preflight check.
type PortCheckResult struct {
	Host        string     `json:"host"`
	Port        int        `json:"port"`
	Available   bool       `json:"available"`
	OwnedBySelf bool       `json:"owned_by_self,omitempty"`
	Conflict    *PortOwner `json:"conflict,omitempty"`
	Detail      string     `json:"detail"`
}

// Prober checks host TCP port availability via local listen probes and optional Docker inspection.
type Prober struct {
	// ListenCheck probes whether host:port can be bound on TCP. Defaults to net.Listen.
	ListenCheck func(host string, port int) error
	// Docker optionally lists running containers to identify Docker published ports and owners.
	Docker ContainerLister
}

// NewProber constructs a Prober with the default TCP listen check and optional Docker client.
func NewProber(docker ContainerLister) *Prober {
	return &Prober{
		ListenCheck: defaultListenCheck,
		Docker:      docker,
	}
}

// DefaultProber constructs a Prober backed by the local TCP stack and, if reachable,
// the local Docker Engine client from environment defaults.
func DefaultProber() *Prober {
	var dockerCli ContainerLister
	if cli, err := client.NewClientWithOpts(
		client.FromEnv,
		client.WithAPIVersionNegotiation(),
	); err == nil {
		dockerCli = cli
	}
	return NewProber(dockerCli)
}

func defaultListenCheck(host string, port int) error {
	addr := net.JoinHostPort(normalizeHost(host), strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return ln.Close()
}

func (p *Prober) listenCheck(host string, port int) error {
	if p != nil && p.ListenCheck != nil {
		return p.ListenCheck(host, port)
	}
	return defaultListenCheck(host, port)
}

// FindDockerOwners lists running Docker containers and indexes published TCP host ports.
func (p *Prober) FindDockerOwners(ctx context.Context) (map[int][]PortOwner, error) {
	if p == nil || p.Docker == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	containers, err := p.Docker.ContainerList(ctx, container.ListOptions{All: false})
	if err != nil {
		return nil, err
	}
	owners := make(map[int][]PortOwner)
	for _, ctr := range containers {
		name := containerDisplayName(ctr)
		project := strings.TrimSpace(ctr.Labels["factory.project"])
		role := strings.TrimSpace(ctr.Labels["factory.role"])
		for _, port := range ctr.Ports {
			if port.PublicPort == 0 {
				continue
			}
			if port.Type != "" && !strings.EqualFold(port.Type, "tcp") {
				continue
			}
			hp := int(port.PublicPort)
			owners[hp] = append(owners[hp], PortOwner{
				ContainerID:   ctr.ID,
				ContainerName: name,
				Project:       project,
				Role:          role,
				HostIP:        strings.TrimSpace(port.IP),
				HostPort:      hp,
			})
		}
	}
	return owners, nil
}

// FindFreePort scans upward from startPort on host and returns the first free TCP port
// not present in exclude and not published by a running Docker container.
func (p *Prober) FindFreePort(ctx context.Context, host string, startPort int, exclude map[int]bool) (int, error) {
	host = normalizeHost(host)
	if startPort < 1 || startPort > MaxPort {
		return 0, fmt.Errorf("invalid starting port %d (must be 1..%d)", startPort, MaxPort)
	}
	dockerOwners, _ := p.FindDockerOwners(ctx)
	return p.findFreePortWithOwners(host, startPort, exclude, dockerOwners)
}

func (p *Prober) findFreePortWithOwners(host string, startPort int, exclude map[int]bool, dockerOwners map[int][]PortOwner) (int, error) {
	for port := startPort; port <= MaxPort; port++ {
		if exclude[port] {
			continue
		}
		if len(matchingOwners(dockerOwners[port], host)) > 0 {
			continue
		}
		if err := p.listenCheck(host, port); err == nil {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free TCP port available on %s starting from %d", host, startPort)
}

// AllocatePair scans upward from startCore and startDashboard to pick two distinct free
// host TCP ports on host. Defaults are 8080 and 8081 when start ports are <= 0.
func (p *Prober) AllocatePair(ctx context.Context, host string, startCore, startDashboard int) (int, int, error) {
	host = normalizeHost(host)
	if startCore <= 0 {
		startCore = DefaultCorePort
	}
	if startDashboard <= 0 {
		startDashboard = DefaultDashboardPort
	}
	if startCore > MaxPort {
		return 0, 0, fmt.Errorf("invalid core starting port %d (must be 1..%d)", startCore, MaxPort)
	}
	if startDashboard > MaxPort {
		return 0, 0, fmt.Errorf("invalid dashboard starting port %d (must be 1..%d)", startDashboard, MaxPort)
	}

	dockerOwners, _ := p.FindDockerOwners(ctx)

	corePort, err := p.findFreePortWithOwners(host, startCore, nil, dockerOwners)
	if err != nil {
		return 0, 0, fmt.Errorf("allocate core API port: %w", err)
	}

	dashPort, err := p.findFreePortWithOwners(host, startDashboard, map[int]bool{corePort: true}, dockerOwners)
	if err != nil {
		return 0, 0, fmt.Errorf("allocate dashboard port: %w", err)
	}

	return corePort, dashPort, nil
}

// CheckPortAvailable verifies whether host:port is free OR already owned by ownProject's
// running Docker stack (labeled factory.project=<ownProject>).
func (p *Prober) CheckPortAvailable(ctx context.Context, host string, port int, ownProject string) PortCheckResult {
	host = normalizeHost(host)
	ownProject = strings.TrimSpace(ownProject)
	addr := FormatHostPort(host, port)

	if port < 1 || port > MaxPort {
		return PortCheckResult{
			Host:      host,
			Port:      port,
			Available: false,
			Detail:    fmt.Sprintf("invalid port %d (must be 1..%d)", port, MaxPort),
		}
	}

	dockerOwners, _ := p.FindDockerOwners(ctx)
	matched := matchingOwners(dockerOwners[port], host)
	if len(matched) > 0 {
		var selfOwner *PortOwner
		for i := range matched {
			o := matched[i]
			if ownProject != "" && o.Project == ownProject {
				if selfOwner == nil {
					cp := o
					selfOwner = &cp
				}
				continue
			}
			cp := o
			return PortCheckResult{
				Host:      host,
				Port:      port,
				Available: false,
				Conflict:  &cp,
				Detail:    formatConflictDetail(addr, o),
			}
		}
		if selfOwner != nil {
			return PortCheckResult{
				Host:        host,
				Port:        port,
				Available:   true,
				OwnedBySelf: true,
				Detail: fmt.Sprintf(
					"port %s is already bound by this factory's running stack (project=%s, container=%s)",
					addr, ownProject, selfOwner.ContainerName,
				),
			}
		}
	}

	if err := p.listenCheck(host, port); err != nil {
		return PortCheckResult{
			Host:      host,
			Port:      port,
			Available: false,
			Detail:    fmt.Sprintf("port %s is already in use by another host process (%v)", addr, err),
		}
	}

	return PortCheckResult{
		Host:      host,
		Port:      port,
		Available: true,
		Detail:    fmt.Sprintf("port %s is free", addr),
	}
}

func formatConflictDetail(addr string, owner PortOwner) string {
	switch {
	case owner.Project != "" && owner.ContainerName != "":
		return fmt.Sprintf("port %s is already in use by factory %q (container %s)", addr, owner.Project, owner.ContainerName)
	case owner.Project != "":
		return fmt.Sprintf("port %s is already in use by factory %q", addr, owner.Project)
	case owner.ContainerName != "":
		return fmt.Sprintf("port %s is already in use by Docker container %s", addr, owner.ContainerName)
	default:
		return fmt.Sprintf("port %s is already in use by another Docker container", addr)
	}
}

func containerDisplayName(ctr container.Summary) string {
	for _, n := range ctr.Names {
		trimmed := strings.TrimPrefix(strings.TrimSpace(n), "/")
		if trimmed != "" {
			return trimmed
		}
	}
	if len(ctr.ID) > 12 {
		return ctr.ID[:12]
	}
	return ctr.ID
}

func matchingOwners(owners []PortOwner, targetHost string) []PortOwner {
	if len(owners) == 0 {
		return nil
	}
	targetHost = normalizeHost(targetHost)
	var out []PortOwner
	for _, o := range owners {
		if hostOverlaps(o.HostIP, targetHost) {
			out = append(out, o)
		}
	}
	return out
}

func hostOverlaps(boundIP, targetHost string) bool {
	b := strings.TrimSpace(boundIP)
	t := strings.TrimSpace(targetHost)
	if b == "" || b == "0.0.0.0" || b == "::" {
		return true
	}
	if t == "" || t == "0.0.0.0" || t == "::" {
		return true
	}
	return strings.EqualFold(b, t)
}

func normalizeHost(host string) string {
	h := strings.TrimSpace(host)
	if h == "" {
		return DefaultHost
	}
	return h
}

// FormatHostPort joins host and port into a canonical host:port string.
func FormatHostPort(host string, port int) string {
	return net.JoinHostPort(normalizeHost(host), strconv.Itoa(port))
}

// ParseHostPort parses a host:port, :port, or bare port string, falling back to
// defaultHost and defaultPort when omitted.
func ParseHostPort(raw, defaultHost string, defaultPort int) (string, int, error) {
	defaultHost = normalizeHost(defaultHost)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if defaultPort < 1 || defaultPort > MaxPort {
			return "", 0, fmt.Errorf("invalid default port %d", defaultPort)
		}
		return defaultHost, defaultPort, nil
	}

	// Bare numeric port (e.g. "8082").
	if !strings.Contains(trimmed, ":") {
		p, err := strconv.Atoi(trimmed)
		if err != nil || p < 1 || p > MaxPort {
			return "", 0, fmt.Errorf("invalid host:port %q", raw)
		}
		return defaultHost, p, nil
	}

	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return "", 0, fmt.Errorf("invalid host:port %q: %w", raw, err)
	}
	p, err := strconv.Atoi(strings.TrimSpace(portStr))
	if err != nil || p < 1 || p > MaxPort {
		return "", 0, fmt.Errorf("invalid port in %q (must be 1..%d)", raw, MaxPort)
	}
	if strings.TrimSpace(host) == "" {
		host = defaultHost
	}
	return strings.TrimSpace(host), p, nil
}

// ParseDotEnv reads key=value pairs from a .env file, ignoring comments and blank lines.
func ParseDotEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	values := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		val = strings.TrimSpace(val)
		if len(val) >= 2 {
			if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
				val = val[1 : len(val)-1]
			}
		}
		values[key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", path, err)
	}
	return values, nil
}

// ErrPortConflict is returned when a required host port is already in use.
var ErrPortConflict = errors.New("host port conflict")
