// Package web serves hangar's dashboard: server-rendered HTML (templ) made
// interactive with htmx, plus live job logs over Server-Sent Events.
//
// Security model (local single-user tool): the server binds to loopback only,
// rejects non-loopback Host headers (DNS rebinding), requires a session
// cookie obtained through a secret login URL (its token lives in a 0600 file
// in the run directory and changes on every start), blocks cross-origin
// writes with http.CrossOriginProtection and sends a strict Content Security
// Policy.
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

const (
	sessionCookie = "hangar_session"
	sessionTTL    = 7 * 24 * time.Hour
	maxSessions   = 32
	loginLinkTTL  = 2 * time.Minute
	maxLoginLinks = 16
	maxBodyBytes  = 1 << 20
)

// LoginLinkPath mints single-use sign-in links; it takes the server token as
// a bearer token.
const LoginLinkPath = "/api/v1/login-links"

// csp allows only same-origin scripts and styles: no inline code, no eval.
const csp = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; " +
	"connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// Options tune the server.
type Options struct {
	// Pprof mounts net/http/pprof under /debug/pprof/ (sign-in required).
	Pprof bool
	// Mode says how the server runs: "foreground" (hangar ui) or "service".
	Mode string
	// Service manages the background service (nil hides those controls).
	Service ServiceControl
	// Commands describes the CLI for the console and the command palette.
	Commands []Command
	// Executable runs console commands (default: this binary).
	Executable string
}

// Health is the /healthz response. The PID lets CLI commands confirm that
// the server they found is the one recorded in the run directory.
type Health struct {
	Status  string `json:"status"`
	PID     int    `json:"pid"`
	Version string `json:"version"`
}

// Server is the dashboard HTTP server.
type Server struct {
	app    *app.App
	assets *assets
	log    *slog.Logger
	token  string
	opts   Options

	mu       sync.Mutex
	sessions map[string]time.Time // session ID -> sign-in time
	links    map[string]time.Time // single-use sign-in code -> expiry
	hosts    map[string]bool
	addr     string
	cookie   string
	port     string

	started time.Time
	live    *liveHub
	scans   singleflight
	console consoleState
	// chatText holds answers being written, by job ID (*liveText).
	chatText sync.Map
	// home locates MCP clients' configuration files (tests replace it).
	home func() (string, error)
}

// New creates a server for the listener address addr (host:port).
func New(a *app.App, addr string, o Options) (*Server, error) {
	as, err := loadAssets()
	if err != nil {
		return nil, err
	}
	if o.Mode == "" {
		o.Mode = "foreground"
	}
	s := &Server{
		app: a, assets: as, log: a.Log, token: randomHex(24), opts: o, sessions: map[string]time.Time{}, links: map[string]time.Time{},
		started: time.Now(), home: os.UserHomeDir,
	}
	s.live = newLiveHub(s)
	s.setAddr(addr)
	return s, nil
}

func (s *Server) setAddr(addr string) {
	_, port, _ := net.SplitHostPort(addr)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addr = addr
	s.hosts = map[string]bool{"127.0.0.1:" + port: true, "localhost:" + port: true, "[::1]:" + port: true}
	// Cookies are scoped to the host, not the port: a per-port name keeps two
	// hangar servers (say, two HANGAR_HOMEs) from clobbering each other's session.
	s.cookie = sessionCookie + "_" + port
	s.port = port
}

// LoginURL is the sign-in link printed by `hangar ui`.
func (s *Server) LoginURL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return "http://" + s.addr + "/login?token=" + s.token
}

// Token returns the sign-in token.
func (s *Server) Token() string { return s.token }

// NewLoginURL returns a sign-in link that works once, within two minutes.
// Browsers are opened with these, so the long-lived token never appears in
// process listings or browser history.
func (s *Server) NewLoginURL() string {
	code, now := randomHex(16), time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for c, exp := range s.links {
		if now.After(exp) {
			delete(s.links, c)
		}
	}
	for c := range s.links {
		if len(s.links) < maxLoginLinks {
			break
		}
		delete(s.links, c)
	}
	s.links[code] = now.Add(loginLinkTTL)
	return "http://" + s.addr + "/login?code=" + code
}

// redeem consumes a single-use sign-in code.
func (s *Server) redeem(code string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.links[code]
	delete(s.links, code)
	return ok && time.Now().Before(exp)
}

