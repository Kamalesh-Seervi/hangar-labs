package web

import (
	"bufio"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/chat"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/web/views"
)

// seedLab records a lab named dev.
func seedLab(t *testing.T, s *Server) {
	t.Helper()
	db, err := s.app.DB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := lab.NewStore(db).Put(t.Context(), lab.Record{Name: "dev", Spec: blueprint.New("dev", "gitops"), Provider: "kind", ClusterName: "hangar-dev", HTTPSPort: 8443, Status: lab.StatusReady}); err != nil {
		t.Fatal(err)
	}
}

func TestEveryRouteNeedsSessionAndSameOrigin(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)
	gets := []string{
		"/", "/labs", "/labs/new", "/labs/dev", "/labs/dev/blueprint", "/problems", "/approvals", "/audit", "/ask", "/cloudrun", "/gcp",
		"/iac", "/catalog", "/settings/ai", "/settings/notifications", "/settings/clusters", "/mcp", "/jobs", "/console", "/doctor",
		"/certificates", "/server", "/server/logs", "/settings/config", "/about", "/events/live", "/api/v1/palette", "/api/v1/commands",
		"/api/v1/session", "/api/v1/labs", "/api/v1/problems",
	}
	for _, p := range gets {
		if rec := do(t, h, http.MethodGet, p, nil, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous GET %s = %d", p, rec.Code)
		}
	}
	posts := []string{
		"/context", "/labs/new", "/labs/dev/up", "/labs/dev/destroy", "/labs/dev/blueprint", "/problems/scan", "/ask", "/cloudrun/deploy",
		"/gcp/forward/start", "/iac/plan", "/settings/ai", "/settings/ai/x/remove", "/settings/notifications", "/settings/clusters",
		"/mcp/servers", "/mcp/clients/vscode/write", "/jobs/prune", "/console/run", "/certificates/trust", "/server/install",
		"/settings/config", "/settings/config/restore",
	}
	for _, p := range posts {
		if rec := do(t, h, http.MethodPost, p, nil, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous POST %s = %d", p, rec.Code)
		}
		if rec := do(t, h, http.MethodPost, p, c, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}); rec.Code != http.StatusForbidden {
			t.Errorf("cross-site POST %s = %d", p, rec.Code)
		}
	}
	// htmx requests whose session ended get a toast, not a page.
	rec := do(t, h, http.MethodGet, "/problems", &http.Cookie{Name: c.Name, Value: "gone"}, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusUnauthorized || toastOf(t, rec).Title != "Signed out" {
		t.Errorf("expired htmx request = %d %v", rec.Code, rec.Header())
	}
}

func TestLogout(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)
	if rec := do(t, h, http.MethodPost, "/logout", c, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site logout = %d", rec.Code)
	}
	rec := do(t, h, http.MethodPost, "/logout", c, map[string]string{"Sec-Fetch-Site": "same-origin"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "You signed out") {
		t.Fatalf("logout = %d", rec.Code)
	}
	if cs := rec.Result().Cookies(); len(cs) != 1 || cs[0].MaxAge >= 0 {
		t.Fatalf("logout cookie = %v", cs)
	}
	if rec := do(t, h, http.MethodGet, "/", c, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("after logout = %d", rec.Code)
	}
}

func TestPalette(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	seedLab(t, s)
	h := s.Handler()
	c := signIn(t, s, h)
	rec := do(t, h, http.MethodGet, "/api/v1/palette", c, nil)
	var items []paletteItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("palette = %s", rec.Body)
	}
	titles := map[string]paletteItem{}
	for _, it := range items {
		titles[it.Title] = it
		if !views.ScriptIcon(it.Icon) {
			t.Errorf("%q uses icon %q, which app.js cannot render", it.Title, it.Icon)
		}
		if (it.Href == "") == (it.Post == "") && it.Theme == "" {
			t.Errorf("%q must either link or post", it.Title)
		}
	}
	for _, want := range []string{"Overview", "Create a lab", "Open lab dev", "Stop dev", "Edit config.yaml", "Dark theme"} {
		if _, ok := titles[want]; !ok {
			t.Errorf("palette lacks %q", want)
		}
	}
	if it := titles["Stop dev"]; it.Post != "/labs/dev/down" {
		t.Errorf("stop = %+v", it)
	}
}

