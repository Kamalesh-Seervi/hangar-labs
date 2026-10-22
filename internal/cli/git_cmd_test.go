package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
)

func TestGitCommands(t *testing.T) {
	t.Parallel()
	// A GitHub Enterprise Server on loopback: its API lives under /api/v3.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghe-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v3/user":
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "4999")
			_, _ = w.Write([]byte(`{"login":"octo"}`))
		case "/api/v3/repos/acme/deploy":
			_, _ = w.Write([]byte(`{"full_name":"acme/deploy","private":true,"default_branch":"main","permissions":{"pull":true,"push":true}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	// Tokens come from the environment, so neither the keychain nor the
	// GitHub CLI is touched.
	env := map[string]string{"HANGAR_HOME": t.TempDir(), "GH_TOKEN": "gh-token", "GHE_TOKEN": "ghe-token"}

	if r := runCLI(t, env, "git", "login", "--env", "GH_TOKEN"); r.code != 0 || !strings.Contains(r.stdout, "reads the github.com token from $GH_TOKEN") {
		t.Fatalf("login github.com = %+v", r)
	}
	if r := runCLI(t, env, "git", "login", srv.URL, "--env", "GHE_TOKEN"); r.code != 0 {
		t.Fatalf("login ghe = %+v", r)
	}
	r := runCLI(t, env, "git", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "GH_TOKEN (environment)") || !strings.Contains(r.stdout, host) {
		t.Fatalf("list = %+v", r)
	}
	r = runCLI(t, env, "git", "test", host, "--repo", "acme/deploy")
	if r.code != 0 || !strings.Contains(r.stdout, "signed in as octo") || !strings.Contains(r.stdout, "acme/deploy: read and write") {
		t.Fatalf("test = %+v", r)
	}
	r = runCLI(t, env, "git", "test", host, "--repo", "acme/deploy", "--repo", "acme/missing")
	if r.code == 0 || !strings.Contains(r.stdout, "acme/missing: ") || !strings.Contains(r.stdout, "Not Found") {
		t.Fatalf("test with a missing repository = %+v", r)
	}
	if r := runCLI(t, env, "git", "remove", host); r.code != 0 {
		t.Fatalf("remove = %+v", r)
	}
	r = runCLI(t, env, "-o", "json", "git", "list")
	var hosts []map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &hosts) != nil || len(hosts) != 1 || hosts[0]["host"] != "github.com" || hosts[0]["source"] != "env" {
		t.Fatalf("list after remove = %+v", r)
	}
	if strings.Contains(r.stdout, "gh-token") {
		t.Fatal("tokens must never be printed")
	}

	// A lab that reads GitHub gets no Gitea.
	file := filepath.Join(t.TempDir(), "hangar.yaml")
	r = runCLI(t, env, "init", "--yes", "--name", "gh", "--profiles", "gitops", "--git-repo", "acme/deploy", "-f", file)
	if r.code != 0 || !strings.Contains(r.stdout, "argocd") || strings.Contains(r.stdout, "gitea") {
		t.Fatalf("init = %+v", r)
	}
	lab, err := blueprint.Load(file)
	if err != nil || !lab.Spec.Git.GitHub() || lab.Spec.Git.URL != "" || len(lab.Spec.Git.Repos) != 1 {
		t.Fatalf("blueprint = %+v, %v", lab.Spec.Git, err)
	}
}
