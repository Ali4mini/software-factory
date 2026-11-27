package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Ali4mini/software-factory/internal/ghauth"
)

const (
	defaultGitHubAPIURL = "https://api.github.com"
	githubAPIVersion    = "2022-11-28"
	userAgent           = "software-factory-plugin-github/0.1.0"
	maxErrorBodyBytes   = 64 * 1024
)

// ValidationError indicates invalid or missing caller parameters.
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string {
	return e.Message
}

// GitHubAPIError represents a non-2xx/304 response from the GitHub REST API.
type GitHubAPIError struct {
	StatusCode int
	Message    string
	Body       string
}

func (e *GitHubAPIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("github api error (%d): %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("github api error (%d): %s", e.StatusCode, e.Body)
}

// PollConfig configures GitHub issue and waiting-human comment polling.
type PollConfig struct {
	Repo          string `json:"repo"`
	TriggerLabel  string `json:"trigger_label"`
	WaitingLabel  string `json:"waiting_label"`
	WaitingIssues []int  `json:"waiting_issues"`
	BotLogin      string `json:"bot_login,omitempty"`
}

// SourcePollParams is the request payload for source.poll.
type SourcePollParams struct {
	ETag   string     `json:"etag"`
	Cursor string     `json:"cursor"`
	Config PollConfig `json:"config"`
}

// SourceEvent describes a polled GitHub issue trigger or human reply comment.
type SourceEvent struct {
	Type        string   `json:"type"`
	IssueNumber int      `json:"issue_number"`
	Title       string   `json:"title,omitempty"`
	Body        string   `json:"body,omitempty"`
	URL         string   `json:"url,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	Author      string   `json:"author,omitempty"`
	CommentID   int64    `json:"comment_id,omitempty"`
	CreatedAt   string   `json:"created_at,omitempty"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
}

// SourcePollResult is the response payload for source.poll.
type SourcePollResult struct {
	ETag   string        `json:"etag"`
	Cursor string        `json:"cursor"`
	Events []SourceEvent `json:"events"`
}

// CreateIssueParams is the request payload for source.create_issue.
type CreateIssueParams struct {
	Repo        string   `json:"repo,omitempty"`
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	Labels      []string `json:"labels,omitempty"`
	ParentIssue int      `json:"parent_issue,omitempty"`
}

// CreateIssueResult is the response payload for source.create_issue.
type CreateIssueResult struct {
	IssueNumber int    `json:"issue_number"`
	URL         string `json:"url"`
}

// ListIssuesParams is the request payload for source.list_issues.
type ListIssuesParams struct {
	Repo  string `json:"repo,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// OpenIssueSummary describes a single open issue returned by source.list_issues.
type OpenIssueSummary struct {
	Number int      `json:"number"`
	Title  string   `json:"title"`
	Labels []string `json:"labels,omitempty"`
}

// ListIssuesResult is the response payload for source.list_issues.
type ListIssuesResult struct {
	Issues []OpenIssueSummary `json:"issues"`
}

// PostCommentParams is the request payload for sink.post_comment.
type PostCommentParams struct {
	Repo      string `json:"repo,omitempty"`
	IssueOrPR int    `json:"issue_or_pr"`
	Body      string `json:"body"`
}

// PostCommentResult is the response payload for sink.post_comment.
type PostCommentResult struct {
	CommentID int64 `json:"comment_id"`
}

// NotifyParams is the request payload for sink.notify.
type NotifyParams struct {
	Repo      string `json:"repo,omitempty"`
	IssueOrPR int    `json:"issue_or_pr,omitempty"`
	EventType string `json:"event_type"`
	RunID     string `json:"run_id"`
	Summary   string `json:"summary"`
	URL       string `json:"url,omitempty"`
}

// NotifyResult is the response payload for sink.notify.
type NotifyResult struct {
	OK        bool  `json:"ok"`
	CommentID int64 `json:"comment_id,omitempty"`
}

// OpenPRParams is the request payload for github.open_pr.
type OpenPRParams struct {
	Repo  string `json:"repo,omitempty"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	Draft bool   `json:"draft"`
}

// OpenPRResult is the response payload for github.open_pr.
type OpenPRResult struct {
	PRNumber int    `json:"pr_number"`
	URL      string `json:"url"`
}

// MergePRParams is the request payload for github.merge_pr.
type MergePRParams struct {
	Repo        string `json:"repo,omitempty"`
	PRNumber    int    `json:"pr_number"`
	MergeMethod string `json:"merge_method,omitempty"`
	CommitTitle string `json:"commit_title,omitempty"`
}

// MergePRResult is the response payload for github.merge_pr.
type MergePRResult struct {
	Merged bool   `json:"merged"`
	SHA    string `json:"sha"`
}

// AddLabelParams is the request payload for github.add_label.
type AddLabelParams struct {
	Repo      string   `json:"repo,omitempty"`
	IssueOrPR int      `json:"issue_or_pr"`
	Labels    []string `json:"labels"`
}

// AddLabelResult is the response payload for github.add_label.
type AddLabelResult struct {
	OK bool `json:"ok"`
}

// GitHubClient interacts with the GitHub REST API v3.
type GitHubClient struct {
	BaseURL    string
	Token      string
	Repo       string
	BotLogin   string
	HTTPClient *http.Client
}

// NewGitHubClient constructs a GitHubClient with defaults applied.
func NewGitHubClient(baseURL, token, repo string, httpClient *http.Client) *GitHubClient {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = defaultGitHubAPIURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &GitHubClient{
		BaseURL:    baseURL,
		Token:      strings.TrimSpace(token),
		Repo:       strings.TrimSpace(repo),
		BotLogin:   strings.TrimSpace(os.Getenv("FACTORY_GITHUB_BOT_LOGIN")),
		HTTPClient: httpClient,
	}
}

// NewGitHubClientFromEnv builds a GitHubClient from FACTORY_GITHUB_* environment variables.
func NewGitHubClientFromEnv() *GitHubClient {
	return NewGitHubClient(
		os.Getenv("FACTORY_GITHUB_API_URL"),
		ghauth.ResolveToken(),
		os.Getenv("FACTORY_GITHUB_REPO"),
		nil,
	)
}

func (c *GitHubClient) resolveRepo(override string) (owner, repo string, err error) {
	full := strings.TrimSpace(override)
	if full == "" {
		full = strings.TrimSpace(c.Repo)
	}
	if full == "" {
		return "", "", &ValidationError{Message: "repository is required (config.repo or FACTORY_GITHUB_REPO)"}
	}
	parts := strings.Split(full, "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", "", &ValidationError{Message: fmt.Sprintf("invalid repository %q: expected owner/repo", full)}
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), nil
}

func (c *GitHubClient) newRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request body: %w", err)
		}
		reader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", userAgent)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (c *GitHubClient) doJSON(req *http.Request, out any) (int, http.Header, error) {
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return resp.StatusCode, resp.Header, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return resp.StatusCode, resp.Header, fmt.Errorf("read github response: %w", err)
	}

	if resp.StatusCode >= 400 {
		var apiMsg struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &apiMsg)
		snippet := string(raw)
		if len(snippet) > maxErrorBodyBytes {
			snippet = snippet[:maxErrorBodyBytes]
		}
		return resp.StatusCode, resp.Header, &GitHubAPIError{
			StatusCode: resp.StatusCode,
			Message:    apiMsg.Message,
			Body:       strings.TrimSpace(snippet),
		}
	}

	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, resp.Header, fmt.Errorf("decode github response: %w", err)
		}
	}
	return resp.StatusCode, resp.Header, nil
}

type ghUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type ghLabel struct {
	Name string `json:"name"`
}

type ghIssue struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	CreatedAt   string    `json:"created_at"`
	UpdatedAt   string    `json:"updated_at"`
	User        ghUser    `json:"user"`
	Labels      []ghLabel `json:"labels"`
	PullRequest *struct {
		URL string `json:"url"`
	} `json:"pull_request,omitempty"`
}

type ghComment struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	HTMLURL   string `json:"html_url"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	User      ghUser `json:"user"`
}

// Poll checks for trigger-labeled open issues using conditional ETag polling
// and fetches new non-bot human reply comments on any waiting_issues.
func (c *GitHubClient) Poll(ctx context.Context, params SourcePollParams) (SourcePollResult, error) {
	owner, repo, err := c.resolveRepo(params.Config.Repo)
	if err != nil {
		return SourcePollResult{}, err
	}

	triggerLabel := strings.TrimSpace(params.Config.TriggerLabel)
	if triggerLabel == "" {
		triggerLabel = "factory"
	}

	q := url.Values{}
	q.Set("state", "open")
	q.Set("labels", triggerLabel)
	q.Set("sort", "updated")
	q.Set("direction", "desc")
	q.Set("per_page", "100")

	issuesPath := fmt.Sprintf("/repos/%s/%s/issues?%s", url.PathEscape(owner), url.PathEscape(repo), q.Encode())
	req, err := c.newRequest(ctx, http.MethodGet, issuesPath, nil)
	if err != nil {
		return SourcePollResult{}, err
	}
	if params.ETag != "" {
		req.Header.Set("If-None-Match", params.ETag)
	}

	var issues []ghIssue
	status, hdr, err := c.doJSON(req, &issues)
	if err != nil {
		return SourcePollResult{}, err
	}

	nextETag := params.ETag
	if etag := strings.TrimSpace(hdr.Get("ETag")); etag != "" {
		nextETag = etag
	}

	events := make([]SourceEvent, 0)
	if status != http.StatusNotModified {
		for _, it := range issues {
			if it.PullRequest != nil {
				continue
			}
			labels := make([]string, 0, len(it.Labels))
			for _, l := range it.Labels {
				if l.Name != "" {
					labels = append(labels, l.Name)
				}
			}
			events = append(events, SourceEvent{
				Type:        "issue_labeled",
				IssueNumber: it.Number,
				Title:       it.Title,
				Body:        it.Body,
				URL:         it.HTMLURL,
				Labels:      labels,
				Author:      it.User.Login,
				CreatedAt:   it.CreatedAt,
				UpdatedAt:   it.UpdatedAt,
			})
		}
	}

	nextCursor := params.Cursor
	var cursorTime time.Time
	hasCursor := false
	if strings.TrimSpace(params.Cursor) != "" {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(params.Cursor)); parseErr == nil {
			cursorTime = parsed
			hasCursor = true
		}
	}
	maxCommentTime := cursorTime

	botLogin := strings.TrimSpace(params.Config.BotLogin)
	if botLogin == "" {
		botLogin = c.BotLogin
	}

	for _, issueNum := range params.Config.WaitingIssues {
		if issueNum <= 0 {
			continue
		}
		cq := url.Values{}
		cq.Set("per_page", "100")
		if hasCursor {
			cq.Set("since", cursorTime.UTC().Format(time.RFC3339))
		}
		commentsPath := fmt.Sprintf("/repos/%s/%s/issues/%d/comments?%s",
			url.PathEscape(owner), url.PathEscape(repo), issueNum, cq.Encode())

		cReq, err := c.newRequest(ctx, http.MethodGet, commentsPath, nil)
		if err != nil {
			return SourcePollResult{}, err
		}

		var comments []ghComment
		if _, _, err := c.doJSON(cReq, &comments); err != nil {
			return SourcePollResult{}, err
		}

		for _, cm := range comments {
			if isBotUser(cm.User, botLogin) || isFactoryComment(cm.Body) {
				continue
			}

			tsRaw := cm.CreatedAt
			if tsRaw == "" {
				tsRaw = cm.UpdatedAt
			}
			var commentTime time.Time
			hasCommentTime := false
			if tsRaw != "" {
				if parsed, parseErr := time.Parse(time.RFC3339Nano, tsRaw); parseErr == nil {
					commentTime = parsed
					hasCommentTime = true
				}
			}

			if hasCursor && hasCommentTime && !commentTime.After(cursorTime) {
				continue
			}

			if hasCommentTime && (maxCommentTime.IsZero() || commentTime.After(maxCommentTime)) {
				maxCommentTime = commentTime
				nextCursor = tsRaw
			}

			events = append(events, SourceEvent{
				Type:        "human_reply",
				IssueNumber: issueNum,
				Body:        cm.Body,
				URL:         cm.HTMLURL,
				Author:      cm.User.Login,
				CommentID:   cm.ID,
				CreatedAt:   cm.CreatedAt,
				UpdatedAt:   cm.UpdatedAt,
			})
		}
	}

	return SourcePollResult{
		ETag:   nextETag,
		Cursor: nextCursor,
		Events: events,
	}, nil
}

const factoryCommentMarker = "<!-- software-factory:bot -->"

func isFactoryComment(body string) bool {
	if strings.Contains(body, factoryCommentMarker) {
		return true
	}
	trimmed := strings.TrimSpace(body)
	return strings.HasPrefix(trimmed, "Factory needs clarification before continuing:")
}

func isBotUser(u ghUser, configuredBotLogin string) bool {
	if strings.EqualFold(u.Type, "Bot") {
		return true
	}
	login := strings.ToLower(strings.TrimSpace(u.Login))
	if strings.HasSuffix(login, "[bot]") {
		return true
	}
	if configuredBotLogin != "" && strings.EqualFold(login, strings.TrimSpace(configuredBotLogin)) {
		return true
	}
	return false
}

// CreateIssue creates a new GitHub issue with optional labels and parent issue reference.
func (c *GitHubClient) CreateIssue(ctx context.Context, params CreateIssueParams) (CreateIssueResult, error) {
	owner, repo, err := c.resolveRepo(params.Repo)
	if err != nil {
		return CreateIssueResult{}, err
	}
	if strings.TrimSpace(params.Title) == "" {
		return CreateIssueResult{}, &ValidationError{Message: "title is required"}
	}

	body := params.Body
	if params.ParentIssue > 0 {
		ref := "#" + strconv.Itoa(params.ParentIssue)
		if !strings.Contains(body, ref) {
			if strings.TrimSpace(body) == "" {
				body = "Parent issue: " + ref
			} else {
				body = strings.TrimRight(body, "\n") + "\n\nParent issue: " + ref
			}
		}
	}

	payload := map[string]any{
		"title": params.Title,
		"body":  body,
	}
	if len(params.Labels) > 0 {
		payload["labels"] = params.Labels
	}

	path := fmt.Sprintf("/repos/%s/%s/issues", url.PathEscape(owner), url.PathEscape(repo))
	req, err := c.newRequest(ctx, http.MethodPost, path, payload)
	if err != nil {
		return CreateIssueResult{}, err
	}

	var out struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if _, _, err := c.doJSON(req, &out); err != nil {
		return CreateIssueResult{}, err
	}

	return CreateIssueResult{
		IssueNumber: out.Number,
		URL:         out.HTMLURL,
	}, nil
}

// ListOpenIssues returns a compact list of open issues (excluding pull requests)
// for a repository so the planner can recognize tracking issues and avoid duplicates.
func (c *GitHubClient) ListOpenIssues(ctx context.Context, params ListIssuesParams) (ListIssuesResult, error) {
	owner, repo, err := c.resolveRepo(params.Repo)
	if err != nil {
		return ListIssuesResult{}, err
	}
	limit := params.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}

	q := url.Values{}
	q.Set("state", "open")
	q.Set("per_page", strconv.Itoa(limit))
	q.Set("sort", "updated")
	q.Set("direction", "desc")

	path := fmt.Sprintf("/repos/%s/%s/issues?%s", url.PathEscape(owner), url.PathEscape(repo), q.Encode())
	req, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return ListIssuesResult{}, err
	}

	var items []ghIssue
	if _, _, err := c.doJSON(req, &items); err != nil {
		return ListIssuesResult{}, err
	}

	issues := make([]OpenIssueSummary, 0, len(items))
	for _, it := range items {
		if it.PullRequest != nil {
			continue
		}
		labels := make([]string, 0, len(it.Labels))
		for _, l := range it.Labels {
			if l.Name != "" {
				labels = append(labels, l.Name)
			}
		}
		issues = append(issues, OpenIssueSummary{
			Number: it.Number,
			Title:  it.Title,
			Labels: labels,
		})
	}
	return ListIssuesResult{Issues: issues}, nil
}

// PostComment posts a comment on an issue or pull request.
func (c *GitHubClient) PostComment(ctx context.Context, params PostCommentParams) (PostCommentResult, error) {
	owner, repo, err := c.resolveRepo(params.Repo)
	if err != nil {
		return PostCommentResult{}, err
	}
	if params.IssueOrPR <= 0 {
		return PostCommentResult{}, &ValidationError{Message: "issue_or_pr must be positive"}
	}
	if strings.TrimSpace(params.Body) == "" {
		return PostCommentResult{}, &ValidationError{Message: "comment body is required"}
	}

	body := params.Body
	if !strings.Contains(body, factoryCommentMarker) {
		body = strings.TrimRight(body, "\n") + "\n\n" + factoryCommentMarker
	}

	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", url.PathEscape(owner), url.PathEscape(repo), params.IssueOrPR)
	req, err := c.newRequest(ctx, http.MethodPost, path, map[string]any{
		"body": body,
	})
	if err != nil {
		return PostCommentResult{}, err
	}

	var out struct {
		ID int64 `json:"id"`
	}
	if _, _, err := c.doJSON(req, &out); err != nil {
		return PostCommentResult{}, err
	}

	return PostCommentResult{CommentID: out.ID}, nil
}

// Notify posts a formatted notification comment if issue_or_pr is specified.
func (c *GitHubClient) Notify(ctx context.Context, params NotifyParams) (NotifyResult, error) {
	if params.IssueOrPR <= 0 {
		return NotifyResult{OK: true}, nil
	}

	var b strings.Builder
	title := strings.TrimSpace(params.EventType)
	if title == "" {
		title = "status_update"
	}
	fmt.Fprintf(&b, "**Factory notification (`%s`)**\n", title)
	if params.RunID != "" {
		fmt.Fprintf(&b, "- Run: `%s`\n", params.RunID)
	}
	if params.Summary != "" {
		fmt.Fprintf(&b, "- Summary: %s\n", params.Summary)
	}
	if params.URL != "" {
		fmt.Fprintf(&b, "- URL: %s\n", params.URL)
	}

	res, err := c.PostComment(ctx, PostCommentParams{
		Repo:      params.Repo,
		IssueOrPR: params.IssueOrPR,
		Body:      b.String(),
	})
	if err != nil {
		return NotifyResult{}, err
	}
	return NotifyResult{
		OK:        true,
		CommentID: res.CommentID,
	}, nil
}

// OpenPR opens a new pull request or updates an existing open pull request for the same head branch.
func (c *GitHubClient) OpenPR(ctx context.Context, params OpenPRParams) (OpenPRResult, error) {
	owner, repo, err := c.resolveRepo(params.Repo)
	if err != nil {
		return OpenPRResult{}, err
	}
	if strings.TrimSpace(params.Title) == "" {
		return OpenPRResult{}, &ValidationError{Message: "title is required"}
	}
	if strings.TrimSpace(params.Head) == "" {
		return OpenPRResult{}, &ValidationError{Message: "head branch is required"}
	}
	if strings.TrimSpace(params.Base) == "" {
		return OpenPRResult{}, &ValidationError{Message: "base branch is required"}
	}

	headFilter := params.Head
	if !strings.Contains(headFilter, ":") {
		headFilter = owner + ":" + headFilter
	}
	q := url.Values{}
	q.Set("state", "open")
	q.Set("head", headFilter)
	q.Set("base", params.Base)

	listPath := fmt.Sprintf("/repos/%s/%s/pulls?%s", url.PathEscape(owner), url.PathEscape(repo), q.Encode())
	listReq, err := c.newRequest(ctx, http.MethodGet, listPath, nil)
	if err != nil {
		return OpenPRResult{}, err
	}

	var existing []struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	_, _, listErr := c.doJSON(listReq, &existing)
	if listErr == nil && len(existing) > 0 {
		patchPath := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), existing[0].Number)
		patchReq, err := c.newRequest(ctx, http.MethodPatch, patchPath, map[string]any{
			"title": params.Title,
			"body":  params.Body,
			"base":  params.Base,
		})
		if err != nil {
			return OpenPRResult{}, err
		}
		var updated struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
		}
		if _, _, err := c.doJSON(patchReq, &updated); err != nil {
			return OpenPRResult{}, err
		}
		return OpenPRResult{
			PRNumber: updated.Number,
			URL:      updated.HTMLURL,
		}, nil
	} else if listErr != nil {
		var apiErr *GitHubAPIError
		if !errors.As(listErr, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
			return OpenPRResult{}, listErr
		}
	}

	createPath := fmt.Sprintf("/repos/%s/%s/pulls", url.PathEscape(owner), url.PathEscape(repo))
	createReq, err := c.newRequest(ctx, http.MethodPost, createPath, map[string]any{
		"title": params.Title,
		"body":  params.Body,
		"head":  params.Head,
		"base":  params.Base,
		"draft": params.Draft,
	})
	if err != nil {
		return OpenPRResult{}, err
	}

	var created struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if _, _, err := c.doJSON(createReq, &created); err != nil {
		return OpenPRResult{}, err
	}

	return OpenPRResult{
		PRNumber: created.Number,
		URL:      created.HTMLURL,
	}, nil
}

// MergePR merges a pull request using squash, merge, or rebase.
func (c *GitHubClient) MergePR(ctx context.Context, params MergePRParams) (MergePRResult, error) {
	owner, repo, err := c.resolveRepo(params.Repo)
	if err != nil {
		return MergePRResult{}, err
	}
	if params.PRNumber <= 0 {
		return MergePRResult{}, &ValidationError{Message: "pr_number must be positive"}
	}

	method := strings.ToLower(strings.TrimSpace(params.MergeMethod))
	if method == "" {
		method = "squash"
	}
	switch method {
	case "squash", "merge", "rebase":
	default:
		return MergePRResult{}, &ValidationError{Message: fmt.Sprintf("invalid merge_method %q: expected squash, merge, or rebase", params.MergeMethod)}
	}

	payload := map[string]any{
		"merge_method": method,
	}
	if strings.TrimSpace(params.CommitTitle) != "" {
		payload["commit_title"] = params.CommitTitle
	}

	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/merge", url.PathEscape(owner), url.PathEscape(repo), params.PRNumber)
	req, err := c.newRequest(ctx, http.MethodPut, path, payload)
	if err != nil {
		return MergePRResult{}, err
	}

	var out struct {
		Merged bool   `json:"merged"`
		SHA    string `json:"sha"`
	}
	if _, _, err := c.doJSON(req, &out); err != nil {
		return MergePRResult{}, err
	}

	return MergePRResult{
		Merged: out.Merged,
		SHA:    out.SHA,
	}, nil
}

// AddLabel adds labels to a GitHub issue or pull request.
func (c *GitHubClient) AddLabel(ctx context.Context, params AddLabelParams) (AddLabelResult, error) {
	owner, repo, err := c.resolveRepo(params.Repo)
	if err != nil {
		return AddLabelResult{}, err
	}
	if params.IssueOrPR <= 0 {
		return AddLabelResult{}, &ValidationError{Message: "issue_or_pr must be positive"}
	}
	if len(params.Labels) == 0 {
		return AddLabelResult{}, &ValidationError{Message: "at least one label is required"}
	}

	path := fmt.Sprintf("/repos/%s/%s/issues/%d/labels", url.PathEscape(owner), url.PathEscape(repo), params.IssueOrPR)
	req, err := c.newRequest(ctx, http.MethodPost, path, map[string]any{
		"labels": params.Labels,
	})
	if err != nil {
		return AddLabelResult{}, err
	}

	if _, _, err := c.doJSON(req, nil); err != nil {
		return AddLabelResult{}, err
	}

	return AddLabelResult{OK: true}, nil
}
