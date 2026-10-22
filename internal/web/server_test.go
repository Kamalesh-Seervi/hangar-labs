package web

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
)

const testAddr = "127.0.0.1:4264"

func newTestServer(t *testing.T, o Options) (*Server, *app.App) {
	t.Helper()
	return newTestServerEnv(t, o, nil)
}

// newTestServerEnv is newTestServer with extra environment variables.
func newTestServerEnv(t *testing.T, o Options, extra map[string]string) (*Server, *app.App) {
	t.Helper()
	env := map[string]string{"HANGAR_HOME": t.TempDir()}
	for k, v := range extra {
		env[k] = v
	}
	getenv := func(k string) string { return env[k] }
	paths, err := config.ResolvePaths(getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	// No container engine or keychain: nothing here reaches the host.
	a := app.New(paths, config.Default(), slog.New(slog.DiscardHandler), getenv, app.WithExec(execx.NewFake()))
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	s, err := New(a, testAddr, o)
	if err != nil {
		t.Fatal(err)
	}
	return s, a
}

// do sends a request with the dashboard's Host header and optional cookie.
func do(t *testing.T, h http.Handler, method, target string, cookie *http.Cookie, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	req.Host = testAddr
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// postForm submits a same-origin form, as the SignIn page does.
func postForm(t *testing.T, h http.Handler, target string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Host = testAddr
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("HX-Request", "true")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// toastOf decodes the toast an htmx response asks the browser to show.
func toastOf(t *testing.T, rec *httptest.ResponseRecorder) toast {
	t.Helper()
	var trig map[string]toast
	if err := json.Unmarshal([]byte(rec.Header().Get("HX-Trigger")), &trig); err != nil {
		t.Fatalf("HX-Trigger = %q: %v", rec.Header().Get("HX-Trigger"), err)
	}
	return trig["hangar:toast"]
}

// wantFailure checks the htmx error contract: 422, no swap, a bad toast.
func wantFailure(t *testing.T, rec *httptest.ResponseRecorder, contains string) {
	t.Helper()
	if rec.Code != http.StatusUnprocessableEntity || rec.Header().Get("HX-Reswap") != "none" {
		t.Fatalf("failure = %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if ts := toastOf(t, rec); ts.Level != "bad" || !strings.Contains(ts.Message, contains) {
		t.Fatalf("toast = %+v, want %q", ts, contains)
	}
}

func signIn(t *testing.T, s *Server, h http.Handler) *http.Cookie {
	t.Helper()
	rec := do(t, h, http.MethodGet, "/login?token="+s.Token(), nil, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("login = %d %v", rec.Code, rec.Header())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %v", cookies)
	}
	return cookies[0]
}

func TestSecurityBoundaries(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.Handler()

	// DNS rebinding: a foreign Host header is refused before anything else.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil)
	req.Host = "evil.example:4264"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMisdirectedRequest {
		t.Fatalf("foreign host = %d", rec.Code)
	}

	// Every response carries the security headers.
	rec = do(t, h, http.MethodGet, "/healthz", nil, nil)
	for k, want := range map[string]string{"Content-Security-Policy": "script-src 'self'", "X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff"} {
		if !strings.Contains(rec.Header().Get(k), want) {
			t.Errorf("%s = %q", k, rec.Header().Get(k))
		}
	}
	if strings.Contains(csp, "unsafe") {
		t.Error("the CSP must not allow unsafe-inline or unsafe-eval")
	}

	// Without a session, pages ask to sign in and the API refuses.
	if rec := do(t, h, http.MethodGet, "/", nil, nil); rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "hangar ui") {
		t.Fatalf("anonymous page = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/labs", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous API = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/login?token=wrong", nil, nil); rec.Code != http.StatusUnauthorized || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("bad token = %d", rec.Code)
	}

	c := signIn(t, s, h)
	if c.Name != "hangar_session_4264" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge <= 0 {
		t.Fatalf("cookie = %+v", c)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/labs", c, nil); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("API with session = %d %s", rec.Code, rec.Body)
	}
	// A forged or expired session is refused.
	if rec := do(t, h, http.MethodGet, "/", &http.Cookie{Name: c.Name, Value: "forged"}, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("forged session = %d", rec.Code)
	}
	s.mu.Lock()
	s.sessions[c.Value] = time.Now().Add(-sessionTTL - time.Minute)
	s.mu.Unlock()
	if rec := do(t, h, http.MethodGet, "/", c, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired session = %d", rec.Code)
	}

	// Cross-origin writes are blocked even with a valid session.
	c = signIn(t, s, h)
	rec = do(t, h, http.MethodPost, "/labs/dev/up", c, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST = %d", rec.Code)
	}
	// pprof is off unless enabled.
	if rec := do(t, h, http.MethodGet, "/debug/pprof/", c, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("pprof without the option = %d", rec.Code)
	}
}

func TestPprofNeedsSignIn(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{Pprof: true})
	h := s.Handler()
	if rec := do(t, h, http.MethodGet, "/debug/pprof/", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous pprof = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/debug/pprof/", signIn(t, s, h), nil); rec.Code != http.StatusOK {
		t.Fatalf("pprof = %d", rec.Code)
	}
}

func TestSingleUseLoginLinks(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.Handler()

	// The CLI mints links with the server token.
	if rec := do(t, h, http.MethodPost, LoginLinkPath, nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("mint without token = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodPost, LoginLinkPath, nil, map[string]string{"Authorization": "Bearer nope"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("mint with a wrong token = %d", rec.Code)
	}
	rec := do(t, h, http.MethodPost, LoginLinkPath, nil, map[string]string{"Authorization": "Bearer " + s.Token()})
	var body struct{ URL string }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		t.Fatalf("mint = %d %s", rec.Code, rec.Body)
	}
	u, err := url.Parse(body.URL)
	code := u.Query().Get("code")
	if err != nil || u.Host != testAddr || code == "" || strings.Contains(body.URL, s.Token()) {
		t.Fatalf("link = %q", body.URL)
	}

	// Opening the link shows a page that posts the code; fetching it (as
	// link previewers do) neither signs in nor uses the code up.
	for range 2 {
		rec := do(t, h, http.MethodGet, u.RequestURI(), nil, nil)
		page := rec.Body.String()
		if rec.Code != http.StatusOK || len(rec.Result().Cookies()) != 0 || !strings.Contains(page, `value="`+code+`"`) ||
			!strings.Contains(page, `action="/login"`) || !strings.Contains(page, "/static/login.") {
			t.Fatalf("GET link = %d %s", rec.Code, page)
		}
	}
	if rec := do(t, h, http.MethodHead, u.RequestURI(), nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("HEAD link = %d", rec.Code)
	}
	if rec := postForm(t, h, "/login", url.Values{"code": {code}}); rec.Code != http.StatusSeeOther || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("redeem = %d", rec.Code)
	}
	if rec := postForm(t, h, "/login", url.Values{"code": {code}}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("second redeem = %d", rec.Code)
	}
	if rec := postForm(t, h, "/login", url.Values{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("redeem without a code = %d", rec.Code)
	}

	// Expired links fail.
	u, _ = url.Parse(s.NewLoginURL())
	s.mu.Lock()
	s.links[u.Query().Get("code")] = time.Now().Add(-time.Second)
	s.mu.Unlock()
	if rec := postForm(t, h, "/login", url.Values{"code": {u.Query().Get("code")}}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired link = %d", rec.Code)
	}

	// Outstanding links and sessions stay bounded.
	for range 3 * maxLoginLinks {
		s.NewLoginURL()
	}
	for range 2 * maxSessions {
		signIn(t, s, h)
	}
	s.mu.Lock()
	links, sessions := len(s.links), len(s.sessions)
	s.mu.Unlock()
	if links > maxLoginLinks || sessions > maxSessions {
		t.Fatalf("links = %d, sessions = %d", links, sessions)
	}
}

func TestHealthAndReadiness(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.Handler()
	rec := do(t, h, http.MethodGet, "/healthz", nil, nil)
	var health Health
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &health) != nil || health.Status != "ok" || health.PID == 0 {
		t.Fatalf("healthz = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, http.MethodGet, "/readyz", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("readyz = %d %s", rec.Code, rec.Body)
	}
}

func TestStaticAssets(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.Handler()
	u := s.assets.URL("htmx.min.js")
	if !strings.HasPrefix(u, "/static/htmx.min.") {
		t.Fatalf("asset URL = %q", u)
	}
	rec := do(t, h, http.MethodGet, u, nil, map[string]string{"Accept-Encoding": "gzip, br"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") ||
		rec.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(rec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("asset = %d %v", rec.Code, rec.Header())
	}
	if rec := do(t, h, http.MethodGet, u, nil, map[string]string{"If-None-Match": rec.Header().Get("ETag")}); rec.Code != http.StatusNotModified {
		t.Fatalf("conditional request = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/static/htmx.min.js", nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unhashed asset = %d", rec.Code)
	}
	defer func() {
		if recover() == nil {
			t.Error("URL of an unknown asset must panic")
		}
	}()
	s.assets.URL("nope.js")
}

func TestPages(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)

	db, err := a.DB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	bp := blueprint.New("dev", "gitops")
	if err := lab.NewStore(db).Put(t.Context(), lab.Record{Name: "dev", Spec: bp, Provider: "kind", ClusterName: "hangar-dev", HTTPSPort: 8443, Status: lab.StatusReady}); err != nil {
		t.Fatal(err)
	}

	for path, want := range map[string][]string{
		"/":                       {"Mission control", "dev", "gitops", "Command palette"},
		"/labs":                   {"<h1>Labs</h1>", "dev", "https://*.hangar.localhost:8443"},
		"/labs/dev":               {"Lab · kind", "/labs/dev/endpoints", "/labs/dev/blueprint", "The container engine is unavailable", "/doctor"},
		"/labs/dev/endpoints":     {"dev"},
		"/labs/dev/modules":       {"dev"},
		"/labs/dev/topology":      {"dev"},
		"/labs/dev/blueprint":     {"dev"},
		"/labs/dev/problems":      {"dev"},
		"/labs/dev/jobs":          {"dev"},
		"/labs/dev/settings":      {"/labs/dev/destroy"},
		"/labs/new":               {"New lab"},
		"/problems":               {"<h1>Problems</h1>"},
		"/approvals":              {"<h1>Approvals</h1>"},
		"/audit":                  {"<h1>Audit log</h1>"},
		"/ask":                    {"<h1>Ask AI</h1>", "/settings/ai"},
		"/cloudrun":               {"<h1>Cloud Run</h1>"},
		"/gcp":                    {"<h1>GCP emulators</h1>"},
		"/iac":                    {"<h1>Infrastructure as code</h1>"},
		"/catalog":                {"<h1>Catalog</h1>", "cert-manager", "kube-prometheus-stack"},
		"/settings/ai":            {"<h1>AI providers</h1>"},
		"/settings/notifications": {"<h1>Notifications</h1>"},
		"/settings/clusters":      {"<h1>Attached clusters</h1>"},
		"/settings/git":           {"<h1>Git hosting</h1>", "github.com", "no token: public repositories only", "provider: github"},
		"/mcp":                    {"<h1>MCP</h1>", "External servers"},
		"/mcp?tab=clients":        {"VS Code", "Claude Desktop", "Cursor", "Copilot CLI", "--lab", "dev"},
		"/mcp?tab=tools":          {"read-only", "needs approval"},
		"/mcp?tab=activity":       {"MCP clients and external tools"},
		"/jobs":                   {"<h1>Jobs</h1>"},
		"/console":                {"<h1>Console</h1>"},
		"/doctor":                 {"<h1>Doctor</h1>", "/doctor?run=1"},
		"/certificates":           {"<h1>Certificates</h1>"},
		"/server":                 {"<h1>Server</h1>"},
		"/settings/config":        {"<h1>Configuration</h1>"},
		"/about":                  {"Apache"},
	} {
		rec := do(t, h, http.MethodGet, path, c, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s = %d %s", path, rec.Code, rec.Body)
			continue
		}
		body := rec.Body.String()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: missing %q", path, w)
			}
		}
		if strings.Contains(body, "style=") || strings.Contains(body, "<script>") || strings.Contains(body, " on"+"click=") {
			t.Errorf("%s: inline styles, scripts or handlers would violate the CSP", path)
		}
	}
	if rec := do(t, h, http.MethodGet, "/labs/nope", c, nil); rec.Code != http.StatusNotFound {
		t.Errorf("missing lab = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/jobs/nope", c, nil); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("missing job = %d %s", rec.Code, rec.Body)
	}
	// htmx requests get errors as a toast, and nothing is swapped.
	wantFailure(t, do(t, h, http.MethodPost, "/labs/nope/up", c, map[string]string{"HX-Request": "true", "Sec-Fetch-Site": "same-origin"}), "not found")
	// Unknown pages are a styled 404, unknown API paths JSON.
	if rec := do(t, h, http.MethodGet, "/nowhere", c, nil); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "nothing at /nowhere") {
		t.Errorf("unknown page = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/api/v1/nowhere", c, nil); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("unknown API = %d %s", rec.Code, rec.Body)
	}
}

func TestJobEventStream(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.Start()
	t.Cleanup(srv.Close)
	s.setAddr(srv.Listener.Addr().String())
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	lreq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/login?token="+s.Token(), nil)
	lresp, err := client.Do(lreq)
	if err != nil {
		t.Fatal(err)
	}
	_ = lresp.Body.Close()
	if lresp.StatusCode != http.StatusSeeOther || len(lresp.Cookies()) != 1 {
		t.Fatalf("login over HTTP = %d", lresp.StatusCode)
	}
	c := lresp.Cookies()[0]

	runner, err := a.Jobs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	job, err := runner.Start(t.Context(), jobs.Spec{Kind: "test", Lab: "dev"}, func(_ context.Context, rep *jobs.Reporter) error {
		rep.Info("step", "first <line>")
		<-release
		rep.Progress(0.5, "step", "halfway")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/events/jobs/"+job.ID, nil)
	req.AddCookie(c)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %v", resp.StatusCode, resp.Header)
	}
	close(release)
	var events []string
	var data strings.Builder
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	for sc.Scan() {
		line := sc.Text()
		if ev, ok := strings.CutPrefix(line, "event: "); ok {
			events = append(events, ev)
		}
		data.WriteString(line + "\n")
		if line == "event: done" {
			break
		}
	}
	got := strings.Join(events, ",")
	if !strings.HasPrefix(got, "log,") || !strings.Contains(got, "status") || !strings.HasSuffix(got, "done") {
		t.Fatalf("events = %s\n%s", got, data.String())
	}
	if !strings.Contains(data.String(), "first &lt;line&gt;") {
		t.Fatalf("log lines must be HTML-escaped:\n%s", data.String())
	}
}

func TestWriteSSESplitsLines(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	if err := writeSSE(rec, "log", "a\nb"); err != nil {
		t.Fatal(err)
	}
	if got := rec.Body.String(); got != "event: log\ndata: a\ndata: b\n\n" {
		t.Fatalf("got %q", got)
	}
}

func TestRecoverPanics(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic = %d", rec.Code)
	}
}

func seedProblem(t *testing.T, a *app.App) aiops.Problem {
	t.Helper()
	db, err := a.DB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f := aiops.Finding{
		Rule: aiops.RuleCrashLoop, Severity: aiops.SeverityCritical, Title: "Deployment shop/web is crash-looping",
		Detail: "Container web has restarted 5 times.", Object: aiops.ObjectRef{Kind: "Pod", Namespace: "shop", Name: "web-1"},
		Workload: aiops.ObjectRef{Kind: "Deployment", Namespace: "shop", Name: "web"}, Evidence: []string{"BackOff: back-off restarting <web>"},
	}
	res, err := aiops.NewProblems(db).Sync(t.Context(), "lab/dev", []aiops.Finding{f}, time.Now())
	if err != nil || len(res.Opened) != 1 {
		t.Fatalf("seed = %+v, %v", res, err)
	}
	return res.Opened[0]
}

func TestProblemPages(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)
	p := seedProblem(t, a)

	rec := do(t, h, http.MethodGet, "/problems", c, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "crash-looping") || !strings.Contains(rec.Body.String(), aiops.ShortID(p.ID)) {
		t.Fatalf("problems = %d", rec.Code)
	}
	rec = do(t, h, http.MethodGet, "/problems/"+aiops.ShortID(p.ID), c, nil)
	body := rec.Body.String()
	for _, want := range []string{"restarted 5 times", "Container crash loop", "Add an AI provider to investigate", "back-off restarting &lt;web&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("problem page lacks %q", want)
		}
	}
	// Without a provider, investigating explains how to configure one.
	wantFailure(t, postForm(t, h, "/problems/"+p.ID+"/investigate", nil, c), "no AI provider")
	// Scanning a target that does not exist reports it.
	wantFailure(t, postForm(t, h, "/problems/scan", url.Values{"target": {"lab/nope"}}, c), "not found")
	rec = do(t, h, http.MethodGet, "/api/v1/problems", c, nil)
	var list []aiops.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].ID != p.ID {
		t.Fatalf("api = %s", rec.Body)
	}
	if rec := do(t, h, http.MethodGet, "/problems/ZZZZZZZZ", c, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown problem = %d", rec.Code)
	}
}