func TestConsole(t *testing.T) {
	t.Parallel()
	echo, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("no echo binary")
	}
	cmds := []Command{
		{Path: "status", Runnable: true},
		{Path: "ai"},
		{Path: "ai list", Runnable: true},
		{Path: "ui", Runnable: true},
		{Path: "mcp", Runnable: true},
		{Path: "mcp config", Runnable: true},
	}
	s, a := newTestServer(t, Options{Commands: cmds, Executable: echo})
	h := s.Handler()
	c := signIn(t, s, h)

	rec := do(t, h, http.MethodGet, "/api/v1/commands", c, nil)
	var listed []Command
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range listed {
		if cmd.Path == "ui" {
			t.Error("blocked commands must not be suggested")
		}
	}
	for line, want := range map[string]string{
		"nope":               "unknown command",
		"ui":                 "cannot run here",
		"mcp --target prod":  "cannot run here",
		`status "unbalanced`: "unterminated quote",
	} {
		rec := postForm(t, h, "/console/run", url.Values{"cmd": {line}}, c)
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%q = %s", line, rec.Body)
		}
	}

	dir := t.TempDir()
	rec = postForm(t, h, "/console/run", url.Values{"cmd": {"hangar ai list --output 'json'"}, "dir": {dir}, "lab": {"dev"}}, c)
	m := regexp.MustCompile(`/events/jobs/([0-9A-Za-z]+)\?console=1`).FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("run = %s", rec.Body)
	}
	runner, err := a.Jobs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	job, err := runner.Wait(t.Context(), m[1])
	if err != nil || job.Status != jobs.StatusSucceeded {
		t.Fatalf("job = %+v, %v", job, err)
	}
	evs, _ := runner.Events(t.Context(), job.ID, 0, 0)
	var out []string
	for _, e := range evs {
		if e.Step == consoleOutStep {
			out = append(out, e.Message)
		}
	}
	if strings.Join(out, "\n") != "ai list --output json" {
		t.Fatalf("output = %q", out)
	}
	if rec := do(t, h, http.MethodGet, "/console", c, nil); !strings.Contains(rec.Body.String(), "hangar ai list --output json") {
		t.Fatal("the console lists recent commands")
	}
}

func TestSplitArgs(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][]string{
		`status`:                    {"status"},
		`  ai   add  x `:            {"ai", "add", "x"},
		`ask "why is it slow?"`:     {"ask", "why is it slow?"},
		`ask 'it''s'`:               {"ask", "its"},
		`a "b \"c\" \\ d"`:          {"a", `b "c" \ d`},
		`a\ b c`:                    {"a b", "c"},
		`x '$HOME' "$(rm -rf /)" ;`: {"x", "$HOME", "$(rm -rf /)", ";"},
		`""`:                        {""},
	} {
		got, err := splitArgs(in)
		if err != nil || strings.Join(got, "|") != strings.Join(want, "|") || len(got) != len(want) {
			t.Errorf("splitArgs(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{`"open`, `'open`, `trailing\`} {
		if _, err := splitArgs(bad); err == nil {
			t.Errorf("splitArgs(%q) must fail", bad)
		}
	}
}

func FuzzSplitArgs(f *testing.F) {
	for _, s := range []string{`status`, `ask "a b"`, `x 'y' \z`, `"`, `a\`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		args, err := splitArgs(line)
		if err != nil {
			return
		}
		// Quoting the words and splitting again gives them back.
		again, err := splitArgs(quoteArgs(args))
		if err != nil || strings.Join(again, "\x00") != strings.Join(args, "\x00") || len(again) != len(args) {
			t.Fatalf("round trip of %q: %q -> %q (%v)", line, args, again, err)
		}
	})
}

func TestConfigEditor(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)
	if rec := do(t, h, http.MethodGet, "/settings/config", c, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="hash"`) {
		t.Fatalf("config page = %d", rec.Code)
	}
	rec := postForm(t, h, "/settings/config/validate", url.Values{"content": {"ui:\n  address: 127.0.0.1:4300\n  colour: blue\n"}}, c)
	if !strings.Contains(rec.Body.String(), "colour") || !strings.Contains(rec.Body.String(), `data-error-lines="3"`) {
		t.Fatalf("validate = %s", rec.Body)
	}
	data, hash, err := a.ConfigStore().Raw()
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(data), "address: 127.0.0.1:4264", "address: 127.0.0.1:4300 # moved", 1)
	rec = postForm(t, h, "/settings/config", url.Values{"content": {edited}, "hash": {hash}}, c)
	if rec.Code != http.StatusOK || a.Config().UI.Address != "127.0.0.1:4300" {
		t.Fatalf("save = %d %s (address %q)", rec.Code, rec.Body, a.Config().UI.Address)
	}
	if now, _, _ := a.ConfigStore().Raw(); !strings.Contains(string(now), "# moved") {
		t.Fatal("saving from the editor keeps comments")
	}
	// The file changed since the page loaded: saving refuses to overwrite.
	wantFailure(t, postForm(t, h, "/settings/config", url.Values{"content": {edited}, "hash": {hash}}, c), "changed since you opened it")
	// Saving over an existing file keeps a backup that can be restored.
	_, hash, _ = a.ConfigStore().Raw()
	edited = strings.Replace(edited, "127.0.0.1:4300", "127.0.0.1:4301", 1)
	if rec := postForm(t, h, "/settings/config", url.Values{"content": {edited}, "hash": {hash}}, c); rec.Code != http.StatusOK || a.Config().UI.Address != "127.0.0.1:4301" {
		t.Fatalf("second save = %d %s", rec.Code, rec.Body)
	}
	backups, err := a.ConfigStore().Backups()
	if err != nil || len(backups) == 0 {
		t.Fatalf("backups = %v, %v", backups, err)
	}
	if rec := do(t, h, http.MethodGet, "/settings/config/backups/"+backups[0].Name, c, nil); rec.Code != http.StatusOK {
		t.Fatalf("backup = %d", rec.Code)
	}
	if rec := postForm(t, h, "/settings/config/restore", url.Values{"backup": {backups[0].Name}}, c); rec.Code != http.StatusOK || a.Config().UI.Address != "127.0.0.1:4300" {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body)
	}
	wantFailure(t, postForm(t, h, "/settings/config/restore", url.Values{"backup": {"../../etc/passwd"}}, c), "")
}

