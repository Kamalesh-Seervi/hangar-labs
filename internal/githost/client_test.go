package githost

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func TestParseRepo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		web, ref, want, wantWeb string
	}{
		{"", "acme/shop", "github.com/acme/shop", DefaultWeb},
		{"https://github.com/", "acme/shop.git", "github.com/acme/shop", DefaultWeb},
		{"github.com", "https://github.com/acme/shop.git", "github.com/acme/shop", DefaultWeb},
		{"https://GHE.corp.example", "https://ghe.corp.example/platform/deploy", "ghe.corp.example/platform/deploy", "https://ghe.corp.example"},
		{"https://ghe.corp.example:8443", "platform/deploy", "ghe.corp.example:8443/platform/deploy", "https://ghe.corp.example:8443"},
		{"http://127.0.0.1:9999", "a/b", "127.0.0.1:9999/a/b", "http://127.0.0.1:9999"},
		{"", "git@github.com:acme/shop.git", "github.com/acme/shop", DefaultWeb},
	} {
		r, err := ParseRepo(tc.web, tc.ref)
		if err != nil || r.String() != tc.want || r.Web != tc.wantWeb {
			t.Errorf("ParseRepo(%q, %q) = %v (%s), %v; want %s on %s", tc.web, tc.ref, r, r.Web, err, tc.want, tc.wantWeb)
		}
	}
	for _, tc := range []struct{ web, ref string }{
		{"", "shop"},
		{"", "acme/shop/extra"},
		{"", "-acme/shop"},
		{"", "acme/.."},
		{"", "https://gitlab.com/acme/shop"},
		{"http://github.com", "acme/shop"},
		{"https://ghe.corp.example/github", "acme/shop"},
		{"ftp://github.com", "acme/shop"},
	} {
		if r, err := ParseRepo(tc.web, tc.ref); err == nil || !errdefs.Is(err, errdefs.KindInvalidArgument) {
			t.Errorf("ParseRepo(%q, %q) = %v, %v; want an invalid argument", tc.web, tc.ref, r, err)
		}
	}
}

func TestParseRepoURL(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://github.com/acme/shop.git":             "https://github.com/acme/shop",
		"https://github.com/acme/shop/":                "https://github.com/acme/shop",
		"ssh://git@github.com:22/acme/shop.git":        "https://github.com/acme/shop",
		"git@ghe.corp.example:platform/deploy.git":     "https://ghe.corp.example/platform/deploy",
		"http://gitea-http.gitea.svc:3000/hangar/shop": "https://gitea-http.gitea.svc:3000/hangar/shop",
	} {
		r, err := ParseRepoURL(in)
		if err != nil || r.URL() != want {
			t.Errorf("ParseRepoURL(%q) = %s, %v; want %s", in, r.URL(), err, want)
		}
	}
	if _, err := ParseRepoURL("https://github.com/acme"); err == nil {
		t.Error("a URL without a repository must fail")
	}
}

func TestHosts(t *testing.T) {
	t.Parallel()
	if got := APIURL(DefaultWeb); got != "https://api.github.com" {
		t.Errorf("APIURL(github.com) = %s", got)
	}
	if got := APIURL("https://ghe.corp.example"); got != "https://ghe.corp.example/api/v3" {
		t.Errorf("APIURL(ghes) = %s", got)
	}
	for host, ok := range map[string]bool{"github.com": true, "ghe.corp.example:8443": true, "GitHub.com": false, "github.com/acme": false, "": false, "a b": false} {
		if ValidHost(host) != ok {
			t.Errorf("ValidHost(%q) = %v", host, !ok)
		}
	}
	if got := SecretName("ghe.corp.example:8443"); got != "git-ghe.corp.example-8443" {
		t.Errorf("SecretName = %s", got)
	}
}

// fakeGitHub serves canned API responses and records requests.
func fakeGitHub(t *testing.T, routes map[string]http.HandlerFunc) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	mux := http.NewServeMux()
	for pattern, h := range routes {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.Method+" "+r.URL.RequestURI()+" auth="+r.Header.Get("Authorization"))
			if r.Header.Get("X-GitHub-Api-Version") == "" || r.Header.Get("User-Agent") == "" {
				t.Errorf("%s: missing API version or user agent", r.URL)
			}
			h(w, r)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &seen
}