// loginLink serves LoginLinkPath for CLI commands that hold the token.
func (s *Server) loginLink(w http.ResponseWriter, r *http.Request) {
	got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, r, map[string]string{"url": s.NewLoginURL()}, nil)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Serve runs until ctx is done, then shuts down gracefully.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.setAddr(ln.Addr().String())
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second, // SSE handlers lift this per request
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, r, Health{Status: "ok", PID: os.Getpid(), Version: version.Get().Version}, nil)
}

// readyz reports whether the state database answers.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	db, err := s.app.DB(ctx)
	if err == nil {
		err = db.Reader().PingContext(ctx)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		s.log.Warn("readiness check failed", "err", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprintln(w, "state database unavailable")
		return
	}
	_, _ = fmt.Fprintln(w, "ready")
}

// login signs in with the long-lived token, or shows the page that redeems
// a single-use code. A GET never uses up a code: link previewers, URL
// scanners and browsers' speculative loads fetch links too.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if code := q.Get("code"); code != "" {
		w.Header().Set("Cache-Control", "no-store")
		s.render(w, r, http.StatusOK, views.SignIn(s.basePage("Sign in"), code))
		return
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("token")), []byte(s.token)) != 1 {
		s.unauthorized(w, r)
		return
	}
	s.startSession(w, r)
}

// redeemLogin consumes a single-use code posted by the SignIn page.
func (s *Server) redeemLogin(w http.ResponseWriter, r *http.Request) {
	if !s.redeem(r.PostFormValue("code")) {
		s.unauthorized(w, r)
		return
	}
	s.startSession(w, r)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request) {
	id, now := randomHex(32), time.Now()
	s.mu.Lock()
	for sid, at := range s.sessions {
		if now.Sub(at) > sessionTTL {
			delete(s.sessions, sid)
		}
	}
	if len(s.sessions) >= maxSessions {
		oldest, oldestAt := "", now
		for sid, at := range s.sessions {
			if at.Before(oldestAt) {
				oldest, oldestAt = sid, at
			}
		}
		delete(s.sessions, oldest)
	}
	s.sessions[id] = now
	name := s.cookie
	s.mu.Unlock()
	// Lax, not Strict: sign-in links are opened from other apps and then
	// redirected, a hop on which browsers may withhold Strict cookies. Writes
	// are protected by CrossOriginProtection either way.
	// Not Secure: the dashboard is plain HTTP on loopback, and some browsers
	// (Safari) drop Secure cookies on http://127.0.0.1.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // see above
		Name: name, Value: id, Path: "/", MaxAge: int(sessionTTL / time.Second),
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		name := s.cookie
		s.mu.Unlock()
		if c, err := r.Cookie(name); err == nil {
			s.mu.Lock()
			at, ok := s.sessions[c.Value]
			s.mu.Unlock()
			if ok && time.Since(at) <= sessionTTL {
				next.ServeHTTP(w, r)
				return
			}
		}
		s.unauthorized(w, r)
	})
}

func (s *Server) unauthorized(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/events/") {
		http.Error(w, "unauthorized: open the dashboard with the link printed by 'hangar ui'", http.StatusUnauthorized)
		return
	}
	if isHTMX(r) {
		// The session ended while a page was open: app.js shows a banner.
		w.Header().Set("HX-Reswap", "none")
		setToast(w, toast{Level: "warn", Title: "Signed out", Message: "Open a new sign-in link: run 'hangar ui'.", Hints: []string{"run: hangar ui"}})
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.render(w, r, http.StatusUnauthorized, views.SignedOut(s.basePage("Sign in"), "Open the dashboard with the link printed by 'hangar ui'."))
}

// checkHost rejects requests whose Host header is not a loopback name,
// defeating DNS-rebinding attacks from web pages.
func (s *Server) checkHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		ok := s.hosts[r.Host]
		s.mu.Unlock()
		if !ok {
			http.Error(w, "misdirected request", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush and deadlines (SSE).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		s.log.Debug("http", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration", time.Since(start).Round(time.Millisecond))
	})
}

func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				if err, ok := p.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(p)
				}
				s.log.Error("panic serving request", "path", r.URL.Path, "panic", p, "stack", string(debug.Stack()))
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}
