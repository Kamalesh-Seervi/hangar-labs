package app

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/githost"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
)

// Where a Git host's token comes from.
const (
	GitTokenKeychain = "keychain"
	GitTokenEnv      = "env"
	// GitTokenGH is the GitHub CLI's login (gh auth token).
	GitTokenGH   = "gh"
	GitTokenNone = "none"
)

// DefaultGitHost is github.com.
const DefaultGitHost = "github.com"

// ghTimeout bounds asking the GitHub CLI for its token.
const ghTimeout = 5 * time.Second

// NormalizeGitHost reads a host as users type it: "github.com",
// "https://github.example.com" or "ghe.corp.example:8443"; empty is
// github.com.
func NormalizeGitHost(s string) (string, error) {
	web, err := githost.NormalizeWeb(s)
	if err != nil {
		return "", err
	}
	host := githost.HostOf(web)
	if !githost.ValidHost(host) {
		return "", errdefs.Newf(errdefs.KindInvalidArgument, "%q is not a host name such as github.com", s)
	}
	return host, nil
}

// GitToken returns a host's token and where it came from: the configured
// reference, else the GitHub CLI's login for the host, else none (an empty
// token: public repositories only).
func (a *App) GitToken(ctx context.Context, host string) (token, source string, err error) {
	if h, ok := a.Config().Git.Hosts[host]; ok && h.TokenRef != "" {
		scheme, _, _ := config.ParseSecretRef(h.TokenRef)
		v, err := a.Secrets().Resolve(ctx, h.TokenRef)
		if err != nil {
			return "", scheme, errdefs.WithHint(err, "store a token with 'hangar git login "+host+"'")
		}
		return v, scheme, nil
	}
	if t := a.ghToken(ctx, host); t != "" {
		return t, GitTokenGH, nil
	}
	return "", GitTokenNone, nil
}

// ghToken asks the GitHub CLI for its token for host, if gh is installed
// and signed in there.
func (a *App) ghToken(ctx context.Context, host string) string {
	run := a.Exec()
	if _, err := run.LookPath("gh"); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, ghTimeout)
	defer cancel()
	res, err := run.Run(ctx, execx.Cmd{Name: "gh", Args: []string{"auth", "token", "--hostname", host}})
	if err != nil {
		return ""
	}
	t := strings.TrimSpace(string(res.Stdout))
	if strings.ContainsAny(t, " \t\r\n") {
		return ""
	}
	return t
}

// GitClient returns a client for a host with its token; without a token
// the client is anonymous.
func (a *App) GitClient(ctx context.Context, host string) (*githost.Client, string, error) {
	token, source, err := a.GitToken(ctx, host)
	if err != nil {
		return nil, source, err
	}
	c := githost.New(githost.WebOf(host), token)
	if h := a.Config().Git.Hosts[host]; h.APIURL != "" {
		c.API = h.APIURL
	}
	c.UserAgent = "hangar/" + version.Get().Version
	return c, source, nil
}

// GitHostView describes a GitHub host hangar can use.
type GitHostView struct {
	Host string `json:"host"`
	URL  string `json:"url"`
	// TokenRef is the configured reference, if any.
	TokenRef string `json:"tokenRef,omitempty"`
	// Source is where the token comes from: keychain, env, gh or none.
	Source string `json:"source"`
	// Error says why a configured token cannot be read.
	Error string `json:"error,omitempty"`
	// Configured is set for hosts in config.yaml.
	Configured bool `json:"configured"`
	// Labs read their repositories from the host.
	Labs []string `json:"labs,omitempty"`
}

// GitHosts lists the configured hosts, github.com, and the hosts labs use.
func (a *App) GitHosts(ctx context.Context) []GitHostView {
	cfg := a.Config()
	hosts := map[string]*GitHostView{}
	add := func(host string) *GitHostView {
		if v, ok := hosts[host]; ok {
			return v
		}
		v := &GitHostView{Host: host, URL: githost.WebOf(host)}
		hosts[host] = v
		return v
	}
	add(DefaultGitHost)
	for host, h := range cfg.Git.Hosts {
		v := add(host)
		v.Configured, v.TokenRef = true, h.TokenRef
	}
	if db, err := a.DB(ctx); err == nil {
		if recs, err := lab.NewStore(db).List(ctx); err == nil {
			for i := range recs {
				if g := recs[i].Spec.Spec.Git; g.GitHub() {
					v := add(githost.HostOf(g.Web()))
					v.Labs = append(v.Labs, recs[i].Name)
				}
			}
		}
	}
	out := make([]GitHostView, 0, len(hosts))
	names := make([]string, 0, len(hosts))
	for host := range hosts {
		names = append(names, host)
	}
	slices.Sort(names)
	for _, host := range names {
		v := hosts[host]
		_, source, err := a.GitToken(ctx, host)
		v.Source = source
		if err != nil {
			v.Error = err.Error()
		}
		slices.Sort(v.Labs)
		out = append(out, *v)
	}
	return out
}

// GitLogin stores a host's token in the keychain and references it from
// config.yaml.
func (a *App) GitLogin(ctx context.Context, host, token string) (string, error) {
	host, err := NormalizeGitHost(host)
	if err != nil {
		return "", err
	}
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", errdefs.New(errdefs.KindInvalidArgument, "the token must be a single word")
	}
	entry := githost.SecretName(host)
	if err := a.Secrets().Set(ctx, entry, token); err != nil {
		return "", err
	}
	ref := "keychain:" + entry
	return ref, a.SetGitTokenRef(host, ref)
}

