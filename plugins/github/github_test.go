package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ali4mini/software-factory/internal/pluginhost"
)

func TestClient_PollUsesETagAndHandles304(t *testing.T) {
	var (
		mu              sync.Mutex
		issueIfNoneList []string
		issueCallCount  int
		commentCalls    []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-bot-pat" {
			t.Errorf("Authorization = %q, want %q", r.Header.Get("Authorization"), "Bearer test-bot-pat")
		}
		if r.Header.Get("Accept") != "application/vnd.github+json" {
			t.Errorf("Accept = %q, want application/vnd.github+json", r.Header.Get("Accept"))
		}

		switch r.URL.Path {
		case "/repos/owner/repo/issues":
			mu.Lock()
			issueCallCount++
			callNum := issueCallCount
			issueIfNoneList = append(issueIfNoneList, r.Header.Get("If-None-Match"))
			mu.Unlock()

			if got := r.URL.Query().Get("labels"); got != "factory" {
				t.Errorf("labels query = %q, want %q", got, "factory")
			}

			if callNum == 1 {
				w.Header().Set("ETag", `W/"issues-etag-1"`)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":     42,
						"title":      "Add login endpoint",
						"body":       "Please implement /login",
						"html_url":   "https://github.com/owner/repo/issues/42",
						"created_at": "2026-11-22T01:00:00Z",
						"updated_at": "2026-11-22T01:05:00Z",
						"user":       map[string]any{"login": "alice", "type": "User"},
						"labels":     []map[string]any{{"name": "factory"}},
					},
					{
						// GitHub's /issues endpoint also returns PRs; plugin must skip them.
						"number":       43,
						"title":        "Existing PR",
						"html_url":     "https://github.com/owner/repo/pull/43",
						"pull_request": map[string]any{"url": "https://api.github.com/repos/owner/repo/pulls/43"},
						"user":         map[string]any{"login": "alice", "type": "User"},
						"labels":       []map[string]any{{"name": "factory"}},
					},
				})
				return
			}

			if r.Header.Get("If-None-Match") != `W/"issues-etag-1"` {
				t.Errorf("second call If-None-Match = %q, want %q", r.Header.Get("If-None-Match"), `W/"issues-etag-1"`)
			}
			w.WriteHeader(http.StatusNotModified)

		case "/repos/owner/repo/issues/17/comments":
			mu.Lock()
			commentCalls = append(commentCalls, r.URL.RawQuery)
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":         1001,
					"body":       "Old human message already seen",
					"created_at": "2026-11-22T00:50:00Z",
					"updated_at": "2026-11-22T00:50:00Z",
					"user":       map[string]any{"login": "alice", "type": "User"},
				},
				{
					"id":         1002,
					"body":       "Clarification question from bot",
					"created_at": "2026-11-22T01:10:00Z",
					"updated_at": "2026-11-22T01:10:00Z",
					"user":       map[string]any{"login": "factory-bot[bot]", "type": "Bot"},
				},
				{
					"id":         1003,
					"body":       "Automated comment from configured bot user",
					"created_at": "2026-11-22T01:11:00Z",
					"updated_at": "2026-11-22T01:11:00Z",
					"user":       map[string]any{"login": "factory-pat-bot", "type": "User"},
				},
				{
					"id":         1004,
					"body":       "Use JWT with 15m TTL",
					"created_at": "2026-11-22T01:15:00Z",
					"updated_at": "2026-11-22T01:15:00Z",
					"user":       map[string]any{"login": "alice", "type": "User"},
				},
			})

		default:
			t.Errorf("unexpected request path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewGitHubClient(srv.URL, "test-bot-pat", "owner/repo", srv.Client())
	ctx := context.Background()

	// Poll 1: empty ETag, cursor set before 01:15 comment, waiting_issues includes 17.
	res1, err := client.Poll(ctx, SourcePollParams{
		ETag:   "",
		Cursor: "2026-11-22T01:00:00Z",
		Config: PollConfig{
			Repo:          "owner/repo",
			TriggerLabel:  "factory",
			WaitingLabel:  "factory:waiting-human",
			WaitingIssues: []int{17},
			BotLogin:      "factory-pat-bot",
		},
	})
	if err != nil {
		t.Fatalf("Poll(1) error = %v", err)
	}
	if res1.ETag != `W/"issues-etag-1"` {
		t.Fatalf("Poll(1) ETag = %q, want %q", res1.ETag, `W/"issues-etag-1"`)
	}
	if res1.Cursor != "2026-11-22T01:15:00Z" {
		t.Fatalf("Poll(1) Cursor = %q, want %q", res1.Cursor, "2026-11-22T01:15:00Z")
	}
	if len(res1.Events) != 2 {
		t.Fatalf("Poll(1) len(Events) = %d, want 2 (1 labeled issue + 1 human reply): %+v", len(res1.Events), res1.Events)
	}

	evIssue := res1.Events[0]
	if evIssue.Type != "issue_labeled" || evIssue.IssueNumber != 42 || evIssue.Title != "Add login endpoint" {
		t.Fatalf("unexpected issue event: %+v", evIssue)
	}
	evReply := res1.Events[1]
	if evReply.Type != "human_reply" || evReply.IssueNumber != 17 || evReply.CommentID != 1004 || evReply.Author != "alice" || evReply.Body != "Use JWT with 15m TTL" {
		t.Fatalf("unexpected human reply event: %+v", evReply)
	}

	// Poll 2: sends stored ETag -> 304 Not Modified, no waiting issues -> empty events and preserved ETag.
	res2, err := client.Poll(ctx, SourcePollParams{
		ETag:   res1.ETag,
		Cursor: res1.Cursor,
		Config: PollConfig{
			Repo:         "owner/repo",
			TriggerLabel: "factory",
		},
	})
	if err != nil {
		t.Fatalf("Poll(2) error = %v", err)
	}
	if res2.ETag != res1.ETag {
		t.Fatalf("Poll(2) ETag = %q, want unchanged %q", res2.ETag, res1.ETag)
	}
	if res2.Cursor != res1.Cursor {
		t.Fatalf("Poll(2) Cursor = %q, want unchanged %q", res2.Cursor, res1.Cursor)
	}
	if len(res2.Events) != 0 {
		t.Fatalf("Poll(2) Events = %+v, want empty", res2.Events)
	}
	if len(issueIfNoneList) != 2 || issueIfNoneList[0] != "" || issueIfNoneList[1] != `W/"issues-etag-1"` {
		t.Fatalf("If-None-Match headers = %v, want ['', 'W/\"issues-etag-1\"']", issueIfNoneList)
	}
	if len(commentCalls) != 1 {
		t.Fatalf("commentCalls = %v, want 1", commentCalls)
	}
}

