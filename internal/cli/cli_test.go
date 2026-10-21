package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/catalog"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/app"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/daemon"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/doctor"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/module"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/termui"
)

type result struct {
	code   int
	stdout string
	stderr string
}

func runCLI(t *testing.T, env map[string]string, args ...string) result {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if _, ok := env["HANGAR_HOME"]; !ok {
		env["HANGAR_HOME"] = t.TempDir()
	}
	var out, errOut bytes.Buffer
	code := Execute(t.Context(), args, IOStreams{In: strings.NewReader(""), Out: &out, ErrOut: &errOut},
		func(k string) string { return env[k] })
	return result{code: code, stdout: out.String(), stderr: errOut.String()}
}

func TestVersion(t *testing.T) {
	t.Parallel()
	r := runCLI(t, nil, "version", "--short")
	if r.code != 0 || strings.TrimSpace(r.stdout) == "" {
		t.Fatalf("version --short = %+v", r)
	}
	r = runCLI(t, nil, "version", "-o", "json")
	var v map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &v) != nil || v["platform"] == "" {
		t.Fatalf("version -o json = %+v", r)
	}
}

func TestUsageErrorsExitTwo(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"frobnicate"},
		{"jobs", "logs"},
		{"-o", "xml", "version"},
		{"version", "--bogus-flag"},
	} {
		r := runCLI(t, nil, args...)
		if r.code != errdefs.ExitUsage {
			t.Errorf("%v: exit %d, stderr %q", args, r.code, r.stderr)
		}
		if !strings.Contains(r.stderr, "Error:") {
			t.Errorf("%v: missing error message: %q", args, r.stderr)
		}
	}
}

func TestInvalidConfigFailsCommandsButNotVersion(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("log: {level: loud}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"HANGAR_HOME": home}
	r := runCLI(t, env, "config", "validate")
	if r.code != errdefs.ExitPrecondition || !strings.Contains(r.stderr, "log.level") || !strings.Contains(r.stderr, "Hint:") {
		t.Fatalf("config validate = %+v", r)
	}
	if r := runCLI(t, env, "version", "--short"); r.code != 0 {
		t.Fatalf("version must ignore a broken config: %+v", r)
	}
}

func TestExplicitMissingConfigIsUsageError(t *testing.T) {
	t.Parallel()
	r := runCLI(t, nil, "--config", filepath.Join(t.TempDir(), "nope.yaml"), "config", "view")
	if r.code != errdefs.ExitUsage {
		t.Fatalf("= %+v", r)
	}
}

func TestJobsListEmptyAndNotFound(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HANGAR_HOME": t.TempDir()}
	if r := runCLI(t, env, "jobs", "list", "-o", "json"); r.code != 0 || strings.TrimSpace(r.stdout) != "[]" {
		t.Fatalf("jobs list = %+v", r)
	}
	if r := runCLI(t, env, "jobs", "list"); r.code != 0 || !strings.Contains(r.stdout, "No jobs yet") {
		t.Fatalf("jobs list table = %+v", r)
	}
	if r := runCLI(t, env, "jobs", "logs", "01ARYZ6S41TSV4RRFFQ69G5FAV"); r.code != errdefs.ExitError || !strings.Contains(r.stderr, "not found") {
		t.Fatalf("jobs logs unknown = %+v", r)
	}
	entries, err := os.ReadDir(filepath.Join(env["HANGAR_HOME"], "state", "run"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("runner lock files must be cleaned up: %v %v", entries, err)
	}
}

func TestConfigPathsHonorHangarHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	r := runCLI(t, map[string]string{"HANGAR_HOME": home}, "config", "paths", "-o", "json")
	var paths map[string]string
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &paths) != nil {
		t.Fatalf("= %+v", r)
	}
	if paths["database"] != filepath.Join(home, "state", "hangar.db") {
		t.Fatalf("paths = %v", paths)
	}
}

