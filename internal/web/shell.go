package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os/user"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/a-h/templ"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/version"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/web/views"
)

// ctxCookie remembers the lab the dashboard works on.
const ctxCookie = "hangar_lab"

// page builds the shell data for a signed-in page.
func (s *Server) page(r *http.Request, title, active string, crumbs ...views.Crumb) views.Page {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	p := s.basePage(title)
	p.Active = active
	p.Crumbs = crumbs
	p.Server = views.ServerBadge{Mode: s.opts.Mode}
	p.Counts = s.counts(ctx)
	p.Ctx = s.contextView(ctx, r)
	p.Path = r.URL.RequestURI()
	if err := s.app.ConfigStore().LoadError(); err != nil {
		p.Banners = append(p.Banners, views.Banner{Level: "warn", Title: "config.yaml has errors.", Text: err.Error() + " The last valid configuration stays in use."})
	}
	return p
}

// basePage is the minimal page data, for pages outside the shell.
func (s *Server) basePage(title string) views.Page {
	return views.Page{Title: title, Version: version.Get().Version, Asset: s.assets.URL}
}

// counts reads the live numbers; failures leave them at zero.
func (s *Server) counts(ctx context.Context) views.NavCounts {
	var c views.NavCounts
	db, err := s.app.DB(ctx)
	if err != nil {
		return c
	}
	r := db.Reader()
	_ = r.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(severity = 'critical'), 0) FROM problems WHERE status IN ('open', 'analyzing', 'rca-ready')`).Scan(&c.Problems, &c.Critical)
	_ = r.QueryRowContext(ctx, `SELECT COUNT(*) FROM approvals WHERE status = 'pending'`).Scan(&c.Approvals)
	_ = r.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE status IN ('pending', 'running')`).Scan(&c.Jobs)
	return c
}

// contextView lists labs and attached clusters for the context switcher.
func (s *Server) contextView(ctx context.Context, r *http.Request) views.ContextView {
	var v views.ContextView
	labs := s.labs(ctx)
	current := s.currentLabName(r, labs)
	for i := range labs {
		l := &labs[i]
		v.Labs = append(v.Labs, views.ContextOption{Name: l.Name, Status: string(l.Status)})
		if l.Name == current {
			v.Current, v.Status = l.Name, string(l.Status)
		}
	}
	for _, name := range sortedKeys(s.app.Config().Targets) {
		v.Targets = append(v.Targets, views.ContextOption{Name: name, Status: string(s.app.Config().Targets[name].DataPolicy)})
	}
	return v
}

func (s *Server) labs(ctx context.Context) []lab.Record {
	st, err := s.labStore(ctx)
	if err != nil {
		return nil
	}
	labs, err := st.List(ctx)
	if err != nil {
		return nil
	}
	return labs
}

// currentLabName is the lab chosen in the context switcher, else the first
// running lab, else the first lab.
func (s *Server) currentLabName(r *http.Request, labs []lab.Record) string {
	if q := r.URL.Query().Get("lab"); q != "" {
		return q
	}
	if c, err := r.Cookie(s.ctxCookieName()); err == nil {
		for i := range labs {
			if labs[i].Name == c.Value {
				return c.Value
			}
		}
	}
	for i := range labs {
		if labs[i].Status == lab.StatusReady || labs[i].Status == lab.StatusDegraded {
			return labs[i].Name
		}
	}
	if len(labs) > 0 {
		return labs[0].Name
	}
	return ""
}

func (s *Server) ctxCookieName() string { return ctxCookie + "_" + s.port }

// currentLab resolves the lab a page works on.
func (s *Server) currentLab(r *http.Request) (string, error) {
	name := s.currentLabName(r, s.labs(r.Context()))
	if name == "" {
		return "", errdefs.WithHint(errdefs.New(errdefs.KindNotFound, "there is no lab yet"), "create one under Labs → New lab")
	}
	return name, nil
}

// setContext switches the lab the dashboard works on.
func (s *Server) setContext(w http.ResponseWriter, r *http.Request) {
	name := r.PostFormValue("lab")
	if !config.ValidName(name) && name != "" {
		s.fail(w, r, errdefs.Newf(errdefs.KindInvalidArgument, "invalid lab name %q", name))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: s.ctxCookieName(), Value: name, Path: "/", MaxAge: 365 * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteLaxMode}) //nolint:gosec // loopback HTTP, see startSession
	next := safeNext(r.PostFormValue("next"))
	if next == "/" || next == "" {
		next = "/labs/" + url.PathEscape(name)
	}
	s.redirect(w, r, next)
}