func TestApprovalsPage(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)
	ctx := t.Context()
	_, as, err := a.AIOpsStores(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id, err := as.Approver("").Propose(ctx, "lab/dev", "scale", json.RawMessage(`{"kind":"Deployment","namespace":"shop","name":"web","replicas":2}`),
		agent.Proposal{Summary: "Scale Deployment shop/web from 1 to 2 replicas", Diff: "- spec.replicas: 1\n+ spec.replicas: 2", Rollback: "Scale back to 1."})
	if err != nil {
		t.Fatal(err)
	}
	rec := do(t, h, http.MethodGet, "/approvals", c, nil)
	for _, want := range []string{"Scale Deployment shop/web", "+ spec.replicas: 2", "Scale back to 1.", "/approvals/" + id + "/approve"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("approvals page lacks %q", want)
		}
	}
	// The lab does not exist: approving fails and the change stays pending.
	wantFailure(t, postForm(t, h, "/approvals/"+id+"/approve", nil, c), "not found")
	if ap, _ := as.Approval(ctx, id); ap.Status != agent.ApprovalPending {
		t.Fatalf("after a failed approval = %s", ap.Status)
	}
	rec = postForm(t, h, "/approvals/"+id+"/deny", nil, c)
	if rec.Header().Get("HX-Redirect") != "/approvals" || toastOf(t, rec).Title != "Denied" {
		t.Fatalf("deny = %d %v", rec.Code, rec.Header())
	}
	if ap, _ := as.Approval(ctx, id); ap.Status != agent.ApprovalDenied || !strings.Contains(ap.DecidedBy, "dashboard") {
		t.Fatalf("after deny = %+v", ap)
	}
	if rec := do(t, h, http.MethodPost, "/approvals/"+id+"/explode", c, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown action = %d", rec.Code)
	}
	// Cross-site approval attempts are blocked before any handler runs.
	rec = do(t, h, http.MethodPost, "/approvals/"+id+"/approve", c, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site approve = %d", rec.Code)
	}
}

func TestJobLinksToItsProblem(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)
	runner, err := a.Jobs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	job, err := runner.Run(t.Context(), jobs.Spec{Kind: "ai.investigate", Ref: problemRef + "01ABC"}, func(context.Context, *jobs.Reporter) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(t, h, http.MethodGet, "/jobs/"+job.ID, c, nil); !strings.Contains(rec.Body.String(), `href="/problems/01ABC"`) {
		t.Fatalf("job page lacks the problem link: %s", rec.Body)
	}
}
