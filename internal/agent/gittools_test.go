package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/githost"
)

// fakeGitHosting serves github.com from a fake API.
type fakeGitHosting struct{ c *githost.Client }

func (f fakeGitHosting) GitHub(_ context.Context, host string) (*githost.Client, bool, error) {
	if host != "github.com" {
		return nil, false, nil
	}
	return f.c, true, nil
}

// gitopsFixture is the shop Deployment synced by Argo CD from
// github.com/acme/deploy, deployed twice.
func gitopsFixture() []runtime.Object {
	objs := fixture()
	for _, o := range objs {
		if d, ok := o.(*appsv1.Deployment); ok {
			d.Annotations = map[string]string{"argocd.argoproj.io/tracking-id": "shop:apps/Deployment:shop/web"}
		}
	}
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "shop", "namespace": "argocd"},
		"spec": map[string]any{"source": map[string]any{
			"repoURL": "https://github.com/acme/deploy.git", "path": "apps/shop", "targetRevision": "main",
		}},
		"status": map[string]any{
			"sync":   map[string]any{"status": "Synced", "revision": "bbb2222222"},
			"health": map[string]any{"status": "Degraded"},
			"history": []any{
				map[string]any{"id": int64(1), "revision": "aaa1111111", "deployedAt": "2026-10-20T09:00:00Z"},
				map[string]any{"id": int64(2), "revision": "bbb2222222", "deployedAt": "2026-10-21T18:00:00Z"},
			},
		},
	}}
	return append(objs, app)
}

// fakeGitHubAPI answers the calls of the Git tools and records writes.
type fakeGitHubAPI struct {
	mu     sync.Mutex
	writes []string
	bodies map[string]map[string]any
}

func (f *fakeGitHubAPI) serve(t *testing.T) *httptest.Server {
	t.Helper()
	f.bodies = map[string]map[string]any{}
	content := base64.StdEncoding.EncodeToString([]byte("replicas: 1\nimage: shop/web:2.0\n"))
	mux := http.NewServeMux()
	reply := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
	}
	record := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var m map[string]any
			_ = json.NewDecoder(r.Body).Decode(&m)
			f.mu.Lock()
			f.writes = append(f.writes, r.Method+" "+r.URL.Path)
			f.bodies[r.Method+" "+r.URL.Path] = m
			f.mu.Unlock()
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	mux.HandleFunc("GET /repos/acme/deploy/compare/aaa1111111...bbb2222222", reply(`{"status":"ahead","ahead_by":2,"total_commits":2,
		"html_url":"https://github.com/acme/deploy/compare/aaa1111...bbb2222",
		"commits":[{"sha":"c0ffee0000","commit":{"message":"docs: readme","author":{"name":"Bob","date":"2026-10-21T17:00:00Z"}}},
		           {"sha":"bbb2222222","commit":{"message":"shop: bump web to 2.0","author":{"name":"Alice","date":"2026-10-21T17:50:00Z"}},"author":{"login":"alice"}}],
		"files":[{"filename":"apps/shop/deployment.yaml","status":"modified","additions":1,"deletions":1,"patch":"@@ -1 +1 @@\n-image: shop/web:1.9\n+image: shop/web:2.0"},
		         {"filename":"README.md","status":"modified","additions":3,"deletions":0,"patch":"+docs"}]}`))
	mux.HandleFunc("GET /repos/acme/deploy/commits/bbb2222222/pulls", reply(`[{"number":42,"title":"Release web 2.0","html_url":"https://github.com/acme/deploy/pull/42","state":"closed","merged_at":"2026-10-21T17:55:00Z"}]`))
	mux.HandleFunc("GET /repos/acme/deploy/commits/c0ffee0000/pulls", reply(`[]`))
	mux.HandleFunc("GET /repos/acme/deploy", reply(`{"full_name":"acme/deploy","default_branch":"main","permissions":{"pull":true,"push":true}}`))
	mux.HandleFunc("GET /repos/acme/deploy/contents/apps/shop/deployment.yaml", reply(`{"type":"file","path":"apps/shop/deployment.yaml","sha":"blob1","size":33,"encoding":"base64","content":"`+content+`"}`))
	mux.HandleFunc("GET /repos/acme/deploy/git/ref/heads/main", reply(`{"object":{"sha":"bbb2222222"}}`))
	mux.HandleFunc("POST /repos/acme/deploy/git/refs", record(201, `{}`))
	mux.HandleFunc("PUT /repos/acme/deploy/contents/apps/shop/deployment.yaml", record(200, `{"commit":{"sha":"d00d"}}`))
	mux.HandleFunc("POST /repos/acme/deploy/pulls", record(201, `{"number":43,"html_url":"https://github.com/acme/deploy/pull/43","state":"open"}`))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestGitOpsChanges(t *testing.T) {
	t.Parallel()
	env, _ := newEnvObjects(t, false, gitopsFixture())
	api := &fakeGitHubAPI{}
	env.Git = fakeGitHosting{&githost.Client{API: api.serve(t).URL, Host: "github.com", Token: "tok"}}
	r := NewRegistry(false)

	// From a crash-looping pod to the commit and pull request behind its deploy.
	out, isErr := call(t, r, env, "gitops_changes", map[string]any{"kind": "Pod", "namespace": "shop", "name": "web-2-abc"})
	if isErr {
		t.Fatalf("gitops_changes = %s", out)
	}
	for _, want := range []string{
		"Argo CD Application argocd/shop (manages Deployment shop/web, which owns Pod web-2-abc)",
		"Source: https://github.com/acme/deploy.git, path apps/shop, target revision main",
		"Sync: Synced at bbb2222; health: Degraded",
		"2026-10-21T18:00:00Z bbb2222 (current)",
		"Changes from the previous deploy aaa1111 to bbb2222: 2 commits",
		`bbb2222 2026-10-21 17:50 alice: shop: bump web to 2.0 (pull request #42 "Release web 2.0", merged`,
		"Files changed under apps/shop: 1 of 2",
		"+image: shop/web:2.0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "README") || strings.Index(out, "bbb2222 2026") > strings.Index(out, "c0ffee0 2026") {
		t.Errorf("files outside the app's path are left out, and commits are newest first:\n%s", out)
	}

	// By Application name too; without GitHub access the Argo CD part stays.
	byName, isErr := call(t, r, env, "gitops_changes", map[string]any{"application": "argocd/shop"})
	if isErr || !strings.Contains(byName, "pull request #42") {
		t.Fatalf("by name = %s", byName)
	}
	env.Git = nil
	if out, isErr := call(t, r, env, "gitops_changes", map[string]any{"application": "shop"}); isErr || !strings.Contains(out, "Commits are only read from GitHub") || !strings.Contains(out, "Degraded") {
		t.Fatalf("without GitHub = %s", out)
	}
	if out, isErr := call(t, r, env, "gitops_changes", map[string]any{"kind": "Service", "namespace": "monitoring", "name": "kps-prometheus"}); !isErr || !strings.Contains(out, "not managed by Argo CD") {
		t.Fatalf("unmanaged object = %s", out)
	}
	if out, isErr := call(t, r, env, "gitops_changes", map[string]any{}); !isErr || !strings.Contains(out, "pass application") {
		t.Fatalf("no arguments = %s", out)
	}
}