func reply(status int, body string, headers ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestClientReads(t *testing.T) {
	t.Parallel()
	content := base64.StdEncoding.EncodeToString([]byte("replicas: 2\n"))
	srv, seen := fakeGitHub(t, map[string]http.HandlerFunc{
		"GET /user":                                           reply(200, `{"login":"octo","name":"Octo Cat"}`, "X-OAuth-Scopes", "repo, read:org", "X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "4999"),
		"GET /repos/acme/shop":                                reply(200, `{"full_name":"acme/shop","private":true,"default_branch":"main","permissions":{"push":true,"pull":true}}`),
		"GET /repos/acme/shop/commits":                        reply(200, `[{"sha":"1a2b3c4d5e6f","commit":{"message":"bump image\n\nto v2","author":{"name":"Alice","date":"2026-10-21T10:00:00Z"}},"author":{"login":"alice"}}]`),
		"GET /repos/acme/shop/compare/":                       reply(200, `{"status":"ahead","ahead_by":1,"total_commits":1,"commits":[{"sha":"1a2b3c4"}],"files":[{"filename":"apps/shop/deploy.yaml","status":"modified","additions":1,"deletions":1,"patch":"@@ -1 +1 @@\n-v1\n+v2"}]}`),
		"GET /repos/acme/shop/commits/1a2b3c4/pulls":          reply(200, `[{"number":42,"title":"Release v2","html_url":"https://github.com/acme/shop/pull/42","state":"closed","merged_at":"2026-10-21T10:05:00Z","user":{"login":"alice"}}]`),
		"GET /repos/acme/shop/contents/apps/shop/deploy.yaml": reply(200, `{"type":"file","path":"apps/shop/deploy.yaml","sha":"blob1","size":12,"encoding":"base64","content":"`+content+`"}`),
		"GET /repos/acme/shop/contents/apps":                  reply(200, `[{"type":"file","name":"x"}]`),
		"GET /repos/acme/shop/git/ref/heads/main":             reply(200, `{"object":{"sha":"base123"}}`),
	})
	c := &Client{API: srv.URL, Host: "github.com", Token: "tok"}
	ctx := t.Context()

	v, err := c.Viewer(ctx)
	if err != nil || v.Login != "octo" || strings.Join(v.Scopes, ",") != "repo,read:org" || v.RateRemaining != 4999 {
		t.Fatalf("viewer = %+v, %v", v, err)
	}
	r := Repo{Web: DefaultWeb, Owner: "acme", Name: "shop"}
	info, err := c.Repo(ctx, r)
	if err != nil || !info.Private || info.DefaultBranch != "main" || !info.Permissions.Push {
		t.Fatalf("repo = %+v, %v", info, err)
	}
	commits, err := c.Commits(ctx, r, CommitQuery{Ref: "main", Path: "/apps/shop/", Since: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Limit: 500})
	if err != nil || len(commits) != 1 || commits[0].Title() != "bump image" || commits[0].AuthorName() != "alice" {
		t.Fatalf("commits = %+v, %v", commits, err)
	}
	cmp, err := c.Compare(ctx, r, "0f0f0f0", "1a2b3c4")
	if err != nil || cmp.TotalCommits != 1 || len(cmp.Files) != 1 || !strings.Contains(cmp.Files[0].Patch, "+v2") {
		t.Fatalf("compare = %+v, %v", cmp, err)
	}
	pulls, err := c.CommitPulls(ctx, r, "1a2b3c4")
	if err != nil || len(pulls) != 1 || pulls[0].Number != 42 || pulls[0].MergedAt == nil {
		t.Fatalf("pulls = %+v, %v", pulls, err)
	}
	f, err := c.File(ctx, r, "apps/shop/deploy.yaml", "main")
	if err != nil || string(f.Content) != "replicas: 2\n" || f.SHA != "blob1" {
		t.Fatalf("file = %+v, %v", f, err)
	}
	if _, err := c.File(ctx, r, "apps", ""); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("directory = %v", err)
	}
	if sha, err := c.BranchSHA(ctx, r, "main"); err != nil || sha != "base123" {
		t.Fatalf("branch = %s, %v", sha, err)
	}
	joined := strings.Join(*seen, "\n")
	for _, want := range []string{
		"GET /repos/acme/shop/commits?path=apps%2Fshop&per_page=100&sha=main&since=2026-10-01T00%3A00%3A00Z auth=Bearer tok",
		"GET /repos/acme/shop/compare/0f0f0f0...1a2b3c4",
		"GET /repos/acme/shop/contents/apps/shop/deploy.yaml?ref=main",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("requests are missing %q:\n%s", want, joined)
		}
	}
}

