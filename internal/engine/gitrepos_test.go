package engine

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/githost"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
)

// gitopsCatalog has the gitops profile's Git modules, as manifests only.
func gitopsCatalog(t *testing.T) *module.Catalog {
	t.Helper()
	cm := func(name string) []byte {
		return []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + "}\n")
	}
	fsys := fstest.MapFS{
		"modules/gateway/module.yaml": {Data: []byte(mod("gateway", "", "  manifests:\n  - {file: gw.yaml}\n"))},
		"modules/gateway/gw.yaml":     {Data: cm("gw")},
		"modules/argocd/module.yaml":  {Data: []byte(mod("argocd", "gateway", "  manifests:\n  - {file: cd.yaml}\n"))},
		"modules/argocd/cd.yaml":      {Data: cm("cd")},
		"modules/gitea/module.yaml":   {Data: []byte(mod("gitea", "gateway", "  manifests:\n  - {file: git.yaml}\n"))},
		"modules/gitea/git.yaml":      {Data: cm("git")},
		"profiles/base.yaml":          {Data: []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: base, title: B, description: b}\nspec: {modules: [gateway]}\n")},
		"profiles/gitops.yaml":        {Data: []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: gitops, title: G, description: g}\nspec: {modules: [argocd, gitea]}\n")},
	}
	c, err := module.Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func githubLab(repos ...string) *blueprint.Lab {
	l := bp("gitops")
	l.Spec.Git = blueprint.Git{Provider: blueprint.GitGitHub, Repos: repos}
	return l
}

func TestGitHubRepositoriesInArgoCD(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.eng.d.Catalog = gitopsCatalog(t)
	var asked []string
	e.eng.d.GitToken = func(_ context.Context, host string) (string, error) {
		asked = append(asked, host)
		return "ghp_token", nil
	}
	ctx := t.Context()

	// A GitHub lab leaves Gitea out and registers its repositories.
	plan, err := e.eng.Plan(ctx, githubLab("acme/deploy", "https://github.com/acme/apps.git"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"create-cluster hangar-dev", "install gateway", "install argocd", "register github.com/acme/deploy", "register github.com/acme/apps"}
	if got := actions(plan); !slices.Equal(got, want) {
		t.Fatalf("plan = %v", got)
	}
	if plan.Skipped["gitea"] != "repositories are on github.com" {
		t.Fatalf("skipped = %v", plan.Skipped)
	}
	rep := &logReporter{}
	if _, err := e.eng.Up(ctx, githubLab("acme/deploy", "https://github.com/acme/apps.git"), UpOptions{}, rep); err != nil {
		t.Fatalf("up: %v\n%s", err, strings.Join(rep.lines, "\n"))
	}
	deploy := githost.Repo{Web: githost.DefaultWeb, Owner: "acme", Name: "deploy"}
	apps := githost.Repo{Web: githost.DefaultWeb, Owner: "acme", Name: "apps"}
	secret := e.cluster.objects["Secret/"+RepoSecretName(deploy)]
	if secret == nil {
		t.Fatalf("applied = %v", e.cluster.applied)
	}
	data, _, _ := unstructuredMap(secret.Object, "data")
	dec := func(k string) string { b, _ := base64.StdEncoding.DecodeString(data[k].(string)); return string(b) }
	if secret.GetNamespace() != "argocd" || secret.GetLabels()["argocd.argoproj.io/secret-type"] != "repository" ||
		dec("url") != "https://github.com/acme/deploy.git" || dec("password") != "ghp_token" || dec("username") == "" {
		t.Fatalf("secret = %v", secret.Object)
	}
	if !slices.Equal(asked, []string{"github.com"}) || !rep.contains("Argo CD can read 2 repositories from github.com") {
		t.Fatalf("token asked for %v; log:\n%s", asked, strings.Join(rep.lines, "\n"))
	}
	if strings.Contains(strings.Join(rep.lines, "\n"), "ghp_token") {
		t.Fatal("the token must never be logged")
	}

	// Dropping a repository unregisters it; listed ones are re-applied, so
	// a new token reaches Argo CD.
	plan, err = e.eng.Plan(ctx, githubLab("acme/deploy", "acme/new"))
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan); !slices.Equal(got, []string{"register github.com/acme/new", "unregister github.com/acme/apps"}) {
		t.Fatalf("plan = %v", got)
	}
	if _, err := e.eng.Up(ctx, githubLab("acme/deploy", "acme/new"), UpOptions{}, &logReporter{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e.cluster.deleted, "Secret/"+RepoSecretName(apps)) {
		t.Fatalf("deleted = %v", e.cluster.deleted)
	}

	// Back to Gitea: Gitea is installed and the repositories are removed.
	plan, err = e.eng.Plan(ctx, bp("gitops"))
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan); !slices.Equal(got, []string{"install gitea", "unregister github.com/acme/deploy", "unregister github.com/acme/new"}) {
		t.Fatalf("plan = %v", got)
	}
}

func TestGitHubWithoutTokenOrArgoCD(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.eng.d.Catalog = gitopsCatalog(t)
	e.eng.d.GitToken = func(context.Context, string) (string, error) { return "", nil }
	rep := &logReporter{}
	if _, err := e.eng.Up(t.Context(), githubLab("acme/public"), UpOptions{}, rep); err != nil {
		t.Fatal(err)
	}
	secret := e.cluster.objects["Secret/"+RepoSecretName(githost.Repo{Web: githost.DefaultWeb, Owner: "acme", Name: "public"})]
	if data, _, _ := unstructuredMap(secret.Object, "data"); data["password"] != nil || data["username"] != nil {
		t.Fatalf("an anonymous registration has no credentials: %v", data)
	}
	if !rep.contains("no token for github.com") || !rep.contains("hangar git login github.com") {
		t.Fatalf("log:\n%s", strings.Join(rep.lines, "\n"))
	}

	// Without Argo CD there is nothing to register, and the plan says so.
	l := blueprint.New("solo")
	l.Spec.Git = blueprint.Git{Provider: blueprint.GitGitHub, Repos: []string{"acme/x"}}
	plan, err := e.eng.Plan(t.Context(), &l)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(plan.Actions, func(a Action) bool { return a.Kind == ActionRegister }) ||
		!slices.ContainsFunc(plan.Warnings, func(w string) bool { return strings.Contains(w, "Argo CD is not part of this lab") }) {
		t.Fatalf("plan = %v, warnings %v", actions(plan), plan.Warnings)
	}
}

func TestRepoSecretName(t *testing.T) {
	t.Parallel()
	a := RepoSecretName(githost.Repo{Web: githost.DefaultWeb, Owner: "Acme", Name: "Platform.Config"})
	b := RepoSecretName(githost.Repo{Web: "https://ghe.example.com", Owner: "acme", Name: "platform.config"})
	long := RepoSecretName(githost.Repo{Web: githost.DefaultWeb, Owner: "a-very-long-organization-name-x", Name: strings.Repeat("r", 100)})
	if !strings.HasPrefix(a, "hangar-repo-acme-platform-config-") || a == b || len(long) > 63 {
		t.Fatalf("names = %s, %s, %s", a, b, long)
	}
}

func unstructuredMap(obj map[string]any, key string) (map[string]any, bool, error) {
	m, ok := obj[key].(map[string]any)
	return m, ok, nil
}
