package ports

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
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
	// SelfHostname returns the current process hostname (defaults to os.Hostname) used to
	// match this container's own ID prefix when factory.project labels are absent.
	SelfHostname func() (string, error)
}

// NewProber constructs a Prober with the default TCP listen check and optional Docker client.
func NewProber(docker ContainerLister) *Prober {
	return &Prober{
		ListenCheck:  defaultListenCheck,
		Docker:       docker,
		SelfHostname: os.Hostname,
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

func (p *Prober) selfHostname() string {
	fn := os.Hostname
	if p != nil && p.SelfHostname != nil {
		fn = p.SelfHostname
	}
	h, err := fn()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(h)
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
func (p *Prober) FindFreePort(ctx context.Context, host string, startPort int, exclude map[int]bool, ownProject string) (int, error) {
	host = normalizeHost(host)
	if startPort < 1 || startPort > MaxPort {
		return 0, fmt.Errorf("invalid starting port %d (must be 1..%d)", startPort, MaxPort)
	}
	dockerOwners, _ := p.FindDockerOwners(ctx)
	return p.findFreePortWithOwners(host, startPort, exclude, dockerOwners, ownProject)
}

func (p *Prober) findFreePortWithOwners(host string, startPort int, exclude map[int]bool, dockerOwners map[int][]PortOwner, ownProject string) (int, error) {
	for port := startPort; port <= MaxPort; port++ {
		if exclude[port] {
			continue
		}
		// A port published by this project's own containers is still ours.
		// Re-stamp must keep it instead of treating the running stack as a stranger.
		if res, decided := p.evaluateDockerOwners(host, port, ownProject, dockerOwners); decided {
			if res.OwnedBySelf {
				return port, nil
			}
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
	return p.AllocatePairExcluding(ctx, host, startCore, startDashboard, nil, "")
}

// AllocatePairExcluding behaves like AllocatePair while also treating ports in reserved
// (for example, ports already written to sibling stamped .env files) as unavailable.
// Ports already published by ownProject's containers are kept, matching evaluateDockerOwners.
func (p *Prober) AllocatePairExcluding(ctx context.Context, host string, startCore, startDashboard int, reserved map[int]bool, ownProject string) (int, int, error) {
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

	corePort, err := p.findFreePortWithOwners(host, startCore, reserved, dockerOwners, ownProject)
	if err != nil {
		return 0, 0, fmt.Errorf("allocate core API port: %w", err)
	}

	dashExclude := make(map[int]bool, len(reserved)+1)
	for port, used := range reserved {
		if used {
			dashExclude[port] = true
		}
	}
	dashExclude[corePort] = true

	dashPort, err := p.findFreePortWithOwners(host, startDashboard, dashExclude, dockerOwners, ownProject)
	if err != nil {
		return 0, 0, fmt.Errorf("allocate dashboard port: %w", err)
	}

	return corePort, dashPort, nil
}

// CheckPortAvailable verifies whether host:port is free OR already owned by ownProject's
// running Docker stack (labeled factory.project=<ownProject>) or by this container itself.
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
	if res, decided := p.evaluateDockerOwners(host, port, ownProject, dockerOwners); decided {
		return res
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

// CheckDockerPortAvailable inspects only running Docker containers for conflicts on host:port
// without falling back to a container-namespace net.Listen probe. This is intended for
// containerized startup preflight where host VPN IPs are not bindable inside the container.
func (p *Prober) CheckDockerPortAvailable(ctx context.Context, host string, port int, ownProject string) PortCheckResult {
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

	if p == nil || p.Docker == nil {
		return PortCheckResult{
			Host:      host,
			Port:      port,
			Available: false,
			Detail:    fmt.Sprintf("docker port inspection unavailable; refusing to skip the host port check for %s", addr),
		}
	}

	dockerOwners, err := p.FindDockerOwners(ctx)
	if err != nil {
		return PortCheckResult{
			Host:      host,
			Port:      port,
			Available: false,
			Detail:    fmt.Sprintf("docker port inspection failed (%v); refusing to skip the host port check for %s", err, addr),
		}
	}

	if res, decided := p.evaluateDockerOwners(host, port, ownProject, dockerOwners); decided {
		return res
	}

	return PortCheckResult{
		Host:      host,
		Port:      port,
		Available: true,
		Detail:    fmt.Sprintf("port %s has no conflicting Docker containers", addr),
	}
}

func (p *Prober) evaluateDockerOwners(host string, port int, ownProject string, dockerOwners map[int][]PortOwner) (PortCheckResult, bool) {
	matched := matchingOwners(dockerOwners[port], host)
	if len(matched) == 0 {
		return PortCheckResult{}, false
	}

	addr := FormatHostPort(host, port)
	selfHost := p.selfHostname()

	var selfOwner *PortOwner
	for i := range matched {
		o := matched[i]
		if isSelfContainer(o, ownProject, selfHost) {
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
		}, true
	}

	if selfOwner != nil {
		projectDesc := ownProject
		if projectDesc == "" {
			projectDesc = selfOwner.Project
		}
		detail := fmt.Sprintf("port %s is already bound by this factory's running stack (container=%s)", addr, selfOwner.ContainerName)
		if projectDesc != "" {
			detail = fmt.Sprintf(
				"port %s is already bound by this factory's running stack (project=%s, container=%s)",
				addr, projectDesc, selfOwner.ContainerName,
			)
		}
		return PortCheckResult{
			Host:        host,
			Port:        port,
			Available:   true,
			OwnedBySelf: true,
			Detail:      detail,
		}, true
	}

	return PortCheckResult{}, false
}

func isSelfContainer(owner PortOwner, ownProject, selfHostname string) bool {
	if ownProject != "" && owner.Project == ownProject {
		return true
	}
	// When factory.project label is missing, Docker sets the container hostname to the
	// 12-character prefix of the container ID.
	if owner.Project == "" && selfHostname != "" && owner.ContainerID != "" {
		if owner.ContainerID == selfHostname {
			return true
		}
		if len(selfHostname) >= 12 && strings.HasPrefix(owner.ContainerID, selfHostname) {
			return true
		}
	}
	return false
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

func canonicalHost(h string) string {
	trimmed := strings.TrimSpace(h)
	if strings.EqualFold(trimmed, "localhost") {
		return DefaultHost
	}
	return trimmed
}

func hostOverlaps(boundIP, targetHost string) bool {
	b := canonicalHost(boundIP)
	t := canonicalHost(targetHost)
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

// ParseHostPort parses a host:port, :port, or bare port string.
// When raw is empty or a bare port ("8080"), defaultHost is applied.
// When raw starts with ":" (e.g. ":8080"), wildcard "0.0.0.0" is preserved.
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
		host = "0.0.0.0"
	}
	return strings.TrimSpace(host), p, nil
}

// ScanSiblingReservedPorts scans sibling directories under filepath.Dir(outDir)
// (ignoring outDir itself) for .env files and returns all ports already assigned to
// FACTORY_BIND_ADDR, FACTORY_CORE_PORT, or FACTORY_DASHBOARD_PORT.
func ScanSiblingReservedPorts(outDir string) map[int]bool {
	reserved := make(map[int]bool)
	trimmed := strings.TrimSpace(outDir)
	if trimmed == "" {
		return reserved
	}

	absOut, err := filepath.Abs(trimmed)
	if err != nil {
		absOut = filepath.Clean(trimmed)
	}
	parentDir := filepath.Dir(absOut)
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return reserved
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		siblingDir := filepath.Join(parentDir, entry.Name())
		if siblingDir == absOut {
			continue
		}
		vals, err := ParseDotEnv(filepath.Join(siblingDir, ".env"))
		if err != nil {
			continue
		}
		if rawBind := strings.TrimSpace(vals["FACTORY_BIND_ADDR"]); rawBind != "" {
			if _, p, pErr := ParseHostPort(rawBind, DefaultHost, DefaultCorePort); pErr == nil && p >= 1 && p <= MaxPort {
				reserved[p] = true
			}
		}
		if rawCore := strings.TrimSpace(vals["FACTORY_CORE_PORT"]); rawCore != "" {
			if p, pErr := strconv.Atoi(rawCore); pErr == nil && p >= 1 && p <= MaxPort {
				reserved[p] = true
			}
		}
		if rawDash := strings.TrimSpace(vals["FACTORY_DASHBOARD_PORT"]); rawDash != "" {
			if _, p, pErr := ParseHostPort(rawDash, DefaultHost, DefaultDashboardPort); pErr == nil && p >= 1 && p <= MaxPort {
				reserved[p] = true
			}
		}
	}
	return reserved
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