// SetGitTokenRef points a host at a token reference ("env:VAR" or
// "keychain:name"); an empty reference falls back to the GitHub CLI.
func (a *App) SetGitTokenRef(host, ref string) error {
	host, err := NormalizeGitHost(host)
	if err != nil {
		return err
	}
	if _, _, err := config.ParseSecretRef(ref); err != nil {
		return errdefs.Wrap(errdefs.KindInvalidArgument, err)
	}
	_, err = a.cfg.Update(func(c *config.Config) error {
		if c.Git.Hosts == nil {
			c.Git.Hosts = map[string]config.GitHostConfig{}
		}
		h := c.Git.Hosts[host]
		h.TokenRef = ref
		c.Git.Hosts[host] = h
		return nil
	})
	return err
}

// RemoveGitHost forgets a host and deletes the keychain entry hangar made
// for it.
func (a *App) RemoveGitHost(ctx context.Context, host string) error {
	host, err := NormalizeGitHost(host)
	if err != nil {
		return err
	}
	h, ok := a.Config().Git.Hosts[host]
	if !ok {
		return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "Git host %s is not configured", host), "list hosts with 'hangar git list'")
	}
	if _, err := a.cfg.Update(func(c *config.Config) error {
		delete(c.Git.Hosts, host)
		return nil
	}); err != nil {
		return err
	}
	if h.TokenRef == "keychain:"+githost.SecretName(host) {
		return a.Secrets().Delete(ctx, githost.SecretName(host))
	}
	return nil
}

// GitHostCheck is the result of TestGitHost.
type GitHostCheck struct {
	Host   string `json:"host"`
	Source string `json:"source"`
	// Login is the token's account; empty without a token.
	Login         string       `json:"login,omitempty"`
	Scopes        []string     `json:"scopes,omitempty"`
	RateLimit     int          `json:"rateLimit,omitempty"`
	RateRemaining int          `json:"rateRemaining,omitempty"`
	Repos         []RepoAccess `json:"repos,omitempty"`
}

// RepoAccess is what the host's token may do with a repository.
type RepoAccess struct {
	Repo          string `json:"repo"`
	URL           string `json:"url,omitempty"`
	Private       bool   `json:"private,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	Read          bool   `json:"read"`
	// Write allows opening pull requests.
	Write bool   `json:"write"`
	Error string `json:"error,omitempty"`
}

// maxCheckedRepos bounds the repositories one check reads.
const maxCheckedRepos = 50

// TestGitHost signs in to a host and checks access to repositories
// ("owner/name" or URLs on the host).
func (a *App) TestGitHost(ctx context.Context, host string, repos []string) (GitHostCheck, error) {
	host, err := NormalizeGitHost(host)
	if err != nil {
		return GitHostCheck{}, err
	}
	c, source, err := a.GitClient(ctx, host)
	if err != nil {
		return GitHostCheck{Host: host, Source: source}, err
	}
	res := GitHostCheck{Host: host, Source: source}
	if c.Token != "" {
		v, err := c.Viewer(ctx)
		if err != nil {
			return res, err
		}
		res.Login, res.Scopes, res.RateLimit, res.RateRemaining = v.Login, v.Scopes, v.RateLimit, v.RateRemaining
	}
	if len(repos) > maxCheckedRepos {
		repos = repos[:maxCheckedRepos]
	}
	for _, ref := range repos {
		ra := RepoAccess{Repo: ref}
		r, err := githost.ParseRepo(githost.WebOf(host), ref)
		if err != nil {
			ra.Error = err.Error()
			res.Repos = append(res.Repos, ra)
			continue
		}
		ra.Repo, ra.URL = r.FullName(), r.URL()
		info, err := c.Repo(ctx, r)
		if err != nil {
			ra.Error = err.Error()
			if hints := errdefs.Hints(err); len(hints) > 0 {
				ra.Error += " (" + strings.Join(hints, "; ") + ")"
			}
		} else {
			ra.Private, ra.DefaultBranch = info.Private, info.DefaultBranch
			// Anonymous reads of public repositories report no permissions.
			ra.Read = info.Permissions.Pull || !info.Private
			ra.Write = info.Permissions.Push
		}
		res.Repos = append(res.Repos, ra)
	}
	return res, nil
}

// LabGitRepos returns the GitHub host and repositories of a lab's blueprint.
func (a *App) LabGitRepos(ctx context.Context, name string) (host string, repos []string, err error) {
	db, err := a.DB(ctx)
	if err != nil {
		return "", nil, err
	}
	rec, err := lab.NewStore(db).Get(ctx, name)
	if err != nil {
		return "", nil, err
	}
	g := rec.Spec.Spec.Git
	if !g.GitHub() {
		return "", nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "lab %s keeps its repositories in Gitea", name),
			"set spec.git.provider: github in its blueprint to use GitHub")
	}
	return githost.HostOf(g.Web()), g.Repos, nil
}

// GitHub returns a client for a GitHub host the agent may read, or ok=false
// for other hosts (an in-lab Gitea, GitLab): github.com, configured hosts
// and hosts that labs read from count as GitHub.
func (a *App) GitHub(ctx context.Context, host string) (*githost.Client, bool, error) {
	host = strings.ToLower(host)
	if !a.knownGitHost(ctx, host) {
		return nil, false, nil
	}
	c, _, err := a.GitClient(ctx, host)
	if err != nil {
		return nil, true, err
	}
	return c, true, nil
}

func (a *App) knownGitHost(ctx context.Context, host string) bool {
	if host == DefaultGitHost {
		return true
	}
	if _, ok := a.Config().Git.Hosts[host]; ok {
		return true
	}
	db, err := a.DB(ctx)
	if err != nil {
		return false
	}
	recs, err := lab.NewStore(db).List(ctx)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(recs, func(r lab.Record) bool {
		return r.Spec.Spec.Git.GitHub() && githost.HostOf(r.Spec.Spec.Git.Web()) == host
	})
}
