package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/githost"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
)

// GitHosting reaches the GitHub hosts of GitOps repositories; *app.App
// implements it.
type GitHosting interface {
	// GitHub returns a client for host with its token, or ok=false when
	// host is not a GitHub host hangar knows (github.com, a configured
	// host, or one a lab reads from).
	GitHub(ctx context.Context, host string) (c *githost.Client, ok bool, err error)
}

// Limits of the Git tools.
const (
	maxGitCommits  = 10
	maxGitPulls    = 5
	maxGitFiles    = 8
	maxGitPatch    = 1500
	maxProposeDiff = 8000
	maxOwnerHops   = 3
)

var applicationsGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}

func gitopsChangesTool() *Tool {
	return &Tool{
		Name: "gitops_changes",
		Description: "For an object managed by Argo CD (GitOps): find its Application, the Git repository and path it syncs, " +
			"its sync and deploy history, and on GitHub the commits, pull requests and file diffs behind the latest deploys. " +
			"Use it to learn what changed in Git before a problem began. Pass an object (kind, namespace, name; pods are " +
			"followed to their workload) or an Application name.",
		Parameters: object(nil, map[string]any{
			"application": strProp("Argo CD Application name, optionally namespace/name"),
			"kind":        strProp("Kind of a managed object, e.g. Deployment"), "namespace": strProp("Namespace of the object"),
			"name": strProp("Name of the object"),
		}),
		Run: gitopsChanges,
	}
}

