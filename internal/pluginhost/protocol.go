package pluginhost

import (
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// JSONRPCVersion is the supported JSON-RPC protocol version.
const JSONRPCVersion = "2.0"

// Standard JSON-RPC 2.0 and Factory plugin error codes from docs/11-technical-contracts.md.
const (
	ErrCodeParseError        = -32700
	ErrCodeInvalidRequest    = -32600
	ErrCodeMethodNotFound    = -32601
	ErrCodeInvalidParams     = -32602
	ErrCodeInternalError     = -32603
	ErrCodePermissionDenied  = -32001
	ErrCodeBudgetExceeded    = -32002
	ErrCodeUpstreamTransient = -32003
)

// Standard plugin RPC method names.
const (
	MethodPluginManifest    = "plugin.manifest"
	MethodPluginHealth      = "plugin.health"
	MethodSourcePoll        = "source.poll"
	MethodSourceCreateIssue = "source.create_issue"
	MethodSourceListIssues  = "source.list_issues"
	MethodSinkPostComment   = "sink.post_comment"
	MethodSinkNotify        = "sink.notify"
	MethodAgentRun          = "agent.run"
	MethodGateEvaluate      = "gate.evaluate"
	MethodHookEmit          = "hook.emit"
	MethodWidgetQuery       = "widget.query"
)

// Capability declares one capability provided by a plugin.
type Capability struct {
	Kind string `json:"kind" yaml:"kind"`
	Role string `json:"role,omitempty" yaml:"role,omitempty"`
}

// Permissions declares host-enforced resource permissions requested by a plugin.
type Permissions struct {
	Network    []string `json:"network,omitempty" yaml:"network,omitempty"`
	Secrets    []string `json:"secrets,omitempty" yaml:"secrets,omitempty"`
	Filesystem string   `json:"filesystem,omitempty" yaml:"filesystem,omitempty"`
}

// StringOrSlice accepts either a single scalar string or a string slice in YAML.
type StringOrSlice []string

// UnmarshalYAML decodes a scalar string or a sequence of strings.
func (s *StringOrSlice) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		var single string
		if err := value.Decode(&single); err != nil {
			return err
		}
		if strings.TrimSpace(single) == "" {
			*s = nil
		} else {
			*s = []string{single}
		}
		return nil
	}
	var list []string
	if err := value.Decode(&list); err != nil {
		return err
	}
	*s = list
	return nil
}

// RuntimeConfig declares how an external or built-in plugin executes.
type RuntimeConfig struct {
	Type     string        `json:"type,omitempty" yaml:"type,omitempty"`
	Image    string        `json:"image,omitempty" yaml:"image,omitempty"`
	Protocol string        `json:"protocol,omitempty" yaml:"protocol,omitempty"`
	Command  StringOrSlice `json:"command,omitempty" yaml:"command,omitempty"`
}

// Manifest describes a plugin's identity, API compatibility, capabilities,
// requested permissions, and subscribed lifecycle hooks.
type Manifest struct {
	Name        string         `json:"name" yaml:"name"`
	Version     string         `json:"version" yaml:"version"`
	API         string         `json:"api" yaml:"api"`
	Provides    []Capability   `json:"provides" yaml:"provides"`
	Runtime     *RuntimeConfig `json:"runtime,omitempty" yaml:"runtime,omitempty"`
	Permissions Permissions    `json:"permissions" yaml:"permissions"`
	Config      map[string]any `json:"config,omitempty" yaml:"config,omitempty"`
	Hooks       []string       `json:"hooks,omitempty" yaml:"hooks,omitempty"`
}

// HealthStatus reports the liveness/readiness of a registered plugin.
type HealthStatus struct {
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
	Error  string `json:"error,omitempty"`
}

// RPCRequest is a JSON-RPC 2.0 request frame.
type RPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// RPCResponse is a JSON-RPC 2.0 response frame.
type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error payload.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error implements the error interface.
func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// HookEmitParams is the request payload for hook.emit.
type HookEmitParams struct {
	Hook  string `json:"hook"`
	Event any    `json:"event"`
}

// HookEmitResult is the response payload for hook.emit.
type HookEmitResult struct {
	OK bool `json:"ok"`
}

// CheckAPIv1 strictly validates that a plugin's declared API version is
// compatible with major version 1 ("^1", "1", "1.x", "^1.x", or "1.<minor>[.<patch>]").
func CheckAPIv1(api string) error {
	s := strings.TrimSpace(api)
	if s == "" {
		return fmt.Errorf("empty plugin api version (expected ^1)")
	}
	s = strings.TrimPrefix(s, "^")
	if s == "1" {
		return nil
	}
	if !strings.HasPrefix(s, "1.") {
		return fmt.Errorf("incompatible plugin api %q (expected ^1, 1, 1.x, or ^1.x)", api)
	}
	rest := s[2:]
	if rest == "" {
		return fmt.Errorf("incompatible plugin api %q (trailing dot)", api)
	}
	for _, part := range strings.Split(rest, ".") {
		if part == "" {
			return fmt.Errorf("incompatible plugin api %q", api)
		}
		if part == "x" || part == "X" || part == "*" {
			continue
		}
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return fmt.Errorf("incompatible plugin api %q", api)
			}
		}
	}
	return nil
}

func checkAPIv1(api string) error {
	return CheckAPIv1(api)
}