func TestLabWizard(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	seedLab(t, s)
	h := s.Handler()
	c := signIn(t, s, h)
	rec := postForm(t, h, "/labs/new/preview", url.Values{"name": {"demo"}, "profiles": {"gitops"}, "workers": {"1"}}, c)
	if body := rec.Body.String(); !strings.Contains(body, "demo") || !strings.Contains(body, "argocd") || !strings.Contains(body, "Flight plan") {
		t.Fatalf("preview = %s", body)
	}
	if rec := postForm(t, h, "/labs/new/preview", url.Values{"name": {"Bad Name"}}, c); !strings.Contains(rec.Body.String(), "alert bad") {
		t.Fatalf("invalid preview = %s", rec.Body)
	}
	wantFailure(t, postForm(t, h, "/labs/new", url.Values{"name": {"new"}, "profiles": {"gitops"}}, c), "new")
	wantFailure(t, postForm(t, h, "/labs/new", url.Values{"name": {"dev"}, "profiles": {"gitops"}}, c), "already exists")
	// Without a container engine nothing is written, so a retry works.
	dir := t.TempDir()
	wantFailure(t, postForm(t, h, "/labs/new", url.Values{"name": {"demo"}, "profiles": {"gitops"}, "dir": {dir}}, c), "container engine")
	if _, err := os.Stat(filepath.Join(dir, blueprint.DefaultFile)); !os.IsNotExist(err) {
		t.Fatalf("a failed create left a blueprint: %v", err)
	}
}

func TestMCPPresets(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)
	for key, p := range mcpPresets {
		// The form opens prefilled, with the setup that is left to do.
		rec := do(t, h, http.MethodGet, "/mcp/servers/new?preset="+key, c, map[string]string{"HX-Request": "true"})
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), html.EscapeString(p.Note)) {
			t.Errorf("%s: form = %d, want its note", key, rec.Code)
		}
		// Saved as is, every preset is a valid server without credentials.
		form := url.Values{
			"name": {p.Name}, "transport": {p.Transport}, "command": {p.Command}, "args": {p.Args},
			"url": {p.URL}, "env": {p.Env}, "readOnly": {p.ReadOnly}, "local": {strconv.FormatBool(p.Local)},
		}
		if rec := postForm(t, h, "/mcp/servers", form, c); rec.Header().Get("HX-Refresh") != "true" {
			t.Errorf("%s: save = %d %s", key, rec.Code, rec.Body)
			continue
		}
		if sc, ok := a.Config().MCP.Servers[p.Name]; !ok || len(sc.Headers)+len(sc.Env) > 1 {
			t.Errorf("%s: saved %+v", key, sc)
		}
	}
}

