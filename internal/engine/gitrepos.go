package engine

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/githost"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
)

// gitPlan is what Up registers in Argo CD for a lab whose repositories are
// on GitHub.
type gitPlan struct {
	host      string
	namespace string
	// repos are (re-)registered on every Up, so a new token reaches Argo CD.
	repos []githost.Repo
	// stale were registered before and are no longer listed.
	stale []githost.Repo
}

// planGit adds the repositories to register in, or remove from, Argo CD.
func (e *Engine) planGit(p *Plan, bp *blueprint.Lab, installed map[string]lab.ModuleRecord, rebuilt bool) {
	if !p.selection.Has(module.GitOpsModule) {
		return
	}
	argocd, err := e.d.Catalog.Module(module.GitOpsModule)
	if err != nil {
		return
	}
	g := &gitPlan{host: githost.HostOf(bp.Spec.Git.Web()), namespace: argocd.Spec.Namespace}
	if bp.Spec.Git.GitHub() {
		g.repos, _ = bp.Spec.Git.RepoRefs() // validated with the blueprint
	}
	// What the previous Up registered, if Argo CD survived since.
	var before []githost.Repo
	if prev := p.record; prev != nil && !rebuilt && installed[module.GitOpsModule].Status == lab.ModuleInstalled && prev.Spec.Spec.Git.GitHub() {
		before, _ = prev.Spec.Spec.Git.RepoRefs()
	}
	has := func(list []githost.Repo, r githost.Repo) bool {
		for _, x := range list {
			if strings.EqualFold(x.CloneURL(), r.CloneURL()) {
				return true
			}
		}
		return false
	}
	for _, r := range g.repos {
		if !has(before, r) {
			p.Actions = append(p.Actions, Action{Kind: ActionRegister, Target: r.String(), Reason: "Argo CD reads it from " + r.Host()})
		}
	}
	for _, r := range before {
		if !has(g.repos, r) {
			g.stale = append(g.stale, r)
			p.Actions = append(p.Actions, Action{Kind: ActionUnregister, Target: r.String(), Reason: "no longer listed in spec.git.repos"})
		}
	}
	if len(g.repos)+len(g.stale) > 0 {
		p.git = g
	}
}

// registerGitRepos gives Argo CD the lab's GitHub repositories as
// repository Secrets with the host's token, and removes those the blueprint
// dropped. Without a token Argo CD can still read public repositories.
func (e *Engine) registerGitRepos(ctx context.Context, cl Cluster, g *gitPlan, rep Reporter) error {
	var token string
	if len(g.repos) > 0 && e.d.GitToken != nil {
		t, err := e.d.GitToken(ctx, g.host)
		switch {
		case err != nil:
			rep.Warn("git", fmt.Sprintf("no token for %s (%v): Argo CD can read public repositories only", g.host, err))
		case t == "":
			rep.Warn("git", fmt.Sprintf("no token for %s: Argo CD can read public repositories only; store one with 'hangar git login %s', then run 'hangar up' again", g.host, g.host))
		}
		token = t
	}
	if len(g.repos) > 0 {
		objs := make([]*unstructured.Unstructured, 0, len(g.repos))
		for _, r := range g.repos {
			objs = append(objs, repoSecret(g.namespace, r, token))
		}
		if err := cl.Apply(ctx, objs, g.namespace); err != nil {
			return fmt.Errorf("registering repositories in Argo CD: %w", err)
		}
		rep.Infof("git", "Argo CD can read %d %s from %s", len(g.repos), repositories(len(g.repos)), g.host)
	}
	if len(g.stale) > 0 {
		objs := make([]*unstructured.Unstructured, 0, len(g.stale))
		for _, r := range g.stale {
			objs = append(objs, repoSecret(g.namespace, r, ""))
		}
		if err := cl.Delete(ctx, objs, g.namespace); err != nil {
			return fmt.Errorf("removing repositories from Argo CD: %w", err)
		}
		rep.Infof("git", "removed %d %s from Argo CD", len(g.stale), repositories(len(g.stale)))
	}
	return nil
}

func repositories(n int) string {
	if n == 1 {
		return "repository"
	}
	return "repositories"
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// RepoSecretName is the name of the Argo CD repository Secret hangar keeps
// for a repository: readable, unique per clone URL and at most 63 characters.
func RepoSecretName(r githost.Repo) string {
	sum := sha256.Sum256([]byte(strings.ToLower(r.CloneURL())))
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(r.Owner+"-"+r.Name), "-"), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	return "hangar-repo-" + slug + "-" + hex.EncodeToString(sum[:4])
}

// repoSecret is an Argo CD repository Secret. GitHub accepts any user name
// with a token as the password.
func repoSecret(namespace string, r githost.Repo, token string) *unstructured.Unstructured {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	data := map[string]any{"type": b64("git"), "url": b64(r.CloneURL()), "name": b64(r.FullName())}
	if token != "" {
		data["username"] = b64("x-access-token")
		data["password"] = b64(token)
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata": map[string]any{
			"name":      RepoSecretName(r),
			"namespace": namespace,
			"labels": map[string]any{
				"argocd.argoproj.io/secret-type": "repository",
				"app.kubernetes.io/managed-by":   "hangar",
			},
			"annotations": map[string]any{"hangar.dev/git-repo": r.String()},
		},
		"data": data,
	}}
}
