package web

import (
	"net/http"
	"net/http/pprof" //nolint:gosec // mounted only on the private mux and only with Options.Pprof
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// Handler returns the dashboard's HTTP handler. Requests pass, in order:
// panic recovery, the access log, security headers and the Host check;
// everything but health checks, sign-in and static assets also needs a
// session, and writes must come from the dashboard's own origin.
func (s *Server) Handler() http.Handler {
	cop := http.NewCrossOriginProtection()
	public := http.NewServeMux()
	public.HandleFunc("GET /healthz", s.healthz)
	public.HandleFunc("GET /readyz", s.readyz)
	public.HandleFunc("GET /login", s.login)
	public.HandleFunc("POST /login", s.redeemLogin)
	public.HandleFunc("POST "+LoginLinkPath, s.loginLink)
	public.Handle("POST /logout", cop.Handler(http.HandlerFunc(s.logout)))
	public.Handle("GET /static/", s.assets)
	public.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.assets.URL("favicon.svg"), http.StatusMovedPermanently)
	})

	private := http.NewServeMux()
	s.routes(private)
	if s.opts.Pprof {
		private.HandleFunc("GET /debug/pprof/", pprof.Index)
		private.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
		private.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
		private.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
		private.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	}
	public.Handle("/", s.requireSession(cop.Handler(limitBody(private))))

	return s.recoverPanics(s.accessLog(s.securityHeaders(s.checkHost(public))))
}

