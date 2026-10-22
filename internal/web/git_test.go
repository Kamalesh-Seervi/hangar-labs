package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestGitHosting(t *testing.T) {
	t.Parallel()
	// A GitHub Enterprise Server on loopback: its API lives under /api/v3.
	ghe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghe-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		switch r.URL.Path {
		case "/api/v3/user":
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "4990")
			_, _ = w.Write([]byte(`{"login":"octo"}`))
		case "/api/v3/repos/acme/deploy":
			_, _ = w.Write([]byte(`{"full_name":"acme/deploy","private":true,"default_branch":"main","permissions":{"pull":true,"push":true}}`))
		case "/api/v3/repos/acme/view":
			_, _ = w.Write([]byte(`{"full_name":"acme/view","private":true,"default_branch":"main","permissions":{"pull":true}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(ghe.Close)
	host := strings.TrimPrefix(ghe.URL, "http://")
	s, a := newTestServerEnv(t, Options{}, map[string]string{"GHE_TOKEN": "ghe-token"})
	h := s.Handler()
	c := signIn(t, s, h)

	// Connect the host with an environment variable.
	if rec := postForm(t, h, "/settings/git", url.Values{"host": {ghe.URL}, "mode": {"env"}, "env": {"not a name"}}, c); !strings.Contains(rec.Body.String(), "not an environment variable name") {
		t.Fatalf("bad variable = %d %s", rec.Code, rec.Body)
	}
	rec := postForm(t, h, "/settings/git", url.Values{"host": {ghe.URL}, "mode": {"env"}, "env": {"GHE_TOKEN"}}, c)
	if rec.Header().Get("HX-Refresh") != "true" || toastOf(t, rec).Title != "Connected "+host {
		t.Fatalf("connect = %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if got := a.Config().Git.Hosts[host].TokenRef; got != "env:GHE_TOKEN" {
		t.Fatalf("tokenRef = %q", got)
	}
	page := do(t, h, http.MethodGet, "/settings/git", c, nil).Body.String()
	for _, want := range []string{host, "$GHE_TOKEN", "/settings/git/" + host + "/test", "Change token"} {
		if !strings.Contains(page, want) {
			t.Errorf("git page is missing %q", want)
		}
	}
	if form := do(t, h, http.MethodGet, "/settings/git/new?host="+url.QueryEscape(host), c, map[string]string{"HX-Request": "true"}).Body.String(); !strings.Contains(form, `value="GHE_TOKEN"`) {
		t.Errorf("editing an env host must prefill the variable")
	}

	// The access check shows the account and each repository's access.
	rec = postForm(t, h, "/settings/git/"+host+"/test", url.Values{"repos": {"acme/deploy, acme/view acme/missing"}}, c)
	body := rec.Body.String()
	for _, want := range []string{"octo", "4990 of 5000", "read and write", "read only", "no access", "Not Found"} {
		if !strings.Contains(body, want) {
			t.Errorf("test result is missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "ghe-token") {
		t.Fatal("tokens must never be shown")
	}

	// Without a keychain, storing a pasted token fails inside the form.
	rec = postForm(t, h, "/settings/git", url.Values{"host": {"github.com"}, "mode": {"token"}, "token": {"ghp_x"}}, c)
	if rec.Header().Get("HX-Refresh") == "true" || !strings.Contains(rec.Body.String(), `id="git-form"`) || !strings.Contains(rec.Body.String(), "alert bad") {
		t.Fatalf("keychain failure = %d %s", rec.Code, rec.Body)
	}

	rec = postForm(t, h, "/settings/git/"+host+"/remove", nil, c)
	if rec.Code != http.StatusOK || len(a.Config().Git.Hosts) != 0 {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body)
	}
	wantFailure(t, postForm(t, h, "/settings/git/"+host+"/remove", nil, c), "not configured")
}

func TestWizardWithGitHub(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)
	form := url.Values{"name": {"shop"}, "profiles": {"gitops"}, "workers": {"1"}, "git": {"github"}, "gitURL": {"https://github.example.com"}, "gitRepos": {"platform/deploy\nplatform/apps"}}
	body := postForm(t, h, "/labs/new/preview", form, c).Body.String()
	// The YAML is highlighted: keys and values sit in separate spans.
	for _, want := range []string{`y-key">provider<`, " github", "https://github.example.com", "platform/deploy", "platform/apps", "argocd"} {
		if !strings.Contains(body, want) {
			t.Errorf("preview is missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, ">gitea<") {
		t.Errorf("a GitHub lab installs no Gitea:\n%s", body)
	}
	form.Set("gitRepos", "not a repo")
	if body := postForm(t, h, "/labs/new/preview", form, c).Body.String(); !strings.Contains(body, "spec.git.repos[0]") {
		t.Errorf("an invalid repository must be explained:\n%s", body)
	}
	// Gitea stays the default and writes no git section.
	form = url.Values{"name": {"shop"}, "profiles": {"gitops"}, "git": {"gitea"}}
	if body := postForm(t, h, "/labs/new/preview", form, c).Body.String(); strings.Contains(body, `y-key">git<`) || !strings.Contains(body, ">gitea<") {
		t.Errorf("default preview:\n%s", body)
	}
}
