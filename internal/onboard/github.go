package onboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultGitHubAPIURL is the default GitHub REST API base URL.
	DefaultGitHubAPIURL = "https://api.github.com"

	githubAPIVersion = "2022-11-28"
	onboardUserAgent = "software-factory-onboard/0.1.0"
	maxAPIErrorBytes = 64 * 1024
)

// RequiredLabelSpec defines a repository label that the factory requires.
type RequiredLabelSpec struct {
	Name        string
	Color       string
	Description string
}

// RequiredLabels returns the three repository labels required by software-factory.
func RequiredLabels() []RequiredLabelSpec {
	return []RequiredLabelSpec{
		{
			Name:        "factory",
			Color:       "0e8a16",
			Description: "Trigger autonomous software factory run",
		},
		{
			Name:        "factory:waiting-human",
			Color:       "fbca04",
			Description: "Factory run is waiting for human input",
		},
		{
			Name:        "factory:needs-human",
			Color:       "d93f0b",
			Description: "Factory run requires human review or intervention",
		},
	}
}

// RepoPermissions holds the repository permission flags returned by GET /repos/{owner}/{repo}.
type RepoPermissions struct {
	Pull     bool `json:"pull"`
	Triage   bool `json:"triage"`
	Push     bool `json:"push"`
	Maintain bool `json:"maintain"`
	Admin    bool `json:"admin"`
}

// RepoInfo describes repository metadata returned by GET /repos/{owner}/{repo}.
type RepoInfo struct {
	FullName      string          `json:"full_name"`
	DefaultBranch string          `json:"default_branch"`
	Private       bool            `json:"private"`
	Permissions   RepoPermissions `json:"permissions"`
}

// ContentEntry represents a file or directory in GET /repos/{owner}/{repo}/contents.
type ContentEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"`
}

// LabelSyncResult reports the outcome of idempotently ensuring the required labels.
type LabelSyncResult struct {
	Created  []string
	Existing []string
	// IssuesWriteVerified is true if a POST /labels call succeeded or returned 422 already_exists.
	IssuesWriteVerified bool
	// IssuesWriteForbidden is true if POST /labels returned 403 Forbidden.
	IssuesWriteForbidden bool
}

// PermissionVerification reports the outcome of verifying fine-grained token permissions on a repo.
type PermissionVerification struct {
	OK      bool
	Missing []string
	Detail  string
}

// BranchProtectionResult reports the outcome of checking or enabling branch protection.
type BranchProtectionResult struct {
	Enabled         bool
	AlreadyEnabled  bool
	Detail          string
}

// GitHubClient performs GitHub REST API calls needed by `factory onboard`.
type GitHubClient struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

// NewGitHubClient constructs a GitHubClient with sensible defaults.
func NewGitHubClient(baseURL, token string, httpClient *http.Client) *GitHubClient {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u == "" {
		u = DefaultGitHubAPIURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &GitHubClient{
		BaseURL:    u,
		Token:      strings.TrimSpace(token),
		HTTPClient: httpClient,
	}
}

// GetRepo queries GET /repos/{owner}/{repo} for default_branch and permissions.
func (c *GitHubClient) GetRepo(ctx context.Context, owner, repo string) (RepoInfo, int, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
	status, body, _, err := c.do(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return RepoInfo{}, 0, err
	}
	if status != http.StatusOK {
		return RepoInfo{}, status, fmt.Errorf("GET /repos/%s/%s returned HTTP %d: %s", owner, repo, status, extractGitHubMessage(body))
	}
	var info RepoInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return RepoInfo{}, status, fmt.Errorf("decode repository response: %w", err)
	}
	return info, status, nil
}

