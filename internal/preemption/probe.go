package preemption

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const defaultProcRoot = "/proc"

// SystemProbe abstracts host resource and CI activity inspection for preemption checks.
type SystemProbe interface {
	LoadAvgRatio() (float64, error)
	FreeMemMB() (int64, error)
	ActiveCIProcess(patterns []string) (string, bool)
	AnyLockFileExists(paths []string) (string, bool)
}

// LinuxProbe inspects Linux /proc filesystem entries and lock files on disk.
type LinuxProbe struct {
	ProcRoot string
	NumCPU   int
}

// Compile-time check guaranteeing *LinuxProbe implements SystemProbe.
var _ SystemProbe = (*LinuxProbe)(nil)

// NewLinuxProbe constructs a LinuxProbe targeting /proc with runtime.NumCPU().
func NewLinuxProbe() *LinuxProbe {
	return &LinuxProbe{
		ProcRoot: defaultProcRoot,
		NumCPU:   runtime.NumCPU(),
	}
}

func (p *LinuxProbe) procRoot() string {
	if strings.TrimSpace(p.ProcRoot) != "" {
		return p.ProcRoot
	}
	return defaultProcRoot
}

func (p *LinuxProbe) numCPU() int {
	if p.NumCPU > 0 {
		return p.NumCPU
	}
	if n := runtime.NumCPU(); n > 0 {
		return n
	}
	return 1
}

// LoadAvgRatio reads the 1-minute load average from <procRoot>/loadavg and
// divides it by the host CPU count.
func (p *LinuxProbe) LoadAvgRatio() (float64, error) {
	path := filepath.Join(p.procRoot(), "loadavg")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", path, err)
	}

	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, fmt.Errorf("parse %s: empty content", path)
	}

	load1, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, fmt.Errorf("parse %s load1 %q: %w", path, fields[0], err)
	}

	return load1 / float64(p.numCPU()), nil
}

// FreeMemMB reads MemAvailable from <procRoot>/meminfo and converts it to MiB/MB.
func (p *LinuxProbe) FreeMemMB() (int64, error) {
	path := filepath.Join(p.procRoot(), "meminfo")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", path, err)
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}

		rest := strings.TrimSpace(strings.TrimPrefix(line, "MemAvailable:"))
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0, fmt.Errorf("parse %s: MemAvailable missing value", path)
		}

		val, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse %s MemAvailable %q: %w", path, fields[0], err)
		}

		unit := "kb"
		if len(fields) >= 2 {
			unit = strings.ToLower(fields[1])
		}
		switch unit {
		case "kb", "kib":
			return val / 1024, nil
		case "mb", "mib":
			return val, nil
		case "gb", "gib":
			return val * 1024, nil
		case "b":
			return val / (1024 * 1024), nil
		default:
			return 0, fmt.Errorf("parse %s MemAvailable unsupported unit %q", path, fields[1])
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("scan %s: %w", path, err)
	}
	return 0, fmt.Errorf("parse %s: %w", path, errors.New("MemAvailable not found"))
}

// ActiveCIProcess scans <procRoot>/<pid>/cmdline entries for any matching pattern.
func (p *LinuxProbe) ActiveCIProcess(patterns []string) (string, bool) {
	activePatterns := make([]string, 0, len(patterns))
	for _, pat := range patterns {
		if pat != "" {
			activePatterns = append(activePatterns, pat)
		}
	}
	if len(activePatterns) == 0 {
		return "", false
	}

	procRoot := p.procRoot()
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return "", false
	}

	for _, entry := range entries {
		if !entry.IsDir() || !isAllDigits(entry.Name()) {
			continue
		}

		cmdlinePath := filepath.Join(procRoot, entry.Name(), "cmdline")
		data, err := os.ReadFile(cmdlinePath)
		if err != nil {
			continue
		}

		cmdline := strings.TrimSpace(strings.ReplaceAll(string(data), "\x00", " "))
		if cmdline == "" {
			continue
		}

		for _, pat := range activePatterns {
			if strings.Contains(cmdline, pat) {
				return pat, true
			}
		}
	}
	return "", false
}

// AnyLockFileExists checks whether any configured CI lock file path exists on disk.
func (p *LinuxProbe) AnyLockFileExists(paths []string) (string, bool) {
	for _, rawPath := range paths {
		path := strings.TrimSpace(rawPath)
		if path == "" {
			continue
		}
		if _, err := os.Stat(path); err == nil {
			return path, true
		}
	}
	return "", false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
