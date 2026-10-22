package daemon

import (
	"context"
	"encoding/xml"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
)

var testSpec = Spec{
	Executable: "/opt/homebrew/bin/hangar",
	Args:       []string{"daemon", "run", "--config", "/Users/a b/c&d<e>.yaml"},
	Env:        map[string]string{"PATH": "/opt/homebrew/bin:/usr/bin", "HANGAR_HOME": "/tmp/h%1$x"},
	OutputFile: "/tmp/hangar/daemon.log",
}

func TestPlistIsValidXML(t *testing.T) {
	t.Parallel()
	data := Plist(testSpec)
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	dec.Strict = true
	var strs []string
	for {
		tok, err := dec.Token()
		if err != nil {
			if err.Error() != "EOF" {
				t.Fatalf("invalid XML: %v\n%s", err, data)
			}
			break
		}
		if cd, ok := tok.(xml.CharData); ok && strings.TrimSpace(string(cd)) != "" {
			strs = append(strs, string(cd))
		}
	}
	got := strings.Join(strs, "|")
	for _, want := range []string{
		LaunchdLabel,
		"/opt/homebrew/bin/hangar|daemon|run|--config|/Users/a b/c&d<e>.yaml",
		"HANGAR_HOME|/tmp/h%1$x|PATH|/opt/homebrew/bin:/usr/bin", // sorted keys
		"StandardErrorPath|/tmp/hangar/daemon.log",
		"SuccessfulExit",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("plist values %q lack %q", got, want)
		}
	}
}

func TestSystemdUnit(t *testing.T) {
	t.Parallel()
	unit := string(Unit(testSpec))
	for _, want := range []string{
		`ExecStart="/opt/homebrew/bin/hangar" "daemon" "run" "--config" "/Users/a b/c&d<e>.yaml"`,
		`Environment="HANGAR_HOME=/tmp/h%%1$x"`, // specifiers escaped; $ is literal in Environment=
		"Restart=on-failure",
		"WantedBy=default.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q:\n%s", want, unit)
		}
	}
	unitSection, _, _ := strings.Cut(unit, "[Service]")
	if !strings.Contains(unitSection, "StartLimitIntervalSec=0") {
		t.Error("StartLimitIntervalSec belongs in [Unit]")
	}
	if got := systemdQuote(`a"b\c$d%e`, true); got != `"a\"b\\c$$d%%e"` {
		t.Errorf("systemdQuote = %s", got)
	}
}