// ListRootContents queries GET /repos/{owner}/{repo}/contents to inspect root files for template detection.
// An empty repository (HTTP 404) returns an empty slice without error.
func (c *GitHubClient) ListRootContents(ctx context.Context, owner, repo, ref string) ([]ContentEntry, int, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s/contents", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
	if strings.TrimSpace(ref) != "" {
		endpoint += "?ref=" + url.QueryEscape(strings.TrimSpace(ref))
	}
	status, body, _, err := c.do(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	if status == http.StatusNotFound {
		return nil, status, nil
	}
	if status != http.StatusOK {
		return nil, status, fmt.Errorf("GET /repos/%s/%s/contents returned HTTP %d: %s", owner, repo, status, extractGitHubMessage(body))
	}
	var entries []ContentEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, status, fmt.Errorf("decode repository contents: %w", err)
	}
	return entries, status, nil
}

// EnsureLabels creates the three required factory labels idempotently.
// Pre-existing labels or HTTP 422 already_exists responses are treated as success.
func (c *GitHubClient) EnsureLabels(ctx context.Context, owner, repo string) (LabelSyncResult, error) {
	var res LabelSyncResult

	existingSet := make(map[string]bool)
	listURL := fmt.Sprintf("%s/repos/%s/%s/labels?per_page=100", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
	status, body, _, err := c.do(ctx, http.MethodGet, listURL, nil)
	if err != nil {
		return res, fmt.Errorf("list labels: %w", err)
	}
	if status == http.StatusOK {
		var existing []struct {
			Name string `json:"name"`
		}
		if decErr := json.Unmarshal(body, &existing); decErr == nil {
			for _, lbl := range existing {
				existingSet[strings.ToLower(strings.TrimSpace(lbl.Name))] = true
			}
		}
	} else if status == http.StatusForbidden || status == http.StatusUnauthorized {
		return res, fmt.Errorf("list labels returned HTTP %d: %s", status, extractGitHubMessage(body))
	}

	createURL := fmt.Sprintf("%s/repos/%s/%s/labels", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
	for _, spec := range RequiredLabels() {
		if existingSet[strings.ToLower(spec.Name)] {
			res.Existing = append(res.Existing, spec.Name)
			continue
		}
		payload := map[string]string{
			"name":        spec.Name,
			"color":       spec.Color,
			"description": spec.Description,
		}
		postStatus, postBody, _, postErr := c.do(ctx, http.MethodPost, createURL, payload)
		if postErr != nil {
			return res, fmt.Errorf("create label %q: %w", spec.Name, postErr)
		}
		switch postStatus {
		case http.StatusCreated, http.StatusOK:
			res.Created = append(res.Created, spec.Name)
			res.IssuesWriteVerified = true
		case http.StatusUnprocessableEntity:
			if isAlreadyExistsError(postBody) {
				res.Existing = append(res.Existing, spec.Name)
				res.IssuesWriteVerified = true
				continue
			}
			return res, fmt.Errorf("create label %q returned HTTP 422: %s", spec.Name, extractGitHubMessage(postBody))
		case http.StatusForbidden:
			res.IssuesWriteForbidden = true
			return res, fmt.Errorf("create label %q returned HTTP 403 (missing issues:write permission): %s", spec.Name, extractGitHubMessage(postBody))
		default:
			return res, fmt.Errorf("create label %q returned HTTP %d: %s", spec.Name, postStatus, extractGitHubMessage(postBody))
		}
	}

	return res, nil
}

// VerifyTokenPermissions verifies that the token has contents (read+write), issues (read+write),
// pull-requests (read+write), and metadata (read) access on owner/repo, reporting specifically
// which permissions are missing.
func (c *GitHubClient) VerifyTokenPermissions(ctx context.Context, owner, repo string, knownIssuesWrite bool) PermissionVerification {
	if strings.TrimSpace(c.Token) == "" {
		return PermissionVerification{
			OK:      false,
			Missing: []string{"token"},
			Detail:  "GitHub token is missing",
		}
	}

	var missing []string
	addMissing := func(perm string) {
		for _, m := range missing {
			if m == perm {
				return
			}
		}
		missing = append(missing, perm)
	}

	// 1. Repository metadata + contents pull/push permissions.
	repoInfo, repoStatus, repoErr := c.GetRepo(ctx, owner, repo)
	if repoErr != nil {
		switch repoStatus {
		case http.StatusUnauthorized:
			return PermissionVerification{
				OK:      false,
				Missing: []string{"authentication"},
				Detail:  "GitHub token was rejected (HTTP 401 Unauthorized): check that the token is valid and not expired",
			}
		case http.StatusForbidden, http.StatusNotFound:
			addMissing("metadata:read")
			return PermissionVerification{
				OK:      false,
				Missing: missing,
				Detail:  fmt.Sprintf("token lacks repository access on %s/%s (missing: %s)", owner, repo, strings.Join(missing, ", ")),
			}
		default:
			return PermissionVerification{
				OK:      false,
				Missing: []string{"metadata:read"},
				Detail:  fmt.Sprintf("failed to verify token against %s/%s: %v", owner, repo, repoErr),
			}
		}
	}

	if !repoInfo.Permissions.Pull {
		addMissing("contents:read")
	}
	if !repoInfo.Permissions.Push {
		addMissing("contents:write")
	}

	// 2. Contents read probe.
	contentsURL := fmt.Sprintf("%s/repos/%s/%s/contents", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
	if status, _, _, err := c.do(ctx, http.MethodGet, contentsURL, nil); err != nil {
		addMissing("contents:read (probe failed)")
	} else if status == http.StatusForbidden || status == http.StatusUnauthorized {
		addMissing("contents:read")
	} else if status != http.StatusOK && status != http.StatusNotFound {
		addMissing(fmt.Sprintf("contents:read (HTTP %d)", status))
	}

	// 3. Contents write probe (non-destructive: POST empty body {} to /git/blobs returns 422 when authorized,
	// 409 on an empty repository when authorized, and 403/401 when missing contents:write).
	blobsURL := fmt.Sprintf("%s/repos/%s/%s/git/blobs", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
	if status, _, _, err := c.do(ctx, http.MethodPost, blobsURL, map[string]any{}); err != nil {
		addMissing("contents:write (probe failed)")
	} else if status == http.StatusForbidden || status == http.StatusUnauthorized {
		addMissing("contents:write")
	} else if status != http.StatusUnprocessableEntity && status != http.StatusConflict && status != http.StatusOK && status != http.StatusCreated {
		addMissing(fmt.Sprintf("contents:write (HTTP %d)", status))
	}

	// 4. Issues read probe.
	issuesURL := fmt.Sprintf("%s/repos/%s/%s/issues?per_page=1&state=all", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
	if status, _, _, err := c.do(ctx, http.MethodGet, issuesURL, nil); err != nil {
		addMissing("issues:read (probe failed)")
	} else if status == http.StatusForbidden || status == http.StatusUnauthorized {
		addMissing("issues:read")
	} else if status != http.StatusOK {
		addMissing(fmt.Sprintf("issues:read (HTTP %d)", status))
	}

	// 5. Issues write probe (non-destructive: POST empty body {} to /labels always returns 422 Validation Failed
	// when authorized and never creates a label; returns 403/401 when missing issues:write).
	if !knownIssuesWrite {
		labelsURL := fmt.Sprintf("%s/repos/%s/%s/labels", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
		if status, _, _, err := c.do(ctx, http.MethodPost, labelsURL, map[string]any{}); err != nil {
			addMissing("issues:write (probe failed)")
		} else if status == http.StatusForbidden || status == http.StatusUnauthorized {
			addMissing("issues:write")
		} else if status != http.StatusUnprocessableEntity && status != http.StatusOK && status != http.StatusCreated {
			addMissing(fmt.Sprintf("issues:write (HTTP %d)", status))
		}
	}

	// 6. Pull requests read probe.
	pullsURL := fmt.Sprintf("%s/repos/%s/%s/pulls?per_page=1&state=all", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
	if status, _, _, err := c.do(ctx, http.MethodGet, pullsURL, nil); err != nil {
		addMissing("pull-requests:read (probe failed)")
	} else if status == http.StatusForbidden || status == http.StatusUnauthorized {
		addMissing("pull-requests:read")
	} else if status != http.StatusOK {
		addMissing(fmt.Sprintf("pull-requests:read (HTTP %d)", status))
	}

	// 7. Pull requests write probe (non-destructive: POST empty body {} returns 422 Validation Failed
	// when authorized, 403/401 when missing pull-requests:write).
	pullsPostURL := fmt.Sprintf("%s/repos/%s/%s/pulls", c.BaseURL, url.PathEscape(owner), url.PathEscape(repo))
	if status, _, _, err := c.do(ctx, http.MethodPost, pullsPostURL, map[string]any{}); err != nil {
		addMissing("pull-requests:write (probe failed)")
	} else if status == http.StatusForbidden || status == http.StatusUnauthorized {
		addMissing("pull-requests:write")
	} else if status != http.StatusUnprocessableEntity && status != http.StatusOK && status != http.StatusCreated {
		addMissing(fmt.Sprintf("pull-requests:write (HTTP %d)", status))
	}

	if len(missing) > 0 {
		return PermissionVerification{
			OK:      false,
			Missing: missing,
			Detail:  fmt.Sprintf("token is missing required permission(s) on %s/%s: %s", owner, repo, strings.Join(missing, ", ")),
		}
	}

	return PermissionVerification{
		OK:     true,
		Detail: fmt.Sprintf("token verified on %s/%s (contents:read+write, issues:read+write, pull-requests:read+write, metadata:read)", owner, repo),
	}
}

// EnableBranchProtection enables baseline branch protection on branch idempotently.
// If protection is already enabled, it preserves the existing rules without modifying them.
func (c *GitHubClient) EnableBranchProtection(ctx context.Context, owner, repo, branch string) (BranchProtectionResult, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s/branches/%s/protection",
		c.BaseURL, url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(branch))

	getStatus, _, _, err := c.do(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return BranchProtectionResult{}, fmt.Errorf("check branch protection on %s:%s: %w", owner+"/"+repo, branch, err)
	}
	if getStatus == http.StatusOK {
		return BranchProtectionResult{
			Enabled:        true,
			AlreadyEnabled: true,
			Detail:         fmt.Sprintf("branch protection already enabled on %s/%s:%s", owner, repo, branch),
		}, nil
	}

	payload := map[string]any{
		"required_status_checks": nil,
		"enforce_admins":         false,
		"required_pull_request_reviews": map[string]any{
			"required_approving_review_count": 1,
		},
		"restrictions":       nil,
		"allow_force_pushes": false,
		"allow_deletions":    false,
	}
	putStatus, putBody, _, putErr := c.do(ctx, http.MethodPut, endpoint, payload)
	if putErr != nil {
		return BranchProtectionResult{}, fmt.Errorf("enable branch protection on %s/%s:%s: %w", owner, repo, branch, putErr)
	}
	if putStatus != http.StatusOK && putStatus != http.StatusCreated {
		return BranchProtectionResult{}, fmt.Errorf("enable branch protection on %s/%s:%s returned HTTP %d: %s",
			owner, repo, branch, putStatus, extractGitHubMessage(putBody))
	}
	return BranchProtectionResult{
		Enabled:        true,
		AlreadyEnabled: false,
		Detail:         fmt.Sprintf("enabled branch protection on %s/%s:%s", owner, repo, branch),
	}, nil
}

func (c *GitHubClient) do(ctx context.Context, method, endpoint string, payload any) (int, []byte, http.Header, error) {
	var bodyReader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, nil, err
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", onboardUserAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIErrorBytes))
	if err != nil {
		return resp.StatusCode, nil, resp.Header, err
	}
	return resp.StatusCode, body, resp.Header, nil
}

func extractGitHubMessage(body []byte) string {
	var parsed struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil && strings.TrimSpace(parsed.Message) != "" {
		return parsed.Message
	}
	return strings.TrimSpace(string(body))
}

func isAlreadyExistsError(body []byte) bool {
	var parsed struct {
		Message string `json:"message"`
		Errors  []struct {
			Code string `json:"code"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil {
		for _, e := range parsed.Errors {
			if strings.EqualFold(strings.TrimSpace(e.Code), "already_exists") {
				return true
			}
		}
		if strings.Contains(strings.ToLower(parsed.Message), "already exists") {
			return true
		}
	}
	return strings.Contains(strings.ToLower(string(body)), "already_exists")
}