// routes registers the signed-in pages, actions and streams.
func (s *Server) routes(m *http.ServeMux) {
	get := func(p string, h http.HandlerFunc) { m.HandleFunc("GET "+p, h) }
	post := func(p string, h http.HandlerFunc) { m.HandleFunc("POST "+p, h) }
	// actions routes POST prefix/NAME for each listed action only, so an
	// unknown action is a 404 rather than whatever a handler defaults to.
	actions := func(prefix string, h http.HandlerFunc, names ...string) {
		for _, a := range names {
			post(prefix+"/"+a, func(w http.ResponseWriter, r *http.Request) {
				r.SetPathValue("action", a)
				h(w, r)
			})
		}
	}

	// Shell
	get("/{$}", s.overviewPage)
	post("/context", s.setContext)
	get("/about", s.aboutPage)

	// Labs
	get("/labs", s.labsPage)
	get("/labs/new", s.wizard)
	post("/labs/new", s.createLab)
	post("/labs/new/preview", s.wizardPreview)
	get("/labs/{name}", s.labPage)
	get("/labs/{name}/{tab}", s.labPage)
	actions("/labs/{name}", s.labAction, "up", "down", "resume")
	post("/labs/{name}/plan", s.planLab)
	get("/labs/{name}/destroy", s.destroyConfirm)
	post("/labs/{name}/destroy", s.destroyLab)
	get("/labs/{name}/creds/{module}/{endpoint}", s.creds)
	post("/labs/{name}/blueprint", s.saveBlueprint)
	post("/labs/{name}/blueprint/validate", s.validateBlueprint)
	get("/labs/{name}/blueprint/backups/{backup}", s.blueprintBackup)
	post("/labs/{name}/blueprint/restore", s.restoreBlueprint)

	// AIOps
	get("/problems", s.problemsPage)
	post("/problems/scan", s.scan)
	get("/problems/{id}", s.problemPage)
	post("/problems/{id}/close", s.closeProblem)
	get("/problems/{id}/investigate", s.investigateModal)
	post("/problems/{id}/investigate", s.investigate)
	get("/problems/{id}/postmortem", s.postmortem)
	get("/approvals", s.approvalsPage)
	actions("/approvals/{id}", s.approvalAction, "approve", "deny")
	get("/audit", s.auditPage)
	get("/ask", s.askPage)
	post("/ask", s.ask)
	get("/ask/{id}", s.askPage)
	post("/ask/{id}/delete", s.deleteConversation)

	// Platform
	get("/cloudrun", s.cloudRunPage)
	get("/cloudrun/deploy", s.cloudRunDeployModal)
	post("/cloudrun/deploy", s.cloudRunDeploy)
	post("/cloudrun/{ns}/{name}/delete", s.cloudRunDelete)
	get("/gcp", s.gcpPage)
	actions("/gcp/forward", s.gcpForward, "start", "stop")
	get("/iac", s.iacPage)
	actions("/iac", s.iacRun, "init", "plan")
	get("/catalog", s.catalogPage)
	get("/catalog/{module}", s.moduleDrawer)

	// Integrations
	get("/settings/ai", s.providersPage)
	post("/settings/ai", s.saveProvider)
	get("/settings/ai/new", s.providerForm)
	get("/settings/ai/{name}/edit", s.providerForm)
	get("/settings/ai/{name}/login", s.providerLoginModal)
	get("/settings/ai/{name}/models", s.providerModels)
	post("/settings/ai/{name}/test", s.testProvider)
	actions("/settings/ai/{name}", s.providerAction, "default", "remove", "model", "login")
	get("/settings/notifications", s.channelsPage)
	post("/settings/notifications", s.saveChannel)
	get("/settings/notifications/new", s.channelForm)
	get("/settings/notifications/{name}/edit", s.channelForm)
	get("/settings/notifications/{name}/login", s.channelLoginModal)
	post("/settings/notifications/{name}/test", s.testChannel)
	actions("/settings/notifications/{name}", s.channelAction, "remove", "login")
	get("/settings/clusters", s.clustersPage)
	post("/settings/clusters", s.attach)
	get("/settings/clusters/new", s.attachForm)
	actions("/settings/clusters/{name}", s.clusterAction, "detach", "policy")
	get("/settings/git", s.gitPage)
	get("/settings/git/new", s.gitHostForm)
	post("/settings/git", s.saveGitHost)
	post("/settings/git/{host}/test", s.testGitHost)
	actions("/settings/git/{host}", s.gitHostAction, "remove")
	s.mcpRoutes(get, post, actions)

	// System
	get("/jobs", s.jobsPage)
	post("/jobs/prune", s.pruneJobs)
	get("/jobs/{id}", s.jobPage)
	post("/jobs/{id}/cancel", s.cancelJob)
	get("/console", s.consolePage)
	post("/console/run", s.consoleRun)
	get("/doctor", s.doctorPage)
	get("/certificates", s.certificatesPage)
	actions("/certificates", s.trustCA, "trust", "untrust")
	get("/server", s.serverPage)
	get("/server/logs", s.serverLogs)
	actions("/server", s.serviceAction, "install", "uninstall", "start", "stop")
	get("/settings/config", s.configPage)
	post("/settings/config", s.saveConfig)
	post("/settings/config/validate", s.validateConfig)
	post("/settings/config/general", s.saveGeneral)
	get("/settings/config/backups/{backup}", s.configBackup)
	post("/settings/config/restore", s.restoreConfig)

	// Streams
	get("/events/live", s.liveEvents)
	get("/events/jobs/{id}", s.jobEvents)
	get("/events/chat/{job}", s.chatEvents)

	// JSON API
	get("/api/v1/session", s.session)
	get("/api/v1/palette", s.palette)
	get("/api/v1/commands", s.commandsJSON)
	get("/api/v1/labs", s.apiLabs)
	get("/api/v1/labs/{name}", s.apiLab)
	get("/api/v1/jobs/{id}", s.apiJob)
	get("/api/v1/problems", s.apiProblems)

	m.HandleFunc("/", s.notFound)
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	err := errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "nothing at %s", r.URL.Path), "use the sidebar, or press ⌘K to search")
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/"):
		s.writeJSON(w, r, nil, err)
	case strings.HasPrefix(r.URL.Path, "/events/"):
		http.NotFound(w, r)
	default:
		s.fail(w, r, err)
	}
}

// limitBody bounds request bodies; blueprint and config editors post whole
// files, which stay far below the limit.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// logout ends the session.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	name := s.cookie
	if c, err := r.Cookie(name); err == nil {
		delete(s.sessions, c.Value)
	}
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(0, 0), HttpOnly: true, SameSite: http.SameSiteLaxMode}) //nolint:gosec // loopback HTTP, see startSession
	w.Header().Set("Cache-Control", "no-store")
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.render(w, r, http.StatusOK, views.SignedOut(s.basePage("Signed out"), "You signed out. Open a new sign-in link to come back."))
}