func TestDocsManGeneratesPages(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if r := runCLI(t, nil, "docs", "man", "--dir", dir); r.code != 0 {
		t.Fatalf("= %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "hangar.1")); err != nil {
		t.Fatal(err)
	}
}

func TestNoColorIsHonored(t *testing.T) {
	t.Parallel()
	r := runCLI(t, map[string]string{"FORCE_COLOR": "1", "NO_COLOR": "1"}, "frobnicate")
	if strings.Contains(r.stderr, "\x1b[") {
		t.Fatalf("ANSI codes despite NO_COLOR: %q", r.stderr)
	}
	r = runCLI(t, map[string]string{"FORCE_COLOR": "1"}, "frobnicate")
	if !strings.Contains(r.stderr, "\x1b[") {
		t.Fatalf("expected colors with FORCE_COLOR: %q", r.stderr)
	}
}

func TestHumanHelpers(t *testing.T) {
	t.Parallel()
	if truncate("abcdef", 4) != "abc…" || truncate("ab\ncd", 10) != "ab cd" {
		t.Fatal("truncate")
	}
	if dash("") != "-" || dash("x") != "x" {
		t.Fatal("dash")
	}
}

func TestRenderDoctor(t *testing.T) {
	t.Parallel()
	rep := doctor.Report{Results: []doctor.Result{
		{ID: "engine", Title: "Container engine", Status: doctor.StatusFail, Message: "docker is not running", Hint: "colima start"},
		{ID: "dns", Title: "Lab DNS", Status: doctor.StatusOK, Message: "ok"},
		{ID: "tool", Title: "Ollama", Status: doctor.StatusInfo, Message: "not installed"},
	}}
	var buf bytes.Buffer
	if err := renderDoctor(&buf, termui.NewStyle(false), rep); err != nil {
		t.Fatal(err)
	}
	want := "  ✗ Container engine  docker is not running\n" +
		"                      ↳ colima start\n" +
		"  ✓ Lab DNS           ok\n" +
		"  · Ollama            not installed\n" +
		"\n✗ 1 problem(s) must be fixed before creating a lab.\n"
	if buf.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", buf.String(), want)
	}
}

func TestInitWritesBlueprint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "hangar.yaml")
	r := runCLI(t, nil, "init", "--yes", "--name", "work-like", "--profiles", "gitops", "--workers", "2", "-f", file)
	if r.code != 0 || !strings.Contains(r.stdout, "argocd") || !strings.Contains(r.stdout, "hangar up") {
		t.Fatalf("init = %+v", r)
	}
	lab, err := blueprint.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if lab.Metadata.Name != "work-like" || lab.Spec.Nodes.Workers != 2 || len(lab.Spec.Profiles) != 1 {
		t.Fatalf("lab = %+v", lab)
	}
	r = runCLI(t, nil, "init", "--yes", "-f", file)
	if r.code != errdefs.ExitError || !strings.Contains(r.stderr, "--force") {
		t.Fatalf("second init must refuse to overwrite: %+v", r)
	}
	r = runCLI(t, nil, "init", "--yes", "--profiles", "observabilty", "-f", filepath.Join(dir, "other.yaml"))
	if r.code == 0 || !strings.Contains(r.stderr, `did you mean "observability"`) {
		t.Fatalf("typo in profile = %+v", r)
	}
}

func TestInitPrompts(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	st := &state{streams: IOStreams{In: strings.NewReader("Bad Name\nmy-lab\n\nobservability\n3\n"), Out: &out, ErrOut: io.Discard}}
	st.printer = &termui.Printer{Out: &out, Style: termui.NewStyle(false)}
	c, err := module.Load(catalog.FS)
	if err != nil {
		t.Fatal(err)
	}
	o := initOptions{name: "dev", provider: "kind", profiles: DefaultProfiles, workers: 1}
	if err := promptInit(st, c, &o); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if o.name != "my-lab" || o.provider != "kind" || len(o.profiles) != 1 || o.profiles[0] != "observability" || o.workers != 3 {
		t.Fatalf("options = %+v\n%s", o, out.String())
	}
	if !strings.Contains(out.String(), "✗") {
		t.Fatal("invalid answers must be explained")
	}
}

