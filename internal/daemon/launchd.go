package daemon

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/retry"
)

// launchd runs hangar as a LaunchAgent of the logged-in user.
type launchd struct {
	home string
	uid  int
	run  execx.Runner
}

func (l *launchd) Manager() string { return "launchd" }

func (l *launchd) UnitPath() string {
	return filepath.Join(l.home, "Library", "LaunchAgents", LaunchdLabel+".plist")
}

func (l *launchd) domain() string  { return "gui/" + strconv.Itoa(l.uid) }
func (l *launchd) service() string { return l.domain() + "/" + LaunchdLabel }

// Plist renders the LaunchAgent. KeepAlive restarts hangar after a crash but
// not after a clean exit.
func Plist(spec Spec) []byte {
	var b strings.Builder
	esc := func(s string) string {
		var e strings.Builder
		_ = xml.EscapeText(&e, []byte(s))
		return e.String()
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>` + LaunchdLabel + `</string>
  <key>ProgramArguments</key>
  <array>
`)
	for _, a := range append([]string{spec.Executable}, spec.Args...) {
		b.WriteString("    <string>" + esc(a) + "</string>\n")
	}
	b.WriteString("  </array>\n")
	if len(spec.Env) > 0 {
		b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
		for _, k := range sortedKeys(spec.Env) {
			b.WriteString("    <key>" + esc(k) + "</key>\n    <string>" + esc(spec.Env[k]) + "</string>\n")
		}
		b.WriteString("  </dict>\n")
	}
	if spec.OutputFile != "" {
		b.WriteString("  <key>StandardOutPath</key>\n  <string>" + esc(spec.OutputFile) + "</string>\n")
		b.WriteString("  <key>StandardErrorPath</key>\n  <string>" + esc(spec.OutputFile) + "</string>\n")
	}
	b.WriteString(`  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>ThrottleInterval</key>
  <integer>10</integer>
</dict>
</plist>
`)
	return []byte(b.String())
}

func (l *launchd) Install(ctx context.Context, spec Spec) error {
	if spec.OutputFile != "" {
		if err := os.MkdirAll(filepath.Dir(spec.OutputFile), 0o700); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(l.UnitPath()), 0o755); err != nil { //nolint:gosec // ~/Library/LaunchAgents is a standard, non-secret directory
		return err
	}
	if err := fsutil.WriteFileAtomic(l.UnitPath(), Plist(spec), 0o644); err != nil { //nolint:gosec // launchd requires a readable plist; it holds no secrets
		return err
	}
	// Unload a previous version first so the new plist takes effect.
	if err := l.bootout(ctx); err != nil {
		return err
	}
	return l.bootstrap(ctx)
}

func (l *launchd) Uninstall(ctx context.Context) error {
	if err := l.bootout(ctx); err != nil {
		return err
	}
	return removeIfExists(l.UnitPath())
}

func (l *launchd) Start(ctx context.Context) error {
	if !fileExists(l.UnitPath()) {
		return notInstalled(l)
	}
	st, err := l.Status(ctx)
	if err != nil {
		return err
	}
	if !st.Loaded {
		return l.bootstrap(ctx)
	}
	_, err = l.launchctl(ctx, "kickstart", l.service())
	return err
}

// Stop unloads the agent. It loads again at the next login (RunAtLoad), or
// with `hangar daemon start`.
func (l *launchd) Stop(ctx context.Context) error {
	if !fileExists(l.UnitPath()) {
		return notInstalled(l)
	}
	return l.bootout(ctx)
}

func (l *launchd) Status(ctx context.Context) (ServiceStatus, error) {
	st := ServiceStatus{Manager: l.Manager(), Unit: l.UnitPath(), Installed: fileExists(l.UnitPath())}
	res, err := l.launchctl(ctx, "print", l.service())
	if err != nil {
		if notLoaded(err) {
			return st, nil
		}
		return st, err
	}
	st.Loaded = true
	for line := range strings.SplitSeq(string(res.Stdout), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "state = "); ok && st.State == "" {
			st.State = v
		}
		if v, ok := strings.CutPrefix(line, "pid = "); ok && st.PID == 0 {
			st.PID, _ = strconv.Atoi(v)
		}
	}
	st.Running = st.State == "running" && st.PID > 0
	return st, nil
}

// bootstrapRetry covers launchd finishing a bootout asynchronously: an
// immediate bootstrap then fails with "5: Input/output error".
var bootstrapRetry = retry.Policy{Initial: 300 * time.Millisecond, Max: time.Second, MaxAttempts: 6, Retryable: func(err error) bool {
	var ee *execx.ExitError
	return errors.As(err, &ee) && ee.Result.ExitCode == 5
}}

func (l *launchd) bootstrap(ctx context.Context) error {
	return retry.Do(ctx, bootstrapRetry, func(ctx context.Context) error {
		_, err := l.launchctl(ctx, "bootstrap", l.domain(), l.UnitPath())
		return err
	})
}

func (l *launchd) bootout(ctx context.Context) error {
	if _, err := l.launchctl(ctx, "bootout", l.service()); err != nil && !notLoaded(err) {
		return err
	}
	return nil
}

func (l *launchd) launchctl(ctx context.Context, args ...string) (execx.Result, error) {
	res, err := l.run.Run(ctx, execx.Cmd{Name: "launchctl", Args: args})
	if err != nil {
		var ee *execx.ExitError
		if errors.As(err, &ee) && !notLoaded(err) {
			return res, errdefs.Wrap(errdefs.KindUnavailable, fmt.Errorf("launchctl %s: %w", args[0], err))
		}
	}
	return res, err
}

// notLoaded recognizes launchctl's "no such service" failures: exit status
// 113 from print, 3 or 5 from bootout depending on the macOS release.
func notLoaded(err error) bool {
	var ee *execx.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	msg := strings.ToLower(string(ee.Result.Stderr) + string(ee.Result.Stdout))
	return ee.Result.ExitCode == 113 || strings.Contains(msg, "could not find service") ||
		strings.Contains(msg, "no such process") || strings.Contains(msg, "not find specified service")
}