type gitopsArgs struct {
	Application string `json:"application"`
	Kind        string `json:"kind"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
}

func gitopsChanges(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a gitopsArgs
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Application == "" && (a.Kind == "" || a.Name == "") {
		return "", errdefs.New(errdefs.KindInvalidArgument, "pass application, or kind, namespace and name of a managed object")
	}
	app, via, err := findApplication(ctx, env, a)
	if err != nil {
		return "", err
	}
	src := appSource(app)
	var b strings.Builder
	fmt.Fprintf(&b, "Argo CD Application %s/%s%s\n", app.GetNamespace(), app.GetName(), via)
	if src.Chart != "" {
		fmt.Fprintf(&b, "Source: Helm chart %s %s from %s\n", src.Chart, or(src.TargetRevision, "(latest)"), src.RepoURL)
	} else {
		fmt.Fprintf(&b, "Source: %s, path %s, target revision %s\n", src.RepoURL, or(src.Path, "/"), or(src.TargetRevision, "HEAD"))
	}
	sync, _, _ := unstructured.NestedString(app.Object, "status", "sync", "status")
	rev, _, _ := unstructured.NestedString(app.Object, "status", "sync", "revision")
	health, _, _ := unstructured.NestedString(app.Object, "status", "health", "status")
	fmt.Fprintf(&b, "Sync: %s at %s; health: %s\n", or(sync, "unknown"), or(githost.ShortSHA(rev), "-"), or(health, "unknown"))
	if phase, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "phase"); phase != "" && phase != "Succeeded" {
		msg, _, _ := unstructured.NestedString(app.Object, "status", "operationState", "message")
		fmt.Fprintf(&b, "Last sync operation: %s: %s\n", phase, truncateString(msg, 400))
	}
	hist := appHistory(app)
	if len(hist) > 0 {
		b.WriteString("Deploy history, newest first:\n")
		for i, h := range hist[:min(len(hist), 5)] {
			fmt.Fprintf(&b, "- %s %s", h.DeployedAt.UTC().Format(time.RFC3339), githost.ShortSHA(h.Revision))
			if i == 0 {
				b.WriteString(" (current)")
			}
			b.WriteByte('\n')
		}
	}
	if src.Chart != "" {
		return b.String(), nil
	}

	repo, isGitHub := gitHubRepo(src.RepoURL)
	if !isGitHub || env.Git == nil {
		b.WriteString("\nCommits are only read from GitHub repositories.\n")
		return b.String(), nil
	}
	c, ok, err := env.Git.GitHub(ctx, repo.Host())
	switch {
	case err != nil:
		fmt.Fprintf(&b, "\nCannot read %s: %v\n", repo, err)
		return b.String(), nil
	case !ok:
		fmt.Fprintf(&b, "\n%s is not a GitHub host hangar knows; connect it with 'hangar git login %s' to see its commits.\n", repo.Host(), repo.Host())
		return b.String(), nil
	}

	cur := rev
	if cur == "" && len(hist) > 0 {
		cur = hist[0].Revision
	}
	var prev string
	for _, h := range hist {
		if h.Revision != cur {
			prev = h.Revision
			break
		}
	}
	var commits []githost.Commit
	if prev != "" && cur != "" {
		cmp, err := c.Compare(ctx, repo, prev, cur)
		if err == nil {
			commits = slices.Clone(cmp.Commits)
			slices.Reverse(commits) // newest first
			fmt.Fprintf(&b, "\nChanges from the previous deploy %s to %s: %d commits (%s)\n", githost.ShortSHA(prev), githost.ShortSHA(cur), cmp.TotalCommits, cmp.HTMLURL)
			writeCommits(ctx, &b, c, repo, commits)
			writeFiles(&b, cmp.Files, src.Path)
			return b.String(), nil
		}
		fmt.Fprintf(&b, "\nCannot compare %s...%s: %v\n", githost.ShortSHA(prev), githost.ShortSHA(cur), err)
	}
	commits, err = c.Commits(ctx, repo, githost.CommitQuery{Ref: or(cur, src.TargetRevision), Path: src.Path, Limit: maxGitCommits})
	if err != nil {
		fmt.Fprintf(&b, "\nCannot list commits of %s: %v", repo, err)
		if hints := errdefs.Hints(err); len(hints) > 0 {
			fmt.Fprintf(&b, " (hint: %s)", strings.Join(hints, "; "))
		}
		b.WriteByte('\n')
		return b.String(), nil
	}
	fmt.Fprintf(&b, "\nRecent commits touching %s in %s:\n", or(src.Path, "the repository"), repo.URL())
	writeCommits(ctx, &b, c, repo, commits)
	return b.String(), nil
}

func writeCommits(ctx context.Context, b *strings.Builder, c *githost.Client, repo githost.Repo, commits []githost.Commit) {
	if len(commits) == 0 {
		b.WriteString("(no commits)\n")
		return
	}
	for i, cm := range commits[:min(len(commits), maxGitCommits)] {
		fmt.Fprintf(b, "- %s %s %s: %s", githost.ShortSHA(cm.SHA), cm.Commit.Author.Date.UTC().Format("2006-01-02 15:04"), cm.AuthorName(), cm.Title())
		if i < maxGitPulls {
			if pulls, err := c.CommitPulls(ctx, repo, cm.SHA); err == nil && len(pulls) > 0 {
				p := pulls[0]
				state := p.State
				if p.MergedAt != nil {
					state = "merged"
				}
				fmt.Fprintf(b, " (pull request #%d %q, %s, %s)", p.Number, p.Title, state, p.HTMLURL)
			}
		}
		b.WriteByte('\n')
	}
	if len(commits) > maxGitCommits {
		fmt.Fprintf(b, "… and %d older commits\n", len(commits)-maxGitCommits)
	}
}

func writeFiles(b *strings.Builder, files []githost.File, appPath string) {
	prefix := strings.Trim(appPath, "/")
	if prefix == "." {
		prefix = ""
	}
	var mine []githost.File
	for _, f := range files {
		if prefix == "" || f.Filename == prefix || strings.HasPrefix(f.Filename, prefix+"/") {
			mine = append(mine, f)
		}
	}
	where := "in the repository"
	if prefix != "" {
		where = "under " + prefix
	}
	fmt.Fprintf(b, "Files changed %s: %d of %d\n", where, len(mine), len(files))
	for _, f := range mine[:min(len(mine), maxGitFiles)] {
		fmt.Fprintf(b, "--- %s (%s, +%d -%d)\n", f.Filename, f.Status, f.Additions, f.Deletions)
		if f.Patch != "" {
			b.WriteString(truncateString(f.Patch, maxGitPatch))
			b.WriteByte('\n')
		}
	}
	if len(mine) > maxGitFiles {
		fmt.Fprintf(b, "… and %d more files\n", len(mine)-maxGitFiles)
	}
}

// findApplication finds an Application by name, or the one managing an
// object (or the object's owners), by Argo CD's tracking annotation or
// instance label.
func findApplication(ctx context.Context, env *Env, a gitopsArgs) (*unstructured.Unstructured, string, error) {
	apps := env.Clients.Dynamic.Resource(applicationsGVR)
	get := func(ns, name string) (*unstructured.Unstructured, error) {
		if ns != "" {
			u, err := apps.Namespace(ns).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return nil, appError(err, name)
			}
			return u, nil
		}
		list, err := apps.List(ctx, metav1.ListOptions{Limit: 500})
		if err != nil {
			return nil, appError(err, name)
		}
		for i := range list.Items {
			if list.Items[i].GetName() == name {
				return &list.Items[i], nil
			}
		}
		return nil, errdefs.Newf(errdefs.KindNotFound, "no Argo CD Application named %q", name)
	}
	if a.Application != "" {
		ns, name, ok := strings.Cut(a.Application, "/")
		if !ok {
			ns, name = "", a.Application
		}
		u, err := get(ns, name)
		return u, "", err
	}

	gvr, namespaced, err := resolve(env.Clients, a.Kind)
	if err != nil {
		return nil, "", err
	}
	ns := ""
	if namespaced {
		ns = a.Namespace
	}
	obj, err := env.Clients.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, a.Name, metav1.GetOptions{})
	if err != nil {
		return nil, "", kube.Classify(err)
	}
	for hop := 0; obj != nil && hop <= maxOwnerHops; hop++ {
		if appNS, appName := trackingApp(obj); appName != "" {
			u, err := get(appNS, appName)
			via := ""
			if hop > 0 {
				via = fmt.Sprintf(" (manages %s %s/%s, which owns %s %s)", obj.GetKind(), obj.GetNamespace(), obj.GetName(), a.Kind, a.Name)
			}
			return u, via, err
		}
		obj = controllerOwner(ctx, env, obj)
	}
	return nil, "", errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "%s %s/%s is not managed by Argo CD", a.Kind, a.Namespace, a.Name),
		"neither it nor its owners carry an argocd.argoproj.io/tracking-id annotation or app.kubernetes.io/instance label")
}

func appError(err error, name string) error {
	err = kube.Classify(err)
	if errdefs.IsNotFound(err) && strings.Contains(err.Error(), "the server could not find the requested resource") {
		return errdefs.WithHint(errdefs.New(errdefs.KindNotFound, "Argo CD is not installed on this target"), "the gitops profile installs it in labs")
	}
	if errdefs.IsNotFound(err) {
		return errdefs.Newf(errdefs.KindNotFound, "no Argo CD Application named %q", name)
	}
	return err
}

// trackingApp reads which Application manages an object. The annotation
// is "<app>:<group>/<kind>:<namespace>/<name>", where <app> is
// "<namespace>_<name>" for Applications outside Argo CD's namespace.
func trackingApp(u *unstructured.Unstructured) (ns, name string) {
	if id := u.GetAnnotations()["argocd.argoproj.io/tracking-id"]; id != "" {
		app, _, _ := strings.Cut(id, ":")
		if n, a, ok := strings.Cut(app, "_"); ok {
			return n, a
		}
		return "", app
	}
	return "", u.GetLabels()["app.kubernetes.io/instance"]
}

// controllerOwner returns an object's controlling owner, if it can be read.
func controllerOwner(ctx context.Context, env *Env, u *unstructured.Unstructured) *unstructured.Unstructured {
	for _, ref := range u.GetOwnerReferences() {
		if ref.Controller == nil || !*ref.Controller {
			continue
		}
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err != nil {
			return nil
		}
		m, err := env.Clients.Mapper.RESTMapping(schema.GroupKind{Group: gv.Group, Kind: ref.Kind}, gv.Version)
		if err != nil {
			return nil
		}
		owner, err := env.Clients.Dynamic.Resource(m.Resource).Namespace(u.GetNamespace()).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil
		}
		return owner
	}
	return nil
}

type appSourceInfo struct{ RepoURL, Path, TargetRevision, Chart string }

// appSource is an Application's Git source: spec.source, or the first Git
// source of a multi-source Application.
func appSource(u *unstructured.Unstructured) appSourceInfo {
	read := func(m map[string]any) appSourceInfo {
		s := func(k string) string { v, _ := m[k].(string); return v }
		return appSourceInfo{RepoURL: s("repoURL"), Path: s("path"), TargetRevision: s("targetRevision"), Chart: s("chart")}
	}
	if m, ok, _ := unstructured.NestedMap(u.Object, "spec", "source"); ok {
		return read(m)
	}
	srcs, _, _ := unstructured.NestedSlice(u.Object, "spec", "sources")
	var first appSourceInfo
	for i, s := range srcs {
		m, ok := s.(map[string]any)
		if !ok {
			continue
		}
		info := read(m)
		if i == 0 {
			first = info
		}
		if info.Chart == "" {
			return info
		}
	}
	return first
}

type deploy struct {
	Revision   string
	DeployedAt time.Time
	ID         int64
}

// appHistory is an Application's deploy history, newest first.
func appHistory(u *unstructured.Unstructured) []deploy {
	items, _, _ := unstructured.NestedSlice(u.Object, "status", "history")
	out := make([]deploy, 0, len(items))
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		d := deploy{}
		d.Revision, _ = m["revision"].(string)
		if d.Revision == "" {
			if revs, ok := m["revisions"].([]any); ok && len(revs) > 0 {
				d.Revision, _ = revs[0].(string)
			}
		}
		if s, ok := m["deployedAt"].(string); ok {
			d.DeployedAt, _ = time.Parse(time.RFC3339, s)
		}
		switch id := m["id"].(type) {
		case int64:
			d.ID = id
		case float64:
			d.ID = int64(id)
		case string:
			d.ID, _ = strconv.ParseInt(id, 10, 64)
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(x, y deploy) int {
		if c := y.DeployedAt.Compare(x.DeployedAt); c != 0 {
			return c
		}
		return int(y.ID - x.ID)
	})
	return out
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// gitHubRepo parses an Application's repository URL; GitHub hosts are
// decided later by GitHosting.
func gitHubRepo(repoURL string) (githost.Repo, bool) {
	r, err := githost.ParseRepoURL(repoURL)
	return r, err == nil
}

func proposePullRequestTool() *Tool {
	return &Tool{
		Name: "propose_pull_request",
		Description: "Propose a fix to a GitOps repository on GitHub as a pull request: replace one file's content on a new " +
			"branch and open a pull request against the base branch. For objects Argo CD manages, prefer this over patching " +
			"the cluster: Argo CD reverts direct changes. Give the complete new file content.",
		Parameters: object([]string{"repository", "path", "content", "title"}, map[string]any{
			"repository": strProp("Repository URL as gitops_changes reports it, or owner/name on github.com"),
			"path":       strProp("File path in the repository, e.g. apps/shop/deployment.yaml"),
			"content":    strProp("The complete new content of the file"),
			"title":      strProp("Pull request title, e.g. 'shop: roll the image back to v1'"),
			"body":       strProp("Pull request description: the problem, the evidence and why this fixes it"),
			"base":       strProp("Branch to merge into (default: the repository's default branch)"),
		}),
		Write: true, Plan: planPullRequest, Apply: applyPullRequest, Timeout: time.Minute,
	}
}

type pullRequestArgs struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Content    string `json:"content"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Base       string `json:"base"`
}