func TestModuleAndProfileCommands(t *testing.T) {
	t.Parallel()
	r := runCLI(t, nil, "module", "list", "-o", "json")
	var mods []map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &mods) != nil || len(mods) < 10 {
		t.Fatalf("module list = %+v", r)
	}
	r = runCLI(t, nil, "module", "info", "argocd")
	if r.code != 0 || !strings.Contains(r.stdout, "OpenShift equivalent") || !strings.Contains(r.stdout, "Red Hat OpenShift GitOps") {
		t.Fatalf("module info = %+v", r)
	}
	if r := runCLI(t, nil, "module", "info", "argo"); r.code == 0 {
		t.Fatalf("unknown module must fail: %+v", r)
	}
	r = runCLI(t, nil, "profile", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "base (always)") || !strings.Contains(r.stdout, "observability") {
		t.Fatalf("profile list = %+v", r)
	}
}

func TestDefaultLabName(t *testing.T) {
	t.Parallel()
	if n := defaultLabName(); n == "" || len(n) > 40 {
		t.Fatalf("defaultLabName = %q", n)
	}
	if got := splitList(" a, ,b ,"); len(got) != 2 || got[1] != "b" {
		t.Fatalf("splitList = %q", got)
	}
}

func TestUIAttachesToRunningServer(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := map[string]string{"HANGAR_HOME": home}
	paths, err := config.ResolvePaths(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	a := app.New(paths, config.Default(), slog.New(slog.DiscardHandler), func(k string) string { return env[k] })
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan daemon.Info, 1)
	errc := make(chan error, 1)
	go func() {
		errc <- daemon.Serve(ctx, a, daemon.ServeOptions{
			Address: "127.0.0.1:0", Mode: daemon.ModeService,
			Ready: func(i daemon.Info, _ string) { ready <- i },
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-errc
		_ = a.Close(context.Background())
	})
	var info daemon.Info
	select {
	case info = <-ready:
	case err := <-errc:
		t.Fatal(err)
	}

	r := runCLI(t, env, "ui", "--no-open")
	if r.code != 0 || !strings.Contains(r.stdout, "Dashboard: "+info.URL()) || !strings.Contains(r.stdout, "/login?token=") {
		t.Fatalf("ui = %+v", r)
	}
}

func TestUIAndDaemonValidateAddresses(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"ui", "--no-open", "--addr", "0.0.0.0:4264"},
		{"daemon", "install", "--addr", "192.168.1.5:4264"},
	} {
		r := runCLI(t, nil, args...)
		if r.code != errdefs.ExitUsage || !strings.Contains(r.stderr, "loopback") {
			t.Errorf("%v = %+v", args, r)
		}
	}
	r := runCLI(t, nil, "daemon", "--help")
	for _, sub := range []string{"install", "uninstall", "start", "stop", "status", "logs", "run"} {
		if !strings.Contains(r.stdout, sub) {
			t.Errorf("daemon help lacks %q", sub)
		}
	}
}

func TestMCPConfigPrintsSnippet(t *testing.T) {
	t.Parallel()
	r := runCLI(t, nil, "mcp", "config", "--client", "claude")
	if r.code != 0 || !strings.Contains(r.stdout, `"mcpServers"`) || !strings.Contains(r.stdout, `"mcp"`) || !strings.Contains(r.stdout, "HANGAR_HOME") {
		t.Fatalf("config = %+v", r)
	}
	if r := runCLI(t, nil, "mcp", "config", "--client", "emacs"); r.code != errdefs.ExitUsage {
		t.Fatalf("unknown client = %+v", r)
	}
}

