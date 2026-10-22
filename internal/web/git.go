package web

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// gitSourceText describes where a host's token comes from.
func gitSourceText(h app.GitHostView) string {
	switch h.Source {
	case app.GitTokenKeychain:
		return "keychain"
	case app.GitTokenEnv:
		return "$" + strings.TrimPrefix(h.TokenRef, "env:")
	case app.GitTokenGH:
		return "GitHub CLI login"
	}
	return "no token: public repositories only"
}

var nonDOM = regexp.MustCompile(`[^a-z0-9-]+`)

func (s *Server) gitPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var v views.GitPageView
	for _, h := range s.app.GitHosts(ctx) {
		var repos []string
		for _, l := range h.Labs {
			if _, rs, err := s.app.LabGitRepos(ctx, l); err == nil {
				for _, repo := range rs {
					if !slices.Contains(repos, repo) {
						repos = append(repos, repo)
					}
				}
			}
		}
		v.Hosts = append(v.Hosts, views.GitHostCard{
			ID: nonDOM.ReplaceAllString(h.Host, "-"), Host: h.Host, URL: h.URL,
			Source: h.Source, SourceText: gitSourceText(h), TokenRef: h.TokenRef, Error: h.Error,
			Configured: h.Configured, Labs: h.Labs, Repos: strings.Join(repos, ", "),
		})
	}
	s.render(w, r, http.StatusOK, views.GitPage(s.page(r, "Git hosting", "git"), v))
}

func (s *Server) gitHostForm(w http.ResponseWriter, r *http.Request) {
	f := views.GitHostForm{Host: strings.TrimSpace(r.FormValue("host"))}
	if f.Host == "" {
		f.Host = app.DefaultGitHost
	}
	if h, ok := s.app.Config().Git.Hosts[f.Host]; ok && strings.HasPrefix(h.TokenRef, "env:") {
		f.Mode, f.Env = "env", strings.TrimPrefix(h.TokenRef, "env:")
	}
	s.render(w, r, http.StatusOK, views.GitHostModal(f))
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (s *Server) saveGitHost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f := views.GitHostForm{Host: strings.TrimSpace(r.PostFormValue("host")), Mode: r.PostFormValue("mode"), Env: strings.TrimSpace(r.PostFormValue("env"))}
	host, err := app.NormalizeGitHost(f.Host)
	if err == nil {
		switch token := strings.TrimSpace(r.PostFormValue("token")); {
		case f.Mode == "env" && !envNameRE.MatchString(f.Env):
			err = errdefs.Newf(errdefs.KindInvalidArgument, "%q is not an environment variable name", f.Env)
		case f.Mode == "env":
			err = s.app.SetGitTokenRef(host, "env:"+f.Env)
		case token != "":
			_, err = s.app.GitLogin(ctx, host, token)
		default:
			// No token: the host uses the GitHub CLI's login, if any.
			err = s.app.SetGitTokenRef(host, "")
		}
	}
	s.audit(ctx, "", "git.host.save", map[string]any{"host": f.Host, "mode": f.Mode}, err)
	if err != nil {
		f.Error, f.Hints = err.Error(), errdefs.Hints(err)
		s.render(w, r, http.StatusOK, views.GitHostModal(f))
		return
	}
	setToast(w, toast{Level: "ok", Title: "Connected " + host, Message: "Run Apply on labs that read from it so Argo CD gets the token."})
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusOK)
}

// maxTestRepos bounds the repositories one dashboard check reads.
const maxTestRepos = 20

func (s *Server) testGitHost(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	repos := strings.FieldsFunc(r.PostFormValue("repos"), func(c rune) bool { return c == ',' || c == ' ' || c == '\n' || c == '\t' || c == '\r' })
	if len(repos) > maxTestRepos {
		repos = repos[:maxTestRepos]
	}
	res, err := s.app.TestGitHost(r.Context(), host, repos)
	v := views.GitTestView{Host: res.Host, Login: res.Login, Source: res.Source, RateLimit: res.RateLimit, RateRemaining: res.RateRemaining}
	if err != nil {
		v.Error, v.Hints = err.Error(), errdefs.Hints(err)
	}
	for _, ra := range res.Repos {
		v.Repos = append(v.Repos, views.GitRepoAccess{Repo: ra.Repo, URL: ra.URL, DefaultBranch: ra.DefaultBranch, Error: ra.Error, Read: ra.Read, Write: ra.Write, Private: ra.Private})
	}
	s.render(w, r, http.StatusOK, views.GitTestResult(v))
}

func (s *Server) gitHostAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	host := r.PathValue("host")
	var err error
	switch r.PathValue("action") {
	case "remove":
		err = s.app.RemoveGitHost(ctx, host)
	default:
		http.NotFound(w, r)
		return
	}
	s.audit(ctx, "", "git.host."+r.PathValue("action"), map[string]any{"host": host}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Removed " + host}, "refresh")
}