// pullRequestTarget checks the arguments and the token's access.
func pullRequestTarget(ctx context.Context, env *Env, args json.RawMessage) (pullRequestArgs, githost.Repo, *githost.Client, error) {
	var a pullRequestArgs
	if err := decode(args, &a); err != nil {
		return a, githost.Repo{}, nil, err
	}
	a.Path = strings.Trim(path.Clean("/"+strings.TrimSpace(a.Path)), "/")
	a.Title = strings.TrimSpace(a.Title)
	switch {
	case a.Path == "" || a.Path == ".":
		return a, githost.Repo{}, nil, errdefs.New(errdefs.KindInvalidArgument, "path must name a file in the repository")
	case a.Title == "":
		return a, githost.Repo{}, nil, errdefs.New(errdefs.KindInvalidArgument, "a title is required")
	case len(a.Content) > githost.MaxFileSize:
		return a, githost.Repo{}, nil, errdefs.Newf(errdefs.KindInvalidArgument, "the content is larger than %d bytes", githost.MaxFileSize)
	}
	var repo githost.Repo
	var err error
	if strings.Contains(a.Repository, "://") || strings.Contains(a.Repository, "@") {
		repo, err = githost.ParseRepoURL(a.Repository)
	} else {
		repo, err = githost.ParseRepo(githost.DefaultWeb, a.Repository)
	}
	if err != nil {
		return a, repo, nil, err
	}
	if env.Git == nil {
		return a, repo, nil, errdefs.New(errdefs.KindFailedPrecondition, "GitHub access is not available here")
	}
	c, ok, err := env.Git.GitHub(ctx, repo.Host())
	switch {
	case err != nil:
		return a, repo, nil, err
	case !ok:
		return a, repo, nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "%s is not a GitHub host hangar knows", repo.Host()),
			"connect it with 'hangar git login "+repo.Host()+"'")
	case c.Token == "":
		return a, repo, nil, errdefs.WithHint(errdefs.Newf(errdefs.KindUnauthenticated, "opening a pull request on %s needs a token", repo.Host()),
			"store one with 'hangar git login "+repo.Host()+"' (Contents and Pull requests: write)")
	}
	info, err := c.Repo(ctx, repo)
	if err != nil {
		return a, repo, nil, err
	}
	if !info.Permissions.Push {
		return a, repo, nil, errdefs.WithHint(errdefs.Newf(errdefs.KindPermissionDenied, "the token cannot push to %s", repo.FullName()),
			"give it Contents and Pull requests: write on the repository")
	}
	if a.Base == "" {
		a.Base = info.DefaultBranch
	}
	return a, repo, c, nil
}