func TestMCPPage(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	seedLab(t, s)
	home := t.TempDir()
	s.home = func() (string, error) { return home, nil }
	h := s.Handler()
	c := signIn(t, s, h)

	form := url.Values{"name": {"files"}, "transport": {"stdio"}, "command": {"mcp-files"}, "args": {"--root\n/tmp\n"}, "readOnly": {"read_*, list_*"}}
	// Credentials never go into config.yaml.
	bad := url.Values{}
	for k, v := range form {
		bad[k] = v
	}
	bad.Set("env", "GITHUB_TOKEN=ghp_0123456789abcdefghijklmnopqrstuvwxyzAB")
	if rec := postForm(t, h, "/mcp/servers", bad, c); !strings.Contains(rec.Body.String(), "looks like a credential") {
		t.Fatalf("credential = %s", rec.Body)
	}
	form.Set("env", "LOG_LEVEL=debug\nTOKEN=env:FILES_TOKEN")
	rec := postForm(t, h, "/mcp/servers", form, c)
	if rec.Header().Get("HX-Refresh") != "true" {
		t.Fatalf("save = %d %s", rec.Code, rec.Body)
	}
	sc := a.Config().MCP.Servers["files"]
	if sc.Command != "mcp-files" || strings.Join(sc.Args, " ") != "--root /tmp" || sc.Env["TOKEN"] != "env:FILES_TOKEN" || len(sc.Tools.ReadOnly) != 2 {
		t.Fatalf("saved = %+v", sc)
	}
	if rec := postForm(t, h, "/mcp/servers", form, c); !strings.Contains(rec.Body.String(), "exists") {
		t.Fatalf("duplicate = %s", rec.Body)
	}
	if body := do(t, h, http.MethodGet, "/mcp", c, nil).Body.String(); !strings.Contains(body, "mcp-files --root /tmp") || !strings.Contains(body, "/mcp/servers/files/test") {
		t.Fatal("the MCP page lists the server")
	}
	// The edit form shows literal values as hidden; saving it back keeps them.
	if body := do(t, h, http.MethodGet, "/mcp/servers/files/edit", c, nil).Body.String(); !strings.Contains(body, "LOG_LEVEL=") || !strings.Contains(body, "env:FILES_TOKEN") {
		t.Fatalf("edit = %s", body)
	}
	if rec := postForm(t, h, "/mcp/servers/files/disable", nil, c); rec.Code != http.StatusOK || !a.Config().MCP.Servers["files"].Disabled {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body)
	}
	if a.Config().MCP.Servers["files"].Env["LOG_LEVEL"] != "debug" {
		t.Fatal("disabling must keep the environment")
	}
	if body := do(t, h, http.MethodGet, "/mcp/servers/files/login", c, nil).Body.String(); !strings.Contains(body, "Environment variable") {
		t.Fatalf("secret form = %s", body)
	}
	if rec := postForm(t, h, "/mcp/servers/files/remove", nil, c); rec.Code != http.StatusOK || len(a.Config().MCP.Servers) != 0 {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body)
	}

	// Client configuration lands in the (test) home, pinned to the lab.
	if rec := postForm(t, h, "/mcp/clients/cursor/write", url.Values{"serve": {"lab/dev"}}, c); rec.Code != http.StatusOK {
		t.Fatalf("write = %d %s", rec.Code, rec.Body)
	}
	data, err := os.ReadFile(filepath.Join(home, ".cursor", "mcp.json"))
	if err != nil || !strings.Contains(string(data), `"--lab"`) || !strings.Contains(string(data), `"dev"`) {
		t.Fatalf("cursor config = %s, %v", data, err)
	}
	if body := do(t, h, http.MethodGet, "/mcp?tab=clients&serve=lab/dev", c, nil).Body.String(); !strings.Contains(body, "configured") {
		t.Fatal("the clients tab shows the configured client")
	}
	wantFailure(t, postForm(t, h, "/mcp/clients/emacs/write", nil, c), "unknown client")
}