func TestClient_CreateIssueCommentOpenAndAutoMergePR(t *testing.T) {
	type capturedReq struct {
		method string
		path   string
		auth   string
		body   map[string]any
	}

	var (
		mu       sync.Mutex
		requests []capturedReq
		openMode string // "create" or "update"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		if len(rawBody) > 0 {
			_ = json.Unmarshal(rawBody, &parsed)
		}

		mu.Lock()
		requests = append(requests, capturedReq{
			method: r.Method,
			path:   r.URL.Path,
			auth:   r.Header.Get("Authorization"),
			body:   parsed,
		})
		mode := openMode
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   101,
				"html_url": "https://github.com/owner/repo/issues/101",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/101/comments":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 55501,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/pulls":
			if mode == "update" {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":   77,
						"html_url": "https://github.com/owner/repo/pull/77",
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/pulls":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   77,
				"html_url": "https://github.com/owner/repo/pull/77",
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/owner/repo/pulls/77":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   77,
				"html_url": "https://github.com/owner/repo/pull/77",
			})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/owner/repo/pulls/77/merge":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"merged": true,
				"sha":    "abc123def456",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/77/labels":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "factory:needs-human"},
			})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewGitHubClient(srv.URL, "secret-pat", "owner/repo", srv.Client())
	ctx := context.Background()

	// 1. CreateIssue with parent_issue reference
	created, err := client.CreateIssue(ctx, CreateIssueParams{
		Title:       "Split child task",
		Body:        "Implement sub-feature",
		Labels:      []string{"factory"},
		ParentIssue: 42,
	})
	if err != nil {
		t.Fatalf("CreateIssue error = %v", err)
	}
	if created.IssueNumber != 101 || created.URL != "https://github.com/owner/repo/issues/101" {
		t.Fatalf("unexpected CreateIssue result: %+v", created)
	}

	// 2. PostComment
	comment, err := client.PostComment(ctx, PostCommentParams{
		IssueOrPR: 101,
		Body:      "Starting work",
	})
	if err != nil {
		t.Fatalf("PostComment error = %v", err)
	}
	if comment.CommentID != 55501 {
		t.Fatalf("CommentID = %d, want 55501", comment.CommentID)
	}

	// 3. OpenPR (create new)
	mu.Lock()
	openMode = "create"
	mu.Unlock()
	pr, err := client.OpenPR(ctx, OpenPRParams{
		Title: "feat: login",
		Body:  "Closes #101",
		Head:  "factory/issue-101",
		Base:  "main",
		Draft: true,
	})
	if err != nil {
		t.Fatalf("OpenPR(create) error = %v", err)
	}
	if pr.PRNumber != 77 || pr.URL != "https://github.com/owner/repo/pull/77" {
		t.Fatalf("unexpected OpenPR(create) result: %+v", pr)
	}

	// 4. OpenPR (update existing head-branch PR)
	mu.Lock()
	openMode = "update"
	mu.Unlock()
	prUpdated, err := client.OpenPR(ctx, OpenPRParams{
		Title: "feat: login (updated)",
		Body:  "Closes #101\nReady for review",
		Head:  "factory/issue-101",
		Base:  "main",
		Draft: false,
	})
	if err != nil {
		t.Fatalf("OpenPR(update) error = %v", err)
	}
	if prUpdated.PRNumber != 77 {
		t.Fatalf("unexpected OpenPR(update) result: %+v", prUpdated)
	}

	// 5. AddLabel
	lblRes, err := client.AddLabel(ctx, AddLabelParams{
		IssueOrPR: 77,
		Labels:    []string{"factory:needs-human"},
	})
	if err != nil {
		t.Fatalf("AddLabel error = %v", err)
	}
	if !lblRes.OK {
		t.Fatalf("AddLabel OK = false, want true")
	}

	// 6. MergePR
	merged, err := client.MergePR(ctx, MergePRParams{
		PRNumber:    77,
		MergeMethod: "squash",
		CommitTitle: "feat: login (#77)",
	})
	if err != nil {
		t.Fatalf("MergePR error = %v", err)
	}
	if !merged.Merged || merged.SHA != "abc123def456" {
		t.Fatalf("unexpected MergePR result: %+v", merged)
	}

	// Verify exact Bearer auth & payloads recorded
	mu.Lock()
	defer mu.Unlock()
	for i, req := range requests {
		if req.auth != "Bearer secret-pat" {
			t.Errorf("req[%d] (%s %s) Authorization = %q, want Bearer secret-pat", i, req.method, req.path, req.auth)
		}
	}

	// Verify CreateIssue payload includes parent #42 and labels
	issueBody, _ := requests[0].body["body"].(string)
	if !strings.Contains(issueBody, "#42") {
		t.Errorf("CreateIssue body %q does not reference parent #42", issueBody)
	}
	if !reflect.DeepEqual(requests[0].body["labels"], []any{"factory"}) {
		t.Errorf("CreateIssue labels = %v, want [factory]", requests[0].body["labels"])
	}

	// Verify POST /pulls payload
	postPR := requests[3]
	if postPR.method != http.MethodPost || postPR.path != "/repos/owner/repo/pulls" {
		t.Fatalf("expected POST /pulls at index 3, got %s %s", postPR.method, postPR.path)
	}
	if postPR.body["head"] != "factory/issue-101" || postPR.body["base"] != "main" || postPR.body["draft"] != true {
		t.Errorf("unexpected POST /pulls payload: %v", postPR.body)
	}

	// Verify PATCH /pulls/77 payload
	patchPR := requests[5]
	if patchPR.method != http.MethodPatch || patchPR.path != "/repos/owner/repo/pulls/77" {
		t.Fatalf("expected PATCH /pulls/77 at index 5, got %s %s", patchPR.method, patchPR.path)
	}
	if patchPR.body["title"] != "feat: login (updated)" {
		t.Errorf("unexpected PATCH /pulls/77 title: %v", patchPR.body["title"])
	}

	// Verify POST /issues/77/labels payload
	addLabelReq := requests[6]
	if addLabelReq.method != http.MethodPost || addLabelReq.path != "/repos/owner/repo/issues/77/labels" {
		t.Fatalf("expected POST /issues/77/labels at index 6, got %s %s", addLabelReq.method, addLabelReq.path)
	}
	if !reflect.DeepEqual(addLabelReq.body["labels"], []any{"factory:needs-human"}) {
		t.Errorf("unexpected AddLabel payload: %v", addLabelReq.body)
	}

	// Verify PUT /pulls/77/merge payload
	mergeReq := requests[7]
	if mergeReq.method != http.MethodPut || mergeReq.path != "/repos/owner/repo/pulls/77/merge" {
		t.Fatalf("expected PUT /pulls/77/merge at index 7, got %s %s", mergeReq.method, mergeReq.path)
	}
	if mergeReq.body["merge_method"] != "squash" || mergeReq.body["commit_title"] != "feat: login (#77)" {
		t.Errorf("unexpected MergePR payload: %v", mergeReq.body)
	}
}

