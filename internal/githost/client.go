package githost

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// Client calls the REST API of a GitHub host.
type Client struct {
	// API is the REST base URL, see APIURL.
	API string
	// Host names the host in messages, such as github.com.
	Host string
	// Token authenticates requests. Without one, requests are anonymous:
	// public repositories only, at a low rate limit.
	Token string
	// HTTP sends the requests (default: a 30-second timeout and proxies
	// from the environment).
	HTTP *http.Client
	// UserAgent identifies the caller; GitHub requires one.
	UserAgent string
}

// New returns a client for the host at web.
func New(web, token string) *Client {
	return &Client{API: APIURL(web), Host: HostOf(web), Token: token}
}

const (
	// maxResponse bounds a response body; larger ones are refused.
	maxResponse = 8 << 20
	apiVersion  = "2022-11-28"
)

var defaultHTTP = &http.Client{Timeout: 30 * time.Second}

func (c *Client) host() string {
	if c.Host != "" {
		return c.Host
	}
	if h := HostOf(c.API); h != "api.github.com" {
		return h
	}
	return "github.com"
}

// do sends one request and decodes a JSON response into out.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) (http.Header, error) {
	u := strings.TrimSuffix(c.API, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindInvalidArgument, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", cmp.Or(c.UserAgent, "hangar"))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := cmp.Or(c.HTTP, defaultHTTP).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errdefs.Wrap(errdefs.KindCanceled, ctx.Err())
		}
		return nil, errdefs.WithHint(errdefs.Wrap(errdefs.KindUnavailable, fmt.Errorf("%s: %w", c.host(), err)),
			"check the network, and HTTPS_PROXY behind a corporate proxy")
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return resp.Header, errdefs.Wrap(errdefs.KindUnavailable, fmt.Errorf("%s: reading the response: %w", c.host(), err))
	}
	if len(data) > maxResponse {
		return resp.Header, errdefs.Newf(errdefs.KindUnavailable, "%s: %s %s: the response is larger than %d bytes", c.host(), method, path, maxResponse)
	}
	if resp.StatusCode >= 300 {
		return resp.Header, c.statusError(method, path, resp, data)
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.Header, fmt.Errorf("%s: %s %s: decoding the response: %w", c.host(), method, path, err)
		}
	}
	return resp.Header, nil
}

type apiError struct {
	Message string `json:"message"`
	Errors  []struct {
		Message string `json:"message"`
		Code    string `json:"code"`
		Field   string `json:"field"`
	} `json:"errors"`
}

func (c *Client) statusError(method, path string, resp *http.Response, body []byte) error {
	var ae apiError
	_ = json.Unmarshal(body, &ae)
	msg := strings.TrimSpace(ae.Message)
	for _, e := range ae.Errors {
		switch {
		case e.Message != "":
			msg += ": " + e.Message
		case e.Code != "":
			msg += ": " + strings.TrimSpace(e.Field+" "+e.Code)
		}
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	what := fmt.Sprintf("%s: %s %s: %s (HTTP %d)", c.host(), method, path, msg, resp.StatusCode)
	login := "hangar git login " + c.host()
	limited := resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0")
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return errdefs.WithHint(errdefs.New(errdefs.KindUnauthenticated, what), "the token is invalid or expired: store a new one with '"+login+"'")
	case limited:
		at := "soon"
		if sec, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			at = time.Unix(sec, 0).Local().Format("15:04")
		}
		hint := "wait until then"
		if c.Token == "" {
			hint = "sign in for a much higher limit: " + login
		}
		return errdefs.WithHint(errdefs.Newf(errdefs.KindUnavailable, "%s: API rate limit reached (it resets at %s)", c.host(), at), hint)
	case resp.StatusCode == http.StatusForbidden:
		return errdefs.WithHint(errdefs.New(errdefs.KindPermissionDenied, what),
			"give the token access to the repository: Contents read, plus Contents and Pull requests write to open pull requests")
	case resp.StatusCode == http.StatusNotFound:
		hint := "check the name, and that the token can access the repository"
		if c.Token == "" {
			hint = "check the name; private repositories need a token: " + login
		}
		return errdefs.WithHint(errdefs.New(errdefs.KindNotFound, what), hint)
	case resp.StatusCode == http.StatusConflict:
		return errdefs.New(errdefs.KindConflict, what)
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return errdefs.New(errdefs.KindInvalidArgument, what)
	case resp.StatusCode >= 500:
		return errdefs.New(errdefs.KindUnavailable, what)
	}
	return errdefs.New(errdefs.KindUnknown, what)
}

// escapePath escapes each segment of a slash-separated path.
func escapePath(p string) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func repoPath(r Repo) string {
	return "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name)
}