func TestCaptureEnv(t *testing.T) {
	t.Parallel()
	got := CaptureEnv([]string{
		"PATH=/usr/bin", "HANGAR_HOME=/h", "HTTPS_PROXY=http://proxy:83", "DOCKER_HOST=unix:///x.sock",
		"HANGAR_API_TOKEN=secret", "HANGAR_LITELLM_KEY=secret", "HANGAR_DB_PASSWORD=x", "GITHUB_TOKEN=secret",
		"HOME=/Users/x", "SHELL=/bin/zsh", "HANGAR_EMPTY=", "HANGAR_MULTI=a\nb", "MALFORMED",
	})
	want := map[string]string{"PATH": "/usr/bin", "HANGAR_HOME": "/h", "HTTPS_PROXY": "http://proxy:83", "DOCKER_HOST": "unix:///x.sock"}
	if len(got) != len(want) {
		t.Fatalf("captured %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestExecutableRefusesGoRunBuilds(t *testing.T) {
	t.Parallel()
	self, _ := os.Executable()
	if !strings.Contains(self, "go-build") {
		t.Skip("test binary is not in a go-build directory")
	}
	if _, err := Executable(func(string) (string, error) { return "", errors.New("not found") }); !errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("Executable = %v", err)
	}
}

func TestLaunchd(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	svc := "gui/501/" + LaunchdLabel
	notFound := execx.FakeResponse{ExitCode: 113, Stderr: "Could not find service \"dev.hangar.daemon\" in domain for port"}
	fake := execx.NewFake().Installed("launchctl").
		On(execx.Line("launchctl", "bootout", svc), execx.FakeResponse{ExitCode: 3, Stderr: "Boot-out failed: 3: No such process"}).
		On(execx.Line("launchctl", "bootstrap", "gui/501", filepath.Join(home, "Library", "LaunchAgents", "dev.hangar.daemon.plist")), execx.FakeResponse{}).
		On(execx.Line("launchctl", "print", svc), notFound)
	s, err := NewService(ServiceOptions{GOOS: "darwin", Home: home, UID: 501, Run: fake})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := s.Stop(ctx); !errdefs.IsNotFound(err) {
		t.Fatalf("Stop before install = %v", err)
	}
	if err := s.Install(ctx, testSpec); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(s.UnitPath()); err != nil || !strings.Contains(string(data), LaunchdLabel) {
		t.Fatalf("plist not written: %v", err)
	}
	calls := strings.Join(fake.Calls(), "\n")
	if !strings.Contains(calls, "bootout") || !strings.Contains(calls, "bootstrap") {
		t.Fatalf("calls = %s", calls)
	}

	st, err := s.Status(ctx)
	if err != nil || !st.Installed || st.Loaded || st.Running {
		t.Fatalf("status (not loaded) = %+v, %v", st, err)
	}
	fake.On(execx.Line("launchctl", "print", svc), execx.FakeResponse{Stdout: "gui/501/dev.hangar.daemon = {\n\tactive count = 1\n\tstate = running\n\tprogram = /opt/homebrew/bin/hangar\n\tpid = 4242\n\tendpoints = {\n\t\tstate = waiting\n\t}\n}\n"})
	st, err = s.Status(ctx)
	if err != nil || !st.Loaded || !st.Running || st.PID != 4242 || st.State != "running" {
		t.Fatalf("status (running) = %+v, %v", st, err)
	}
	fake.On(execx.Line("launchctl", "kickstart", svc), execx.FakeResponse{})
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if fileExists(s.UnitPath()) {
		t.Fatal("plist must be removed")
	}

	// Real launchctl failures are reported.
	fake.On(execx.Line("launchctl", "bootout", svc), execx.FakeResponse{ExitCode: 1, Stderr: "Operation not permitted"})
	if err := s.Uninstall(ctx); !errdefs.Is(err, errdefs.KindUnavailable) {
		t.Fatalf("Uninstall error = %v", err)
	}
}

func TestSystemd(t *testing.T) {
	t.Parallel()
	cfg := t.TempDir()
	fake := execx.NewFake().Installed("systemctl")
	for _, args := range [][]string{{"daemon-reload"}, {"enable", SystemdUnit}, {"restart", SystemdUnit}, {"start", SystemdUnit}, {"stop", SystemdUnit}} {
		fake.On(execx.Line("systemctl", append([]string{"--user"}, args...)...), execx.FakeResponse{})
	}
	fake.On(execx.Line("systemctl", "--user", "disable", "--now", SystemdUnit), execx.FakeResponse{ExitCode: 5, Stderr: "Failed to disable unit: Unit file hangar.service does not exist."})
	show := execx.Line("systemctl", "--user", "show", SystemdUnit, "--property=LoadState,ActiveState,SubState,MainPID")
	fake.On(show, execx.FakeResponse{Stdout: "MainPID=0\nLoadState=not-found\nActiveState=inactive\nSubState=dead\n"})
	s, err := NewService(ServiceOptions{GOOS: "linux", Home: "/home/x", ConfigHome: cfg, Run: fake})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if s.UnitPath() != filepath.Join(cfg, "systemd", "user", SystemdUnit) {
		t.Fatalf("unit path = %s", s.UnitPath())
	}
	if err := s.Start(ctx); !errdefs.IsNotFound(err) {
		t.Fatalf("Start before install = %v", err)
	}
	st, err := s.Status(ctx)
	if err != nil || st.Installed || st.Loaded || st.Running {
		t.Fatalf("status before install = %+v, %v", st, err)
	}
	if err := s.Install(ctx, testSpec); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fake.Calls(), ","); !strings.Contains(got, "daemon-reload,systemctl --user enable hangar.service,systemctl --user restart hangar.service") {
		t.Fatalf("install calls = %s", got)
	}
	fake.On(show, execx.FakeResponse{Stdout: "MainPID=777\nLoadState=loaded\nActiveState=active\nSubState=running\n"})
	st, err = s.Status(ctx)
	if err != nil || !st.Installed || !st.Loaded || !st.Running || st.PID != 777 || st.State != "active (running)" {
		t.Fatalf("status = %+v, %v", st, err)
	}
	for _, f := range []func(context.Context) error{s.Start, s.Stop} {
		if err := f(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Uninstall(ctx); err != nil {
		t.Fatalf("uninstall must tolerate a unit systemd no longer knows: %v", err)
	}
	if fileExists(s.UnitPath()) {
		t.Fatal("unit must be removed")
	}

	// Without a user bus (containers, WSL) the error explains the alternative.
	fake.On(show, execx.FakeResponse{ExitCode: 1, Stderr: "Failed to connect to bus: No medium found"})
	if _, err := s.Status(ctx); !errdefs.Is(err, errdefs.KindFailedPrecondition) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("no bus = %v", err)
	}
}

func TestUnsupportedOS(t *testing.T) {
	t.Parallel()
	if _, err := NewService(ServiceOptions{GOOS: "windows"}); !errdefs.Is(err, errdefs.KindNotImplemented) {
		t.Fatalf("windows = %v", err)
	}
}

func testApp(t *testing.T) *app.App {
	t.Helper()
	env := map[string]string{"HANGAR_HOME": t.TempDir()}
	paths, err := config.ResolvePaths(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	a := app.New(paths, config.Default(), slog.New(slog.DiscardHandler), func(k string) string { return env[k] })
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a
}

type served struct {
	info  Info
	link  string
	errc  chan error
	stop  context.CancelFunc
	ready chan struct{}
}

func serve(t *testing.T, a *app.App, mode string) *served {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	s := &served{errc: make(chan error, 1), stop: cancel, ready: make(chan struct{})}
	go func() {
		s.errc <- Serve(ctx, a, ServeOptions{Address: "127.0.0.1:0", Mode: mode, ScanInterval: 20 * time.Millisecond, Ready: func(i Info, link string) {
			s.info, s.link = i, link
			close(s.ready)
		}})
	}()
	t.Cleanup(cancel)
	return s
}

func (s *served) waitReady(t *testing.T) {
	t.Helper()
	select {
	case <-s.ready:
	case err := <-s.errc:
		t.Fatalf("server exited: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("server did not become ready")
	}
}

func TestServeLifecycle(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	ctx := t.Context()
	if _, ok := Running(ctx, a.Paths); ok {
		t.Fatal("nothing runs yet")
	}

	fg := serve(t, a, ModeForeground)
	fg.waitReady(t)
	info, ok := Running(ctx, a.Paths)
	if !ok || info.PID != os.Getpid() || info.Mode != ModeForeground || info.Token == "" || info != fg.info {
		t.Fatalf("Running = %+v, %v (want %+v)", info, ok, fg.info)
	}
	if fi, err := os.Stat(infoPath(a.Paths)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("server.json must be private: %v %v", fi.Mode(), err)
	}

	// A second server for the same home is refused and points at the first.
	err := Serve(ctx, a, ServeOptions{Address: "127.0.0.1:0", Mode: ModeForeground})
	if !errdefs.Is(err, errdefs.KindAlreadyExists) || !strings.Contains(err.Error(), info.URL()) {
		t.Fatalf("second server = %v", err)
	}

	// The CLI signs browsers in with single-use links.
	link, err := LoginURL(ctx, info)
	if err != nil || !strings.Contains(link, "/login?code=") {
		t.Fatalf("LoginURL = %q, %v", link, err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, l := range []string{fg.link, link} {
		u, err := url.Parse(l)
		if err != nil {
			t.Fatal(err)
		}
		form := url.Values{"code": {u.Query().Get("code")}}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+info.Address+"/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("redeeming %s = %d", l, resp.StatusCode)
		}
	}
	if _, err := LoginURL(ctx, Info{Address: info.Address, Token: "wrong"}); !errdefs.Is(err, errdefs.KindUnavailable) {
		t.Fatalf("LoginURL with a wrong token = %v", err)
	}

	fg.stop()
	if err := <-fg.errc; err != nil {
		t.Fatalf("Serve returned %v after shutdown", err)
	}
	if _, ok := Running(ctx, a.Paths); ok {
		t.Fatal("a stopped server must not be reported as running")
	}
	if fileExists(infoPath(a.Paths)) {
		t.Fatal("server.json must be removed on shutdown")
	}
}

func TestStaleRunFileIsIgnored(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	if err := a.Paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	// A crashed server left its run file behind; nothing listens there.
	data := []byte(`{"pid": 99999, "address": "127.0.0.1:1", "token": "t", "mode": "service"}`)
	if err := os.WriteFile(infoPath(a.Paths), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Running(t.Context(), a.Paths); ok {
		t.Fatal("a stale run file must not count as a running server")
	}
	if err := os.WriteFile(infoPath(a.Paths), []byte("{garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Running(t.Context(), a.Paths); ok {
		t.Fatal("a corrupt run file must not count as a running server")
	}
	// A new server replaces the stale file.
	s := serve(t, a, ModeForeground)
	s.waitReady(t)
	if info, ok := Running(t.Context(), a.Paths); !ok || info.Address == "127.0.0.1:1" {
		t.Fatalf("Running = %+v, %v", info, ok)
	}
}

func TestServiceWaitsForForegroundServer(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	fg := serve(t, a, ModeForeground)
	fg.waitReady(t)

	svc := serve(t, a, ModeService)
	select {
	case <-svc.ready:
		t.Fatal("the service must wait while another server runs")
	case err := <-svc.errc:
		t.Fatalf("the service must wait, not fail: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	fg.stop()
	<-fg.errc
	svc.waitReady(t)
	if info, ok := Running(t.Context(), a.Paths); !ok || info.Mode != ModeService {
		t.Fatalf("Running = %+v, %v", info, ok)
	}
}

func TestServeRejectsNonLoopback(t *testing.T) {
	t.Parallel()
	err := Serve(t.Context(), testApp(t), ServeOptions{Address: "0.0.0.0:4264", Mode: ModeForeground})
	if !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("Serve(0.0.0.0) = %v", err)
	}
}

func TestTrimLog(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.log")
	if err := TrimLog(path, 10); err != nil {
		t.Fatalf("missing log: %v", err)
	}
	if err := os.WriteFile(path, []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := TrimLog(path, 10); err != nil || fileExists(path+".1") {
		t.Fatalf("small log must be kept: %v", err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := TrimLog(path, 10); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Size() != 0 {
		t.Fatalf("log not truncated: %d bytes", fi.Size())
	}
	if old, _ := os.ReadFile(path + ".1"); len(old) != 64 {
		t.Fatalf("rotated log = %d bytes", len(old))
	}
}