func TestPluginRPC_ManifestAndPollOverStdio(t *testing.T) {
	var commentPosted atomic.Bool
	var pollCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/issues":
			n := pollCount.Add(1)
			if n == 1 {
				w.Header().Set("ETag", `W/"v1"`)
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":     9,
						"title":      "Fix typo",
						"body":       "Fix README typo",
						"html_url":   "https://github.com/acme/app/issues/9",
						"created_at": "2026-11-22T02:00:00Z",
						"updated_at": "2026-11-22T02:00:00Z",
						"user":       map[string]any{"login": "bob", "type": "User"},
						"labels":     []map[string]any{{"name": "factory"}},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotModified)

		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/issues/9/comments":
			commentPosted.Store(true)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 888})

		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/issues":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   12,
				"html_url": "https://github.com/acme/app/issues/12",
			})

		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{})

		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/pulls":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   15,
				"html_url": "https://github.com/acme/app/pull/15",
			})

		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/issues/15/labels":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "factory:needs-human"}})

		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/app/pulls/15/merge":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"merged": true,
				"sha":    "deadbeef",
			})

		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/denied/issues":
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Bad credentials"})

		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/flaky/issues":
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Service unavailable"})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Build real standalone binary to exercise pluginhost.StdioTransport end-to-end.
	binPath := filepath.Join(t.TempDir(), "factory-plugin-github")
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build plugins/github failed: %v\n%s", err, out)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	host := pluginhost.NewHost()
	t.Cleanup(func() { _ = host.Close() })

	host.RegisterBuiltin("github", binPath, []string{
		"FACTORY_GITHUB_REPO=acme/app",
		"FACTORY_GITHUB_API_URL=" + srv.URL,
	})

	if err := host.Start(ctx); err != nil {
		t.Fatalf("host.Start() error = %v", err)
	}

	// Verify manifest registration
	m, ok := host.Manifest("github")
	if !ok {
		t.Fatal("expected github manifest registered")
	}
	if m.Name != "github" || m.API != "^1" {
		t.Fatalf("unexpected manifest identity: %+v", m)
	}
	if len(m.Permissions.Secrets) != 0 {
		t.Fatalf("expected no declared secrets in github manifest, got %v", m.Permissions.Secrets)
	}
	if got := host.PluginsWithCapability("source"); !reflect.DeepEqual(got, []string{"github"}) {
		t.Fatalf("PluginsWithCapability(source) = %v, want [github]", got)
	}
	if got := host.PluginsWithCapability("sink"); !reflect.DeepEqual(got, []string{"github"}) {
		t.Fatalf("PluginsWithCapability(sink) = %v, want [github]", got)
	}

	// Verify plugin.health
	health := host.Health(ctx)
	if !health["github"].OK || health["github"].Detail != "ready" {
		t.Fatalf("plugin.health = %+v, want OK=true Detail=ready", health["github"])
	}

	// Verify source.poll over stdio (200 -> 304)
	var poll1 SourcePollResult
	if err := host.Call(ctx, "github", pluginhost.MethodSourcePoll, SourcePollParams{
		Config: PollConfig{TriggerLabel: "factory"},
	}, &poll1); err != nil {
		t.Fatalf("source.poll(1) error = %v", err)
	}
	if poll1.ETag != `W/"v1"` || len(poll1.Events) != 1 || poll1.Events[0].IssueNumber != 9 {
		t.Fatalf("unexpected poll1 result: %+v", poll1)
	}

	var poll2 SourcePollResult
	if err := host.Call(ctx, "github", pluginhost.MethodSourcePoll, SourcePollParams{
		ETag:   poll1.ETag,
		Cursor: poll1.Cursor,
		Config: PollConfig{TriggerLabel: "factory"},
	}, &poll2); err != nil {
		t.Fatalf("source.poll(2) error = %v", err)
	}
	if poll2.ETag != `W/"v1"` || len(poll2.Events) != 0 {
		t.Fatalf("unexpected poll2 result: %+v", poll2)
	}

	// Verify source.create_issue, sink.post_comment, github.open_pr, github.add_label, github.merge_pr over stdio
	var createdIssue CreateIssueResult
	if err := host.Call(ctx, "github", pluginhost.MethodSourceCreateIssue, CreateIssueParams{
		Title: "Child task",
		Body:  "Details",
	}, &createdIssue); err != nil {
		t.Fatalf("source.create_issue error = %v", err)
	}
	if createdIssue.IssueNumber != 12 {
		t.Fatalf("createdIssue.IssueNumber = %d, want 12", createdIssue.IssueNumber)
	}

	var commentRes PostCommentResult
	if err := host.Call(ctx, "github", pluginhost.MethodSinkPostComment, PostCommentParams{
		IssueOrPR: 9,
		Body:      "Working on it",
	}, &commentRes); err != nil {
		t.Fatalf("sink.post_comment error = %v", err)
	}
	if commentRes.CommentID != 888 {
		t.Fatalf("CommentID = %d, want 888", commentRes.CommentID)
	}

	var prRes OpenPRResult
	if err := host.Call(ctx, "github", methodGitHubOpenPR, OpenPRParams{
		Title: "fix: readme",
		Body:  "Closes #9",
		Head:  "factory/issue-9",
		Base:  "main",
	}, &prRes); err != nil {
		t.Fatalf("github.open_pr error = %v", err)
	}
	if prRes.PRNumber != 15 {
		t.Fatalf("PRNumber = %d, want 15", prRes.PRNumber)
	}

	var labelRes AddLabelResult
	if err := host.Call(ctx, "github", methodGitHubAddLabel, AddLabelParams{
		IssueOrPR: 15,
		Labels:    []string{"factory:needs-human"},
	}, &labelRes); err != nil {
		t.Fatalf("github.add_label error = %v", err)
	}
	if !labelRes.OK {
		t.Fatal("github.add_label OK = false")
	}

	var mergeRes MergePRResult
	if err := host.Call(ctx, "github", methodGitHubMergePR, MergePRParams{
		PRNumber:    15,
		MergeMethod: "squash",
	}, &mergeRes); err != nil {
		t.Fatalf("github.merge_pr error = %v", err)
	}
	if !mergeRes.Merged || mergeRes.SHA != "deadbeef" {
		t.Fatalf("unexpected mergeRes: %+v", mergeRes)
	}

	// Verify sink.notify without issue_or_pr succeeds as no-op {ok: true}
	var noopNotify NotifyResult
	if err := host.Call(ctx, "github", pluginhost.MethodSinkNotify, NotifyParams{
		EventType: "run_started",
		RunID:     "run-9",
		Summary:   "Started",
	}, &noopNotify); err != nil {
		t.Fatalf("sink.notify(no issue) error = %v", err)
	}
	if !noopNotify.OK {
		t.Fatal("sink.notify(no issue) OK = false")
	}

	// Verify sink.notify posts formatted comment when issue_or_pr present
	var notifyRes NotifyResult
	if err := host.Call(ctx, "github", pluginhost.MethodSinkNotify, NotifyParams{
		IssueOrPR: 9,
		EventType: "pr_opened",
		RunID:     "run-9",
		Summary:   "Opened PR",
		URL:       "https://github.com/acme/app/pull/10",
	}, &notifyRes); err != nil {
		t.Fatalf("sink.notify error = %v", err)
	}
	if !notifyRes.OK || !commentPosted.Load() {
		t.Fatalf("expected sink.notify OK=true and comment posted, got %+v", notifyRes)
	}

	// Verify error code mappings
	var rpcErr *pluginhost.RPCError
	err := host.Call(ctx, "github", "unknown.method", nil, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != pluginhost.ErrCodeMethodNotFound {
		t.Fatalf("expected RPCError(%d), got %v", pluginhost.ErrCodeMethodNotFound, err)
	}

	err = host.Call(ctx, "github", pluginhost.MethodSourceCreateIssue, CreateIssueParams{Repo: "acme/denied", Title: "x"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != pluginhost.ErrCodePermissionDenied {
		t.Fatalf("expected RPCError(%d) on 401, got %v", pluginhost.ErrCodePermissionDenied, err)
	}

	err = host.Call(ctx, "github", pluginhost.MethodSourceCreateIssue, CreateIssueParams{Repo: "acme/flaky", Title: "x"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != pluginhost.ErrCodeUpstreamTransient {
		t.Fatalf("expected RPCError(%d) on 503, got %v", pluginhost.ErrCodeUpstreamTransient, err)
	}

	err = host.Call(ctx, "github", methodGitHubMergePR, MergePRParams{PRNumber: 15, MergeMethod: "invalid"}, nil)
	if !errors.As(err, &rpcErr) || rpcErr.Code != pluginhost.ErrCodeInvalidParams {
		t.Fatalf("expected RPCError(%d) on invalid merge_method, got %v", pluginhost.ErrCodeInvalidParams, err)
	}

	if err := host.Close(); err != nil {
		t.Fatalf("host.Close() error = %v", err)
	}
	_ = os.Remove(binPath)
}

func TestClient_PollTracksMaxCursorAcrossMultipleWaitingIssues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/owner/repo/issues":
			w.WriteHeader(http.StatusNotModified)
		case "/repos/owner/repo/issues/1/comments":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":         1,
					"body":       "Newer comment on issue 1",
					"created_at": "2026-11-22T02:00:00Z",
					"user":       map[string]any{"login": "alice", "type": "User"},
				},
			})
		case "/repos/owner/repo/issues/2/comments":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":         2,
					"body":       "Older comment on issue 2",
					"created_at": "2026-11-22T01:00:00Z",
					"user":       map[string]any{"login": "bob", "type": "User"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewGitHubClient(srv.URL, "tok", "owner/repo", srv.Client())
	res, err := client.Poll(context.Background(), SourcePollParams{
		ETag:   `W/"e1"`,
		Cursor: "",
		Config: PollConfig{
			WaitingIssues: []int{1, 2},
		},
	})
	if err != nil {
		t.Fatalf("Poll error = %v", err)
	}
	if res.Cursor != "2026-11-22T02:00:00Z" {
		t.Fatalf("Cursor = %q, want %q (max timestamp)", res.Cursor, "2026-11-22T02:00:00Z")
	}
	if len(res.Events) != 2 {
		t.Fatalf("len(Events) = %d, want 2", len(res.Events))
	}
}

func TestClient_PollIgnoresFactoryCommentsAndPostCommentAddsMarker(t *testing.T) {
	var postedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/10/comments":
			var payload map[string]string
			_ = json.NewDecoder(r.Body).Decode(&payload)
			postedBody = payload["body"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9001})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues":
			w.WriteHeader(http.StatusNotModified)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues/10/comments":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":         101,
					"body":       "Factory needs clarification before continuing:\n\n1. Which option?",
					"created_at": "2026-11-27T18:38:00Z",
					"user":       map[string]any{"login": "personal-pat-owner", "type": "User"},
				},
				{
					"id":         102,
					"body":       postedBody,
					"created_at": "2026-11-27T18:39:00Z",
					"user":       map[string]any{"login": "personal-pat-owner", "type": "User"},
				},
				{
					"id":         103,
					"body":       "Option 1 please.",
					"created_at": "2026-11-27T18:40:00Z",
					"user":       map[string]any{"login": "personal-pat-owner", "type": "User"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewGitHubClient(srv.URL, "tok", "owner/repo", srv.Client())
	ctx := context.Background()

	if _, err := client.PostComment(ctx, PostCommentParams{
		IssueOrPR: 10,
		Body:      "Answer from operator:\n\nOption 2",
	}); err != nil {
		t.Fatalf("PostComment error = %v", err)
	}
	if !strings.Contains(postedBody, factoryCommentMarker) {
		t.Fatalf("expected PostComment body to contain %q, got %q", factoryCommentMarker, postedBody)
	}

	res, err := client.Poll(ctx, SourcePollParams{
		ETag: `W/"e1"`,
		Config: PollConfig{
			WaitingIssues: []int{10},
		},
	})
	if err != nil {
		t.Fatalf("Poll error = %v", err)
	}
	if len(res.Events) != 1 {
		t.Fatalf("len(Events) = %d, want 1 (only genuine human reply), got %+v", len(res.Events), res.Events)
	}
	if res.Events[0].CommentID != 103 || res.Events[0].Body != "Option 1 please." {
		t.Fatalf("unexpected human_reply event: %+v", res.Events[0])
	}
}

func TestClient_ListOpenIssuesExcludesPullRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/owner/repo/issues" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("state") != "open" {
			t.Errorf("state query = %q, want open", r.URL.Query().Get("state"))
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"number": 6,
				"title":  "Owner decisions",
				"labels": []map[string]any{{"name": "factory"}},
			},
			{
				"number":       25,
				"title":        "PR: Backend foundation",
				"pull_request": map[string]any{"url": "https://api.github.com/repos/owner/repo/pulls/25"},
			},
			{
				"number": 8,
				"title":  "Checkout flow",
				"labels": []map[string]any{},
			},
		})
	}))
	defer srv.Close()

	client := NewGitHubClient(srv.URL, "tok", "owner/repo", srv.Client())
	res, err := client.ListOpenIssues(context.Background(), ListIssuesParams{Limit: 20})
	if err != nil {
		t.Fatalf("ListOpenIssues error = %v", err)
	}
	if len(res.Issues) != 2 {
		t.Fatalf("len(Issues) = %d, want 2 (PR excluded), got %+v", len(res.Issues), res.Issues)
	}
	if res.Issues[0].Number != 6 || res.Issues[1].Number != 8 {
		t.Fatalf("unexpected issues: %+v", res.Issues)
	}
}
