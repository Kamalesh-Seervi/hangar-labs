package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/telemetry"
)

// ghKeychain is the fake keychain plus a GitHub CLI signed in to some hosts.
type ghKeychain struct {
	*fakeKeychain
	tokens map[string]string
}

func (g ghKeychain) Run(ctx context.Context, cmd execx.Cmd) (execx.Result, error) {
	if cmd.Name != "gh" {
		return g.fakeKeychain.Run(ctx, cmd)
	}
	if len(cmd.Args) == 4 && cmd.Args[0] == "auth" && cmd.Args[1] == "token" && cmd.Args[2] == "--hostname" {
		if t, ok := g.tokens[cmd.Args[3]]; ok {
			return execx.Result{Stdout: []byte(t + "\n")}, nil
		}
	}
	res := execx.Result{ExitCode: 1, Stderr: []byte("no oauth token found")}
	return res, &execx.ExitError{Cmd: cmd, Result: res}
}

func gitApp(t *testing.T, env map[string]string, gh map[string]string) (*App, *fakeKeychain) {
	t.Helper()
	a, kc := serviceApp(t, env)
	a = New(a.Paths, config.Default(), telemetry.Discard(), func(k string) string { return env[k] }, WithExec(ghKeychain{kc, gh}))
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a, kc
}

func TestNormalizeGitHost(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"": "github.com", "github.com": "github.com", "https://GitHub.Example.com/": "github.example.com", "ghe.corp:8443": "ghe.corp:8443"} {
		if got, err := NormalizeGitHost(in); err != nil || got != want {
			t.Errorf("NormalizeGitHost(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"https://github.com/acme", "http://github.com", "ftp://x"} {
		if _, err := NormalizeGitHost(bad); !errdefs.Is(err, errdefs.KindInvalidArgument) {
			t.Errorf("NormalizeGitHost(%q) = %v", bad, err)
		}
	}
}

func TestGitTokens(t *testing.T) {
	t.Parallel()
	a, kc := gitApp(t, map[string]string{"GHE_TOKEN": "ghe-secret"}, map[string]string{"github.com": "gho_cli"})
	ctx := t.Context()

	// Signed in with the GitHub CLI only: its token is used.
	if tok, src, err := a.GitToken(ctx, "github.com"); err != nil || tok != "gho_cli" || src != GitTokenGH {
		t.Fatalf("gh token = %q %q %v", tok, src, err)
	}
	if tok, src, err := a.GitToken(ctx, "nowhere.example"); err != nil || tok != "" || src != GitTokenNone {
		t.Fatalf("no token = %q %q %v", tok, src, err)
	}

	// A stored token wins, lives in the keychain and is only referenced.
	ref, err := a.GitLogin(ctx, "https://github.com", " ghp_stored ")
	if err != nil || ref != "keychain:git-github.com" {
		t.Fatalf("login = %q, %v", ref, err)
	}
	if v, ok := kc.get("git-github.com"); !ok || v != "ghp_stored" {
		t.Fatalf("keychain = %q", v)
	}
	if h := a.Config().Git.Hosts["github.com"]; h.TokenRef != ref {
		t.Fatalf("config = %+v", h)
	}
	if tok, src, err := a.GitToken(ctx, "github.com"); err != nil || tok != "ghp_stored" || src != GitTokenKeychain {
		t.Fatalf("stored token = %q %q %v", tok, src, err)
	}
	if _, err := a.GitLogin(ctx, "github.com", "two words"); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("bad token = %v", err)
	}

	// An environment variable for GitHub Enterprise; a missing one is an
	// error with a hint, not a silent fallback.
	if err := a.SetGitTokenRef("github.example.com", "env:GHE_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if tok, src, err := a.GitToken(ctx, "github.example.com"); err != nil || tok != "ghe-secret" || src != GitTokenEnv {
		t.Fatalf("env token = %q %q %v", tok, src, err)
	}
	if err := a.SetGitTokenRef("github.example.com", "env:MISSING"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.GitToken(ctx, "github.example.com"); !errdefs.IsNotFound(err) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "hangar git login github.example.com") {
		t.Fatalf("missing env = %v %v", err, errdefs.Hints(err))
	}
	if err := a.SetGitTokenRef("github.example.com", "ghp_literal"); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("literal token = %v", err)
	}

	// Labs that read from GitHub are listed with their host.
	db, err := a.DB(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bp := blueprint.New("shop", "gitops")
	bp.Spec.Git = blueprint.Git{Provider: blueprint.GitGitHub, URL: "https://ghe.corp.example", Repos: []string{"platform/deploy"}}
	if err := lab.NewStore(db).Put(ctx, lab.Record{Name: "shop", Spec: bp, Provider: "kind", Status: lab.StatusReady}); err != nil {
		t.Fatal(err)
	}
	hosts := a.GitHosts(ctx)
	got := map[string]GitHostView{}
	for _, h := range hosts {
		got[h.Host] = h
	}
	if len(hosts) != 3 || got["github.com"].Source != GitTokenKeychain || !got["github.example.com"].Configured || got["github.example.com"].Error == "" ||
		!slices.Equal(got["ghe.corp.example"].Labs, []string{"shop"}) || got["ghe.corp.example"].Source != GitTokenNone {
		t.Fatalf("hosts = %+v", hosts)
	}
	if host, repos, err := a.LabGitRepos(ctx, "shop"); err != nil || host != "ghe.corp.example" || !slices.Equal(repos, []string{"platform/deploy"}) {
		t.Fatalf("lab repos = %s %v %v", host, repos, err)
	}

	// Removing a host deletes the keychain entry hangar created.
	if err := a.RemoveGitHost(ctx, "github.com"); err != nil {
		t.Fatal(err)
	}
	if _, ok := kc.get("git-github.com"); ok {
		t.Fatal("the keychain entry must be deleted")
	}
	if err := a.RemoveGitHost(ctx, "github.com"); !errdefs.IsNotFound(err) {
		t.Fatalf("remove again = %v", err)
	}
}

func TestTestGitHost(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghp_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user":
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "4321")
			_, _ = w.Write([]byte(`{"login":"octo"}`))
		case "/repos/acme/deploy":
			_, _ = w.Write([]byte(`{"full_name":"acme/deploy","private":true,"default_branch":"main","permissions":{"pull":true,"push":true}}`))
		case "/repos/acme/readonly":
			_, _ = w.Write([]byte(`{"full_name":"acme/readonly","private":true,"default_branch":"trunk","permissions":{"pull":true}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	a, _ := gitApp(t, nil, map[string]string{host: "ghp_test"})
	if _, err := a.cfg.Update(func(c *config.Config) error {
		c.Git.Hosts = map[string]config.GitHostConfig{host: {APIURL: srv.URL}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	res, err := a.TestGitHost(t.Context(), host, []string{"acme/deploy", "acme/readonly", "acme/missing", "not-a-repo"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Login != "octo" || res.Source != GitTokenGH || res.RateRemaining != 4321 || len(res.Repos) != 4 {
		t.Fatalf("check = %+v", res)
	}
	deploy, readonly, missing, bad := res.Repos[0], res.Repos[1], res.Repos[2], res.Repos[3]
	if !deploy.Read || !deploy.Write || !deploy.Private || readonly.Write || !readonly.Read || readonly.DefaultBranch != "trunk" {
		t.Fatalf("access = %+v %+v", deploy, readonly)
	}
	if missing.Read || !strings.Contains(missing.Error, "Not Found") || !strings.Contains(missing.Error, "token can access") || bad.Error == "" {
		t.Fatalf("errors = %+v %+v", missing, bad)
	}
}