func TestProposePullRequest(t *testing.T) {
	t.Parallel()
	env, st := newEnvObjects(t, true, gitopsFixture())
	api := &fakeGitHubAPI{}
	client := &githost.Client{API: api.serve(t).URL, Host: "github.com", Token: "tok"}
	env.Git = fakeGitHosting{client}
	r := NewRegistry(true)
	args := map[string]any{
		"repository": "https://github.com/acme/deploy.git", "path": "apps/shop/deployment.yaml",
		"content": "replicas: 1\nimage: shop/web:1.9\n", "title": "shop: roll web back to 1.9", "body": "2.0 crash-loops.",
	}

	// The proposal shows the file diff and changes nothing.
	out, isErr := call(t, r, env, "propose_pull_request", args)
	if isErr || !strings.Contains(out, "awaiting human approval") || !strings.Contains(out, "-image: shop/web:2.0") || !strings.Contains(out, "+image: shop/web:1.9") {
		t.Fatalf("proposal = %s", out)
	}
	if len(api.writes) != 0 {
		t.Fatalf("a proposal must not write: %v", api.writes)
	}
	pending, err := st.Approvals(t.Context(), ApprovalPending, 10)
	if err != nil || len(pending) != 1 || pending[0].Tool != "propose_pull_request" {
		t.Fatalf("pending = %+v, %v", pending, err)
	}

	// After approval: a branch, a commit replacing the file, a pull request.
	raw, _ := json.Marshal(args)
	res, err := r.ApplyApproved(t.Context(), env, "propose_pull_request", raw)
	if err != nil || !strings.Contains(res, "opened pull request #43") {
		t.Fatalf("apply = %s, %v", res, err)
	}
	ref, put, pull := api.bodies["POST /repos/acme/deploy/git/refs"], api.bodies["PUT /repos/acme/deploy/contents/apps/shop/deployment.yaml"], api.bodies["POST /repos/acme/deploy/pulls"]
	branch, _ := ref["ref"].(string)
	if !strings.HasPrefix(branch, "refs/heads/hangar/shop-roll-web-back-to-1-9-") || ref["sha"] != "bbb2222222" {
		t.Fatalf("branch = %v", ref)
	}
	if put["sha"] != "blob1" || put["branch"] != strings.TrimPrefix(branch, "refs/heads/") || put["message"] != "shop: roll web back to 1.9" {
		t.Fatalf("commit = %v", put)
	}
	if pull["base"] != "main" || pull["head"] != put["branch"] || !strings.Contains(pull["body"].(string), "2.0 crash-loops.") || !strings.Contains(pull["body"].(string), "approved in hangar") {
		t.Fatalf("pull = %v", pull)
	}

	// Refusals: broken YAML, no change, no token, read-only targets.
	bad := map[string]any{"repository": "acme/deploy", "path": "apps/shop/deployment.yaml", "content": "replicas: [1\n", "title": "x"}
	if out, isErr := call(t, r, env, "propose_pull_request", bad); !isErr || !strings.Contains(out, "not valid YAML") {
		t.Fatalf("broken YAML = %s", out)
	}
	same := map[string]any{"repository": "acme/deploy", "path": "apps/shop/deployment.yaml", "content": "replicas: 1\nimage: shop/web:2.0\n", "title": "x"}
	if out, isErr := call(t, r, env, "propose_pull_request", same); !isErr || !strings.Contains(out, "already has this content") {
		t.Fatalf("no change = %s", out)
	}
	client.Token = ""
	if out, isErr := call(t, r, env, "propose_pull_request", args); !isErr || !strings.Contains(out, "needs a token") {
		t.Fatalf("no token = %s", out)
	}
	if _, ok := NewRegistry(false).tools["propose_pull_request"]; ok {
		t.Fatal("attached clusters must not get the pull request tool")
	}
}