func planPullRequest(ctx context.Context, env *Env, args json.RawMessage) (*Proposal, error) {
	a, repo, c, err := pullRequestTarget(ctx, env, args)
	if err != nil {
		return nil, err
	}
	var before string
	cur, err := c.File(ctx, repo, a.Path, a.Base)
	switch {
	case err == nil:
		before = string(cur.Content)
	case errdefs.IsNotFound(err):
	default:
		return nil, err
	}
	if before == a.Content {
		return nil, errdefs.Newf(errdefs.KindInvalidArgument, "%s already has this content on %s", a.Path, a.Base)
	}
	if err := checkYAML(a.Path, a.Content); err != nil {
		return nil, err
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(before), B: difflib.SplitLines(a.Content),
		FromFile: "a/" + a.Path, ToFile: "b/" + a.Path, Context: 3,
	})
	if err != nil {
		return nil, err
	}
	return &Proposal{
		Summary:  fmt.Sprintf("Open a pull request on %s into %s: %s", repo.FullName(), a.Base, a.Title),
		Diff:     truncateString(diff, maxProposeDiff),
		Rollback: "Close the pull request and delete its hangar/ branch; nothing changes until someone merges it.",
	}, nil
}

func applyPullRequest(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	a, repo, c, err := pullRequestTarget(ctx, env, args)
	if err != nil {
		return "", err
	}
	if err := checkYAML(a.Path, a.Content); err != nil {
		return "", err
	}
	base, err := c.BranchSHA(ctx, repo, a.Base)
	if err != nil {
		return "", err
	}
	var blob string
	if cur, err := c.File(ctx, repo, a.Path, a.Base); err == nil {
		blob = cur.SHA
	} else if !errdefs.IsNotFound(err) {
		return "", err
	}
	sum := sha256.Sum256([]byte(a.Path + "\x00" + a.Content + "\x00" + time.Now().String()))
	branch := "hangar/" + branchSlug(a.Title) + "-" + hex.EncodeToString(sum[:3])
	if err := c.CreateBranch(ctx, repo, branch, base); err != nil {
		return "", err
	}
	if _, err := c.PutFile(ctx, repo, githost.FileChange{Path: a.Path, Content: []byte(a.Content), Message: a.Title, Branch: branch, SHA: blob}); err != nil {
		return "", err
	}
	body := strings.TrimSpace(a.Body)
	if body != "" {
		body += "\n\n"
	}
	body += "---\nProposed by hangar's AI agent and approved in hangar. Nothing changes until this pull request is merged."
	pr, err := c.CreatePull(ctx, repo, githost.NewPull{Title: a.Title, Body: body, Head: branch, Base: a.Base})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("opened pull request #%d on %s: %s (branch %s)", pr.Number, repo.FullName(), pr.HTMLURL, branch), nil
}

var nonBranch = regexp.MustCompile(`[^a-z0-9]+`)

func branchSlug(title string) string {
	s := strings.Trim(nonBranch.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return or(s, "fix")
}

// checkYAML refuses YAML files that do not parse, document by document.
func checkYAML(name, content string) error {
	if ext := strings.ToLower(path.Ext(name)); ext != ".yaml" && ext != ".yml" {
		return nil
	}
	for i, doc := range regexp.MustCompile(`(?m)^---\s*$`).Split(content, -1) {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		if _, err := yaml.YAMLToJSON([]byte(doc)); err != nil {
			return errdefs.Newf(errdefs.KindInvalidArgument, "%s: document %d is not valid YAML: %v", name, i+1, err)
		}
	}
	return nil
}