// TestMCPConfigPinsTheLab checks that the entry names the lab: clients start
// the server outside the lab's directory.
func TestMCPConfigPinsTheLab(t *testing.T) {
	t.Parallel()
	rec := func(name string) lab.Record {
		return lab.Record{Name: name, Spec: blueprint.New(name), Status: lab.StatusReady}
	}
	one := seedLabs(t, rec("dev"))
	if r := runCLI(t, one, "mcp", "config"); r.code != 0 || !strings.Contains(r.stdout, `"--lab",`) || !strings.Contains(r.stdout, `"dev"`) {
		t.Fatalf("one lab = %+v", r)
	}
	two := seedLabs(t, rec("dev"), rec("test"))
	if r := runCLI(t, two, "mcp", "config"); r.code != errdefs.ExitUsage || !strings.Contains(r.stderr, "several labs") {
		t.Fatalf("an ambiguous lab must be an error = %+v", r)
	}
	if r := runCLI(t, two, "--lab", "test", "mcp", "config"); r.code != 0 || !strings.Contains(r.stdout, `"test"`) {
		t.Fatalf("explicit lab = %+v", r)
	}
	if r := runCLI(t, two, "mcp", "config", "--target", "prod"); r.code != 0 || !strings.Contains(r.stdout, `"--target",`) || strings.Contains(r.stdout, `"--lab"`) {
		t.Fatalf("target = %+v", r)
	}
}

func TestAIProviderConfig(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := map[string]string{"HANGAR_HOME": home}
	if r := runCLI(t, env, "ai", "add", "local", "--type", "ollama", "--model", "llama3.2"); r.code != 0 || !strings.Contains(r.stdout, "Added AI provider local") {
		t.Fatalf("add = %+v", r)
	}
	r := runCLI(t, env, "ai", "add", "gpt", "--type", "openai-compatible", "--model", "gpt-x", "--key-ref", "env:OPENAI_API_KEY")
	if r.code != 0 {
		t.Fatalf("add second = %+v", r)
	}
	if r := runCLI(t, env, "ai", "default", "gpt"); r.code != 0 {
		t.Fatalf("default = %+v", r)
	}
	r = runCLI(t, env, "ai", "list", "-o", "json")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &rows); err != nil || len(rows) != 2 || rows[0]["name"] != "gpt" || rows[0]["default"] != true {
		t.Fatalf("list = %s", r.stdout)
	}
	cfg, _ := os.ReadFile(filepath.Join(home, "config.yaml"))
	if !strings.Contains(string(cfg), "default: gpt") || !strings.Contains(string(cfg), "env:OPENAI_API_KEY") {
		t.Fatalf("config = %s", cfg)
	}
	// Overrides from the environment are not persisted by edits.
	env["HANGAR_LOG_LEVEL"] = "debug"
	if r := runCLI(t, env, "ai", "add", "gpt", "--model", "gpt-y"); r.code != 0 {
		t.Fatalf("update = %+v", r)
	}
	if cfg, _ := os.ReadFile(filepath.Join(home, "config.yaml")); strings.Contains(string(cfg), "debug") || !strings.Contains(string(cfg), "gpt-y") {
		t.Fatalf("config after update = %s", cfg)
	}
	if r := runCLI(t, env, "ai", "test", "gpt"); r.code == 0 || !strings.Contains(r.stderr, "OPENAI_API_KEY") {
		t.Fatalf("test without key = %+v", r)
	}
	if r := runCLI(t, env, "ai", "add", "new"); r.code != errdefs.ExitUsage || !strings.Contains(r.stderr, "--type") {
		t.Fatalf("add without type = %+v", r)
	}
	if r := runCLI(t, env, "ai", "add", "x", "--type", "skynet"); r.code == 0 {
		t.Fatalf("invalid type accepted: %+v", r)
	}
	if r := runCLI(t, env, "ai", "remove", "gpt"); r.code != 0 {
		t.Fatalf("remove = %+v", r)
	}
	if cfg, _ := os.ReadFile(filepath.Join(home, "config.yaml")); strings.Contains(string(cfg), "default: gpt") {
		t.Fatalf("removing the default must clear it: %s", cfg)
	}
	if r := runCLI(t, env, "attach", "prod"); r.code != errdefs.ExitUsage || !strings.Contains(r.stderr, "--context") {
		t.Fatalf("attach without context = %+v", r)
	}
	if r := runCLI(t, env, "problems", "--target", "prod"); r.code == 0 || !strings.Contains(r.stderr, "not found") {
		t.Fatalf("unknown target = %+v", r)
	}
	if r := runCLI(t, env, "approvals"); r.code != 0 || !strings.Contains(r.stdout, "No pending changes") {
		t.Fatalf("approvals = %+v", r)
	}
}
