package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Ali4mini/software-factory/internal/store"
)

const (
	watchInitialBackoff = 50 * time.Millisecond
	watchMaxBackoff     = 5 * time.Second
	maxSSELineBytes     = 4 << 20
)

type watchOptions struct {
	RunID          string
	APIURL         string
	Token          string
	AfterID        int64
	JSON           bool
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	HTTPClient     *http.Client
}

func runWatch(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(stderr)

	apiURL := fs.String("api", envOrDefault("FACTORY_API_URL", defaultAPIURL), "factory core API base URL")
	token := fs.String("token", os.Getenv("FACTORY_TOKEN"), "operator Bearer token (or FACTORY_TOKEN env)")
	afterID := fs.Int64("after-id", 0, "replay events after this event ID")
	asJSON := fs.Bool("json", false, "output raw event JSON lines")

	var positionalRunID string
	parseArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positionalRunID = strings.TrimSpace(args[0])
		parseArgs = args[1:]
	}

	if err := fs.Parse(parseArgs); err != nil {
		return err
	}

	if positionalRunID == "" {
		if fs.NArg() == 0 {
			return errors.New("usage: factory watch <run-id> [--api <url>] [--token <tok>]")
		}
		positionalRunID = strings.TrimSpace(fs.Arg(0))
		if fs.NArg() > 1 {
			return fmt.Errorf("unexpected extra arguments: %v", fs.Args()[1:])
		}
	} else if fs.NArg() > 0 {
		return fmt.Errorf("unexpected extra arguments: %v", fs.Args())
	}

	if positionalRunID == "" {
		return errors.New("run-id is required")
	}
	if *afterID < 0 {
		return errors.New("--after-id must be >= 0")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(*apiURL), "/")
	if baseURL == "" {
		return errors.New("--api is required")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	return watchRun(ctx, watchOptions{
		RunID:          positionalRunID,
		APIURL:         baseURL,
		Token:          strings.TrimSpace(*token),
		AfterID:        *afterID,
		JSON:           *asJSON,
		InitialBackoff: watchInitialBackoff,
		MaxBackoff:     watchMaxBackoff,
	}, stdout, stderr)
}