func TestClientPullRequest(t *testing.T) {
	t.Parallel()
	var put, ref, pull map[string]any
	decode := func(dst *map[string]any, status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
				t.Error(err)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	srv, _ := fakeGitHub(t, map[string]http.HandlerFunc{
		"POST /repos/acme/shop/git/refs":                   decode(&ref, 201, `{}`),
		"PUT /repos/acme/shop/contents/apps/shop/app.yaml": decode(&put, 200, `{"commit":{"sha":"c0ffee"}}`),
		"POST /repos/acme/shop/pulls":                      decode(&pull, 201, `{"number":7,"html_url":"https://github.com/acme/shop/pull/7","state":"open"}`),
	})
	c := &Client{API: srv.URL, Token: "tok"}
	r := Repo{Web: DefaultWeb, Owner: "acme", Name: "shop"}
	if err := c.CreateBranch(t.Context(), r, "hangar/fix", "base123"); err != nil || ref["ref"] != "refs/heads/hangar/fix" || ref["sha"] != "base123" {
		t.Fatalf("branch = %v, %v", ref, err)
	}
	sha, err := c.PutFile(t.Context(), r, FileChange{Path: "apps/shop/app.yaml", Content: []byte("replicas: 3\n"), Message: "scale", Branch: "hangar/fix", SHA: "blob1"})
	if err != nil || sha != "c0ffee" || put["sha"] != "blob1" || put["branch"] != "hangar/fix" || put["content"] != base64.StdEncoding.EncodeToString([]byte("replicas: 3\n")) {
		t.Fatalf("put = %v, %s, %v", put, sha, err)
	}
	p, err := c.CreatePull(t.Context(), r, NewPull{Title: "Scale shop", Body: "why", Head: "hangar/fix", Base: "main"})
	if err != nil || p.Number != 7 || pull["head"] != "hangar/fix" || pull["base"] != "main" {
		t.Fatalf("pull = %+v %v, %v", p, pull, err)
	}
}

func TestClientErrors(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(time.Hour).Unix()
	srv, seen := fakeGitHub(t, map[string]http.HandlerFunc{
		"GET /repos/a/unauthorized": reply(401, `{"message":"Bad credentials"}`),
		"GET /repos/a/limited":      reply(403, `{"message":"API rate limit exceeded"}`, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", strconv.FormatInt(reset, 10)),
		"GET /repos/a/forbidden":    reply(403, `{"message":"Resource not accessible by personal access token"}`),
		"GET /repos/a/missing":      reply(404, `{"message":"Not Found"}`),
		"GET /repos/a/invalid":      reply(422, `{"message":"Validation Failed","errors":[{"message":"Reference already exists"}]}`),
		"GET /repos/a/broken":       reply(502, `oops`),
	})
	for _, tc := range []struct {
		repo, token string
		kind        errdefs.Kind
		msg, hint   string
	}{
		{"unauthorized", "tok", errdefs.KindUnauthenticated, "Bad credentials (HTTP 401)", "hangar git login github.com"},
		{"limited", "", errdefs.KindUnavailable, "rate limit reached", "sign in for a much higher limit"},
		{"forbidden", "tok", errdefs.KindPermissionDenied, "not accessible", "Pull requests write"},
		{"missing", "", errdefs.KindNotFound, "Not Found", "private repositories need a token"},
		{"missing", "tok", errdefs.KindNotFound, "Not Found", "the token can access"},
		{"invalid", "tok", errdefs.KindInvalidArgument, "Validation Failed: Reference already exists", ""},
		{"broken", "tok", errdefs.KindUnavailable, "Bad Gateway", ""},
	} {
		c := &Client{API: srv.URL, Host: "github.com", Token: tc.token}
		_, err := c.Repo(t.Context(), Repo{Owner: "a", Name: tc.repo})
		if !errdefs.Is(err, tc.kind) || !strings.Contains(err.Error(), tc.msg) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), tc.hint) {
			t.Errorf("%s (token %t) = %v (kind %v, hints %v); want %v %q %q", tc.repo, tc.token != "", err, errdefs.KindOf(err), errdefs.Hints(err), tc.kind, tc.msg, tc.hint)
		}
	}
	for _, s := range *seen {
		if strings.Contains(s, "auth=Bearer") && !strings.HasSuffix(s, "auth=Bearer tok") {
			t.Errorf("unexpected credentials: %s", s)
		}
	}
	if _, err := (&Client{API: srv.URL}).Viewer(t.Context()); !errdefs.Is(err, errdefs.KindUnauthenticated) {
		t.Errorf("viewer without a token = %v", err)
	}
}