// User is a GitHub account.
type User struct {
	Login string `json:"login"`
	Name  string `json:"name,omitempty"`
}

// Viewer is the account a token belongs to, with what the token allows.
type Viewer struct {
	User
	// Scopes are a classic token's OAuth scopes; fine-grained tokens and
	// GitHub App tokens report none.
	Scopes []string
	// RateLimit and RateRemaining are the hourly API budget.
	RateLimit, RateRemaining int
}

// Viewer returns the token's account. It fails without a token.
func (c *Client) Viewer(ctx context.Context) (Viewer, error) {
	if c.Token == "" {
		return Viewer{}, errdefs.WithHint(errdefs.Newf(errdefs.KindUnauthenticated, "%s: no token", c.host()), "store one with 'hangar git login "+c.host()+"'")
	}
	var v Viewer
	h, err := c.do(ctx, http.MethodGet, "/user", nil, nil, &v.User)
	if err != nil {
		return Viewer{}, err
	}
	for s := range strings.SplitSeq(h.Get("X-OAuth-Scopes"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			v.Scopes = append(v.Scopes, s)
		}
	}
	v.RateLimit, _ = strconv.Atoi(h.Get("X-RateLimit-Limit"))
	v.RateRemaining, _ = strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	return v, nil
}

// RepoInfo describes a repository and what the token may do with it.
type RepoInfo struct {
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	Archived      bool   `json:"archived"`
	DefaultBranch string `json:"default_branch"`
	HTMLURL       string `json:"html_url"`
	Permissions   struct {
		Admin bool `json:"admin"`
		Push  bool `json:"push"`
		Pull  bool `json:"pull"`
	} `json:"permissions"`
}

// Repo returns a repository's details.
func (c *Client) Repo(ctx context.Context, r Repo) (RepoInfo, error) {
	var info RepoInfo
	_, err := c.do(ctx, http.MethodGet, repoPath(r), nil, nil, &info)
	return info, err
}

// Commit is a commit as the commits and compare APIs return it.
type Commit struct {
	SHA     string `json:"sha"`
	HTMLURL string `json:"html_url"`
	Commit  struct {
		Message string `json:"message"`
		Author  struct {
			Name string    `json:"name"`
			Date time.Time `json:"date"`
		} `json:"author"`
	} `json:"commit"`
	Author *User `json:"author"`
}

// Title is the first line of the commit message.
func (c Commit) Title() string {
	t, _, _ := strings.Cut(strings.TrimSpace(c.Commit.Message), "\n")
	return strings.TrimSpace(t)
}

// AuthorName is the author's GitHub login, or their Git name.
func (c Commit) AuthorName() string {
	if c.Author != nil && c.Author.Login != "" {
		return c.Author.Login
	}
	return c.Commit.Author.Name
}

// CommitQuery filters Commits.
type CommitQuery struct {
	// Ref is a branch, tag or SHA to list from (default: the default branch).
	Ref string
	// Path keeps commits that touch this file or directory.
	Path  string
	Since time.Time
	// Limit is at most 100 (default 20).
	Limit int
}

// Commits lists commits, newest first.
func (c *Client) Commits(ctx context.Context, r Repo, q CommitQuery) ([]Commit, error) {
	v := url.Values{"per_page": {strconv.Itoa(min(cmp.Or(q.Limit, 20), 100))}}
	if q.Ref != "" {
		v.Set("sha", q.Ref)
	}
	if p := strings.Trim(q.Path, "/"); p != "" && p != "." {
		v.Set("path", p)
	}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339))
	}
	var out []Commit
	_, err := c.do(ctx, http.MethodGet, repoPath(r)+"/commits", v, nil, &out)
	return out, err
}