func watchRun(ctx context.Context, opts watchOptions, stdout, stderr io.Writer) error {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
				ResponseHeaderTimeout: 15 * time.Second,
			},
		}
	}

	initialBackoff := opts.InitialBackoff
	if initialBackoff <= 0 {
		initialBackoff = watchInitialBackoff
	}
	maxBackoff := opts.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = watchMaxBackoff
	}

	q := url.Values{}
	q.Set("run_id", opts.RunID)
	if opts.AfterID > 0 {
		q.Set("after_id", strconv.FormatInt(opts.AfterID, 10))
	}
	streamURL := strings.TrimRight(opts.APIURL, "/") + "/api/v1/events/stream?" + q.Encode()

	lastNumericID := opts.AfterID
	lastEventID := ""
	if opts.AfterID > 0 {
		lastEventID = strconv.FormatInt(opts.AfterID, 10)
	}
	backoff := initialBackoff

	for {
		if ctx.Err() != nil {
			return nil
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
		if err != nil {
			return fmt.Errorf("build watch request: %w", err)
		}
		req.Header.Set("Accept", "text/event-stream")
		if opts.Token != "" {
			req.Header.Set("Authorization", "Bearer "+opts.Token)
		}
		if lastEventID != "" {
			req.Header.Set("Last-Event-ID", lastEventID)
		}

		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			_, _ = fmt.Fprintf(stderr, "watch disconnected (%v); reconnecting in %s...\n", err, backoff)
			if !sleepWithContext(ctx, backoff) {
				return nil
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			_ = resp.Body.Close()
			return formatAPIError(resp.StatusCode, raw)
		}
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			_ = resp.Body.Close()
			_, _ = fmt.Fprintf(stderr, "watch HTTP %d (%s); reconnecting in %s...\n",
				resp.StatusCode, strings.TrimSpace(string(raw)), backoff)
			if !sleepWithContext(ctx, backoff) {
				return nil
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		backoff = initialBackoff
		terminal, readErr := consumeSSEStream(resp.Body, opts.JSON, &lastNumericID, &lastEventID, stdout)
		_ = resp.Body.Close()

		if terminal || ctx.Err() != nil {
			return nil
		}
		if readErr != nil {
			_, _ = fmt.Fprintf(stderr, "watch stream ended (%v); reconnecting in %s...\n", readErr, backoff)
		} else {
			_, _ = fmt.Fprintf(stderr, "watch stream closed; reconnecting in %s...\n", backoff)
		}
		if !sleepWithContext(ctx, backoff) {
			return nil
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

type sseMessage struct {
	ID    string
	Event string
	Data  string
}

func consumeSSEStream(
	r io.Reader,
	asJSON bool,
	lastNumericID *int64,
	lastEventID *string,
	stdout io.Writer,
) (bool, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSELineBytes)

	var cur sseMessage
	var dataLines []string

	dispatch := func() (bool, error) {
		if cur.ID == "" && cur.Event == "" && len(dataLines) == 0 {
			return false, nil
		}
		cur.Data = strings.Join(dataLines, "\n")
		msg := cur
		cur = sseMessage{}
		dataLines = nil

		if msg.ID != "" {
			if n, err := strconv.ParseInt(msg.ID, 10, 64); err == nil {
				if n <= *lastNumericID {
					return false, nil
				}
				*lastNumericID = n
				*lastEventID = msg.ID
			} else {
				if msg.ID == *lastEventID {
					return false, nil
				}
				*lastEventID = msg.ID
			}
		}

		var ev store.Event
		var decodedEvent bool
		if msg.Data != "" {
			if err := json.Unmarshal([]byte(msg.Data), &ev); err == nil && (ev.ID > 0 || ev.EventType != "") {
				decodedEvent = true
				if ev.ID > 0 && msg.ID == "" {
					if ev.ID <= *lastNumericID {
						return false, nil
					}
					*lastNumericID = ev.ID
					*lastEventID = strconv.FormatInt(ev.ID, 10)
				}
			}
		}

		if asJSON {
			if msg.Data != "" {
				_, _ = fmt.Fprintln(stdout, msg.Data)
			}
		} else {
			_, _ = fmt.Fprintln(stdout, formatWatchLine(msg, ev, decodedEvent))
		}

		if isTerminalWatchEvent(msg.Event, ev) {
			return true, nil
		}
		return false, nil
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			terminal, err := dispatch()
			if err != nil || terminal {
				return terminal, err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, val, hasColon := strings.Cut(line, ":")
		if hasColon {
			val = strings.TrimPrefix(val, " ")
		}
		switch field {
		case "id":
			cur.ID = val
		case "event":
			cur.Event = val
		case "data":
			dataLines = append(dataLines, val)
		}
	}

	if err := scanner.Err(); err != nil {
		return false, err
	}
	return false, nil
}

func formatWatchLine(msg sseMessage, ev store.Event, decodedEvent bool) string {
	eventName := ev.EventType
	if eventName == "" {
		eventName = msg.Event
	}
	if eventName == "" {
		eventName = "message"
	}

	ts := "-"
	if !ev.CreatedAt.IsZero() {
		ts = ev.CreatedAt.UTC().Format(time.RFC3339)
	}

	idLabel := msg.ID
	if idLabel == "" && ev.ID > 0 {
		idLabel = strconv.FormatInt(ev.ID, 10)
	}
	if idLabel == "" {
		idLabel = "-"
	}

	actor := strings.TrimSpace(ev.ActorType + "/" + ev.ActorID)
	actor = strings.Trim(actor, "/")
	if actor == "" {
		actor = "system"
	}

	payload := strings.TrimSpace(ev.PayloadJSON)
	if !decodedEvent && payload == "" && msg.Data != "" {
		payload = msg.Data
	}
	if payload == "" || payload == "{}" {
		return fmt.Sprintf("[%s] #%s %s (%s)", ts, idLabel, eventName, actor)
	}
	return fmt.Sprintf("[%s] #%s %s (%s) %s", ts, idLabel, eventName, actor, payload)
}

func isTerminalWatchEvent(sseEventType string, ev store.Event) bool {
	for _, candidate := range []string{sseEventType, ev.EventType} {
		switch strings.TrimSpace(candidate) {
		case "run_finished", "run_cancelled", "run_failed", "merged", "held_for_human", "failed", "cancelled":
			return true
		}
	}
	return false
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
