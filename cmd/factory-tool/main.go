package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const (
	defaultSocketPath = "/run/factory/tool.sock"
	envSocketVar      = "FACTORY_TOOL_SOCKET"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		if err := runList(ctx, rest, stdout); err != nil {
			fmt.Fprintf(stderr, "factory-tool list: %v\n", err)
			return 1
		}
		return 0
	case "call":
		if err := runCall(ctx, rest, stdout); err != nil {
			fmt.Fprintf(stderr, "factory-tool call: %v\n", err)
			return 1
		}
		return 0
	case "mcp":
		if err := runMCP(ctx, rest, stdin, stdout); err != nil {
			fmt.Fprintf(stderr, "factory-tool mcp: %v\n", err)
			return 1
		}
		return 0
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", sub)
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  factory-tool list [--socket <path>]
  factory-tool call <plugin> <tool> [--json <payload>] [--socket <path>]
  factory-tool mcp [--plugin <name>] [--socket <path>]`)
}

func resolveSocketPath(flagVal string) string {
	if trimmed := strings.TrimSpace(flagVal); trimmed != "" {
		return trimmed
	}
	if env := strings.TrimSpace(os.Getenv(envSocketVar)); env != "" {
		return env
	}
	return defaultSocketPath
}

func newUnixHTTPClient(socketPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
			},
		},
	}
}

func runList(ctx context.Context, args []string, stdout io.Writer) error {
	socketFlag := ""
	pluginFlag := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--socket" || arg == "-socket":
			if i+1 >= len(args) {
				return errors.New("--socket requires a value")
			}
			i++
			socketFlag = args[i]
		case strings.HasPrefix(arg, "--socket="):
			socketFlag = strings.TrimPrefix(arg, "--socket=")
		case arg == "--plugin":
			if i+1 >= len(args) {
				return errors.New("--plugin requires a value")
			}
			i++
			pluginFlag = args[i]
		case strings.HasPrefix(arg, "--plugin="):
			pluginFlag = strings.TrimPrefix(arg, "--plugin=")
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown flag %q", arg)
		default:
			return fmt.Errorf("unexpected argument %q", arg)
		}
	}

	sockPath := resolveSocketPath(socketFlag)
	client := newUnixHTTPClient(sockPath)
	endpoint := "http://unix/tools"
	if strings.TrimSpace(pluginFlag) != "" {
		endpoint += "?plugin=" + url.QueryEscape(strings.TrimSpace(pluginFlag))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request %s: %w", sockPath, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return formatHTTPError(resp.StatusCode, body)
	}

	return writeLine(stdout, body)
}

func runCall(ctx context.Context, args []string, stdout io.Writer) error {
	socketFlag := ""
	jsonFlag := "{}"
	var positional []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--socket" || arg == "-socket":
			if i+1 >= len(args) {
				return errors.New("--socket requires a value")
			}
			i++
			socketFlag = args[i]
		case strings.HasPrefix(arg, "--socket="):
			socketFlag = strings.TrimPrefix(arg, "--socket=")
		case arg == "--json" || arg == "-json":
			if i+1 >= len(args) {
				return errors.New("--json requires a value")
			}
			i++
			jsonFlag = args[i]
		case strings.HasPrefix(arg, "--json="):
			jsonFlag = strings.TrimPrefix(arg, "--json=")
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown flag %q", arg)
		default:
			positional = append(positional, arg)
		}
	}

	if len(positional) != 2 {
		return fmt.Errorf("expected <plugin> <tool>, got %d positional args", len(positional))
	}
	plugin := strings.TrimSpace(positional[0])
	tool := strings.TrimSpace(positional[1])
	if plugin == "" || tool == "" {
		return errors.New("plugin and tool must be non-empty")
	}

	trimmedJSON := strings.TrimSpace(jsonFlag)
	if trimmedJSON == "" {
		trimmedJSON = "{}"
	}
	if !json.Valid([]byte(trimmedJSON)) {
		return fmt.Errorf("invalid --json payload: %s", trimmedJSON)
	}

	payload, err := json.Marshal(struct {
		Plugin    string          `json:"plugin"`
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}{
		Plugin:    plugin,
		Tool:      tool,
		Arguments: json.RawMessage(trimmedJSON),
	})
	if err != nil {
		return err
	}

	sockPath := resolveSocketPath(socketFlag)
	client := newUnixHTTPClient(sockPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/call", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request %s: %w", sockPath, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return formatHTTPError(resp.StatusCode, body)
	}

	return writeLine(stdout, body)
}

func runMCP(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	socketFlag := ""
	pluginFlag := ""

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--socket" || arg == "-socket":
			if i+1 >= len(args) {
				return errors.New("--socket requires a value")
			}
			i++
			socketFlag = args[i]
		case strings.HasPrefix(arg, "--socket="):
			socketFlag = strings.TrimPrefix(arg, "--socket=")
		case arg == "--plugin" || arg == "-plugin":
			if i+1 >= len(args) {
				return errors.New("--plugin requires a value")
			}
			i++
			pluginFlag = args[i]
		case strings.HasPrefix(arg, "--plugin="):
			pluginFlag = strings.TrimPrefix(arg, "--plugin=")
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown flag %q", arg)
		default:
			return fmt.Errorf("unexpected argument %q", arg)
		}
	}

	sockPath := resolveSocketPath(socketFlag)
	client := newUnixHTTPClient(sockPath)
	endpoint := "http://unix/mcp"
	if trimmedPlugin := strings.TrimSpace(pluginFlag); trimmedPlugin != "" {
		endpoint += "?plugin=" + url.QueryEscape(trimmedPlugin)
	}

	reader := bufio.NewReader(stdin)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		lineBytes, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(lineBytes)
		if len(trimmed) > 0 {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(trimmed))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")

			resp, err := client.Do(req)
			if err != nil {
				return fmt.Errorf("mcp proxy request to %s: %w", sockPath, err)
			}
			respBody, bodyErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if bodyErr != nil {
				return fmt.Errorf("read mcp response: %w", bodyErr)
			}
			if resp.StatusCode == http.StatusNoContent || len(bytes.TrimSpace(respBody)) == 0 {
				// JSON-RPC notifications return no response line.
			} else if resp.StatusCode >= 400 {
				return formatHTTPError(resp.StatusCode, respBody)
			} else {
				var compact bytes.Buffer
				if err := json.Compact(&compact, bytes.TrimSpace(respBody)); err == nil {
					if err := writeLine(stdout, compact.Bytes()); err != nil {
						return err
					}
				} else {
					if err := writeLine(stdout, respBody); err != nil {
						return err
					}
				}
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func formatHTTPError(status int, body []byte) error {
	var errObj struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &errObj); err == nil && errObj.Error != "" {
		return fmt.Errorf("bridge returned %d: %s", status, errObj.Error)
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return fmt.Errorf("bridge returned status %d", status)
	}
	return fmt.Errorf("bridge returned %d: %s", status, trimmed)
}

func writeLine(w io.Writer, body []byte) error {
	trimmed := bytes.TrimRight(body, "\r\n")
	buf := make([]byte, len(trimmed)+1)
	copy(buf, trimmed)
	buf[len(trimmed)] = '\n'
	_, err := w.Write(buf)
	return err
}