// safeNext accepts only local paths for redirects.
func safeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return "/"
	}
	return next
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, c templ.Component) {
	var buf bytes.Buffer
	if err := c.Render(r.Context(), &buf); err != nil {
		s.log.Error("rendering page", "path", r.URL.Path, "err", err)
		http.Error(w, "rendering failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func isHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// toast is a notification shown by app.js.
type toast struct {
	Level   string   `json:"level"`
	Title   string   `json:"title"`
	Message string   `json:"message,omitempty"`
	Hints   []string `json:"hints,omitempty"`
}

// setToast asks the browser to show a toast after this response.
func setToast(w http.ResponseWriter, t toast) {
	b, _ := json.Marshal(map[string]toast{"hangar:toast": t})
	w.Header().Set("HX-Trigger", string(b))
}

// fail reports an error: as a toast (and no swap) for htmx requests, as a
// full page otherwise.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	status := errdefs.HTTPStatus(err)
	if status >= 500 && !errors.Is(err, context.Canceled) {
		s.log.Warn("request failed", "path", r.URL.Path, "err", err)
	}
	if isHTMX(r) {
		setToast(w, toast{Level: "bad", Title: errTitle(status), Message: err.Error(), Hints: errdefs.Hints(err)})
		w.Header().Set("HX-Reswap", "none")
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	s.render(w, r, status, views.ErrorPage(s.page(r, "Error", ""), status, errTitle(status), err.Error(), errdefs.Hints(err)))
}

func errTitle(status int) string {
	switch status {
	case http.StatusNotFound:
		return "Not found"
	case http.StatusConflict:
		return "Conflict"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "Check the input"
	case http.StatusForbidden:
		return "Not allowed"
	case http.StatusServiceUnavailable:
		return "Unavailable"
	case http.StatusGatewayTimeout:
		return "Timed out"
	}
	return http.StatusText(status)
}

// done answers a successful htmx action with a toast and, optionally, a
// redirect or a refresh of the page.
func (s *Server) done(w http.ResponseWriter, r *http.Request, t toast, redirect string) {
	if t.Level == "" {
		t.Level = "ok"
	}
	if !isHTMX(r) {
		if redirect == "" {
			redirect = safeNext(r.FormValue("next"))
		}
		http.Redirect(w, r, redirect, http.StatusSeeOther)
		return
	}
	setToast(w, t)
	switch redirect {
	case "":
		w.Header().Set("HX-Reswap", "none")
	case "refresh":
		w.Header().Set("HX-Refresh", "true")
	default:
		w.Header().Set("HX-Location", redirect)
	}
	w.WriteHeader(http.StatusOK)
}

// redirect sends the browser to target, with HX-Redirect for htmx requests.
func (s *Server) redirect(w http.ResponseWriter, r *http.Request, target string) {
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) labStore(ctx context.Context) (*lab.Store, error) {
	db, err := s.app.DB(ctx)
	if err != nil {
		return nil, err
	}
	return lab.NewStore(db), nil
}

func (s *Server) writeJSON(w http.ResponseWriter, r *http.Request, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(errdefs.HTTPStatus(err))
		_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "hints": errdefs.Hints(err)})
		return
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		s.log.Debug("writing JSON", "path", r.URL.Path, "err", err)
	}
}

// actor names the dashboard user in audit entries and approvals.
func actor() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return "dashboard:" + u.Username
	}
	return "dashboard"
}

// audit records a change made from the dashboard.
func (s *Server) audit(ctx context.Context, target, action string, args map[string]any, err error) {
	_, as, serr := s.app.AIOpsStores(ctx)
	if serr != nil {
		return
	}
	raw, _ := json.Marshal(args)
	outcome, detail := "ok", ""
	if err != nil {
		outcome, detail = "error", err.Error()
	}
	as.Record(context.WithoutCancel(ctx), actor(), target, action, raw, outcome, detail)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// singleflight runs at most one call per key at a time; concurrent callers
// get ErrBusy.
type singleflight struct {
	mu      sync.Mutex
	running map[string]bool
}

var errBusy = errdefs.New(errdefs.KindConflict, "already running")

func (g *singleflight) do(key string, fn func() error) error {
	g.mu.Lock()
	if g.running == nil {
		g.running = map[string]bool{}
	}
	if g.running[key] {
		g.mu.Unlock()
		return errdefs.WithHint(errBusy, "wait for the running one to finish")
	}
	g.running[key] = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.running, key)
		g.mu.Unlock()
	}()
	return fn()
}