// File is a changed file in a comparison.
type File struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename,omitempty"`
	Status           string `json:"status"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
	// Patch is the unified diff; GitHub omits it for binary and very large files.
	Patch string `json:"patch,omitempty"`
}

// Comparison is the difference between two commits.
type Comparison struct {
	Status       string   `json:"status"`
	AheadBy      int      `json:"ahead_by"`
	BehindBy     int      `json:"behind_by"`
	TotalCommits int      `json:"total_commits"`
	HTMLURL      string   `json:"html_url"`
	Commits      []Commit `json:"commits"`
	Files        []File   `json:"files"`
}

// Compare returns the commits and file changes from base to head.
func (c *Client) Compare(ctx context.Context, r Repo, base, head string) (Comparison, error) {
	var out Comparison
	_, err := c.do(ctx, http.MethodGet, repoPath(r)+"/compare/"+url.PathEscape(base)+"..."+url.PathEscape(head), nil, nil, &out)
	return out, err
}

// Pull is a pull request.
type Pull struct {
	Number   int        `json:"number"`
	Title    string     `json:"title"`
	HTMLURL  string     `json:"html_url"`
	State    string     `json:"state"`
	Draft    bool       `json:"draft"`
	MergedAt *time.Time `json:"merged_at"`
	User     User       `json:"user"`
}

// CommitPulls lists the pull requests that contain a commit.
func (c *Client) CommitPulls(ctx context.Context, r Repo, sha string) ([]Pull, error) {
	var out []Pull
	_, err := c.do(ctx, http.MethodGet, repoPath(r)+"/commits/"+url.PathEscape(sha)+"/pulls", url.Values{"per_page": {"5"}}, nil, &out)
	return out, err
}

// Content is a file's content at a revision.
type Content struct {
	Path string
	// SHA is the blob SHA, needed to update the file.
	SHA     string
	Content []byte
}

// MaxFileSize bounds the files hangar reads and writes through the API.
const MaxFileSize = 1 << 20

// File returns a file's content at ref (default: the default branch).
func (c *Client) File(ctx context.Context, r Repo, path, ref string) (Content, error) {
	var v url.Values
	if ref != "" {
		v = url.Values{"ref": {ref}}
	}
	var raw json.RawMessage
	if _, err := c.do(ctx, http.MethodGet, repoPath(r)+"/contents/"+escapePath(path), v, nil, &raw); err != nil {
		return Content{}, err
	}
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] == '[' {
		return Content{}, errdefs.Newf(errdefs.KindInvalidArgument, "%s: %s is a directory", r.FullName(), path)
	}
	var f struct {
		Type     string `json:"type"`
		Path     string `json:"path"`
		SHA      string `json:"sha"`
		Size     int    `json:"size"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return Content{}, fmt.Errorf("%s: decoding %s: %w", c.host(), path, err)
	}
	if f.Type != "file" {
		return Content{}, errdefs.Newf(errdefs.KindInvalidArgument, "%s: %s is a %s, not a file", r.FullName(), path, f.Type)
	}
	if f.Size > MaxFileSize || f.Encoding != "base64" {
		return Content{}, errdefs.Newf(errdefs.KindInvalidArgument, "%s: %s is larger than %d bytes", r.FullName(), path, MaxFileSize)
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
	if err != nil {
		return Content{}, fmt.Errorf("%s: decoding %s: %w", c.host(), path, err)
	}
	return Content{Path: f.Path, SHA: f.SHA, Content: data}, nil
}

// BranchSHA returns the commit a branch points at.
func (c *Client) BranchSHA(ctx context.Context, r Repo, branch string) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	_, err := c.do(ctx, http.MethodGet, repoPath(r)+"/git/ref/heads/"+escapePath(branch), nil, nil, &ref)
	return ref.Object.SHA, err
}

// CreateBranch creates a branch at a commit.
func (c *Client) CreateBranch(ctx context.Context, r Repo, branch, sha string) error {
	_, err := c.do(ctx, http.MethodPost, repoPath(r)+"/git/refs", nil, map[string]string{"ref": "refs/heads/" + branch, "sha": sha}, nil)
	return err
}

// FileChange creates or replaces one file with a commit.
type FileChange struct {
	Path    string
	Content []byte
	Message string
	Branch  string
	// SHA is the blob being replaced; empty creates the file.
	SHA string
}

// PutFile commits a file change and returns the commit's SHA.
func (c *Client) PutFile(ctx context.Context, r Repo, ch FileChange) (string, error) {
	if len(ch.Content) > MaxFileSize {
		return "", errdefs.Newf(errdefs.KindInvalidArgument, "%s is larger than %d bytes", ch.Path, MaxFileSize)
	}
	body := map[string]string{
		"message": ch.Message,
		"content": base64.StdEncoding.EncodeToString(ch.Content),
		"branch":  ch.Branch,
	}
	if ch.SHA != "" {
		body["sha"] = ch.SHA
	}
	var out struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	_, err := c.do(ctx, http.MethodPut, repoPath(r)+"/contents/"+escapePath(ch.Path), nil, body, &out)
	return out.Commit.SHA, err
}

// NewPull opens a pull request from Head into Base.
type NewPull struct {
	Title, Body, Head, Base string
}

// CreatePull opens a pull request.
func (c *Client) CreatePull(ctx context.Context, r Repo, p NewPull) (Pull, error) {
	var out Pull
	_, err := c.do(ctx, http.MethodPost, repoPath(r)+"/pulls", nil, map[string]any{
		"title": p.Title, "body": p.Body, "head": p.Head, "base": p.Base, "maintainer_can_modify": true,
	}, &out)
	return out, err
}