func TestAskStreamsTheAnswer(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	seedLab(t, s)
	cfg := a.Config()
	cfg.AI = config.AIConfig{Providers: map[string]config.ProviderConfig{"local": {Type: config.ProviderOllama, Model: "llama3.2"}}}
	a.ConfigStore().Set(cfg)
	h := s.Handler()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := signIn(t, s, h)

	wantFailure(t, postForm(t, h, "/ask", url.Values{"question": {"  "}, "target": {"lab/dev"}}, c), "type a question")
	wantFailure(t, postForm(t, h, "/ask", url.Values{"question": {"why?"}, "target": {"lab/nope"}}, c), "unknown target")

	rec := postForm(t, h, "/ask", url.Values{"question": {"Why is <web> slow?"}, "target": {"lab/dev"}}, c)
	body := rec.Body.String()
	m := regexp.MustCompile(`/events/chat/([0-9A-Za-z]+)`).FindStringSubmatch(body)
	conv := strings.TrimPrefix(rec.Header().Get("HX-Push-Url"), "/ask/")
	if m == nil || conv == "" || rec.Header().Get("HX-Retarget") != "#chat-log" || !strings.Contains(body, "Why is &lt;web&gt; slow?") {
		t.Fatalf("ask = %v %s", rec.Header(), body)
	}

	// The lab's cluster is unreachable here, so the answer is the error.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/events/chat/"+m[1], nil)
	req.Host = testAddr
	req.AddCookie(c)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var events []string
	var data strings.Builder
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	deadline := time.Now().Add(30 * time.Second)
	for sc.Scan() && time.Now().Before(deadline) {
		line := sc.Text()
		if ev, ok := strings.CutPrefix(line, "event: "); ok {
			events = append(events, ev)
		}
		data.WriteString(line + "\n")
		if line == "event: done" {
			break
		}
	}
	if got := strings.Join(events, ","); !strings.Contains(got, "answer") || !strings.HasSuffix(got, "done") {
		t.Fatalf("events = %s\n%s", got, data.String())
	}
	if !strings.Contains(data.String(), "The agent could not answer") {
		t.Fatalf("answer = %s", data.String())
	}
	// The conversation keeps the question and the outcome.
	page := do(t, h, http.MethodGet, "/ask/"+conv, c, nil).Body.String()
	if !strings.Contains(page, "Why is &lt;web&gt; slow?") || !strings.Contains(page, "The agent could not answer") {
		t.Fatalf("conversation = %s", page)
	}
	if rec := postForm(t, h, "/ask/"+conv+"/delete", nil, c); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/ask/"+conv, c, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("deleted conversation = %d", rec.Code)
	}
}

func TestLiveText(t *testing.T) {
	t.Parallel()
	lt := newLiveText()
	_, v0, wake, _ := lt.snapshot()
	lt.write("thinking")
	select {
	case <-wake:
	default:
		t.Fatal("a write wakes the streams")
	}
	lt.reset()
	lt.write("answer")
	text, v, _, done := lt.snapshot()
	if text != "answer" || v <= v0 || done {
		t.Fatalf("snapshot = %q %d %v", text, v, done)
	}
	lt.finish()
	lt.write("late")
	if text, _, _, done := lt.snapshot(); text != "answer" || !done {
		t.Fatalf("after finish = %q %v", text, done)
	}
	steps := []chat.Step{{Tool: "logs"}, {Tool: "pods"}, {Tool: "logs"}}
	markStepError(steps, "logs")
	if !steps[2].Error || steps[0].Error {
		t.Fatalf("steps = %+v", steps)
	}
}

func TestValidationErrors(t *testing.T) {
	t.Parallel()
	content := "ui:\n  address: 127.0.0.1:4300\n  colour: blue\nai:\n  default: [\n"
	_, err := config.Parse([]byte(content), nil)
	if err == nil {
		t.Fatal("want an error")
	}
	errs := validationErrors(content, err)
	if len(errs) == 0 || errs[0].Line == 0 {
		t.Fatalf("errors = %+v", errs)
	}
	content = "ui:\n  address: 127.0.0.1:4300\n  colour: blue\n"
	_, err = config.Parse([]byte(content), nil)
	if errs := validationErrors(content, err); len(errs) != 1 || errs[0].Line != 3 {
		t.Fatalf("unknown field = %+v (%v)", errs, err)
	}
}

func TestLiveEvents(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.Handler()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := signIn(t, s, h)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/events/live", nil)
	req.Host = testAddr
	req.AddCookie(c)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	sc := bufio.NewScanner(resp.Body)
	if !sc.Scan() || sc.Text() != "event: counts" || !sc.Scan() || !strings.HasPrefix(sc.Text(), "data: {") {
		t.Fatalf("first event = %q", sc.Text())
	}
}
