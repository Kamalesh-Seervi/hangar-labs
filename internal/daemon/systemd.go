package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/fsutil"
)

// systemd runs hangar as a systemd user service.
type systemd struct {
	dir string
	run execx.Runner
}

func (s *systemd) Manager() string  { return "systemd" }
func (s *systemd) UnitPath() string { return filepath.Join(s.dir, SystemdUnit) }

// Unit renders the systemd service. Output goes to the journal
// (journalctl --user -u hangar).
func Unit(spec Spec) []byte {
	var b strings.Builder
	b.WriteString(`[Unit]
Description=hangar - a flight simulator for DevOps
Documentation=https://github.com/Kamalesh-Seervi/hanger-labs
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStart=`)
	for i, a := range append([]string{spec.Executable}, spec.Args...) {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(systemdQuote(a, true))
	}
	b.WriteByte('\n')
	for _, k := range sortedKeys(spec.Env) {
		b.WriteString("Environment=" + systemdQuote(k+"="+spec.Env[k], false) + "\n")
	}
	b.WriteString(`Restart=on-failure
RestartSec=10

[Install]
WantedBy=default.target
`)
	return []byte(b.String())
}

// systemdQuote double-quotes a word for a unit file: C-style escapes for
// backslashes and quotes, %% for specifiers and, in command lines, $$ for
// variable expansion.
func systemdQuote(s string, command bool) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%")
	q := r.Replace(s)
	if command {
		q = strings.ReplaceAll(q, "$", "$$")
	}
	return `"` + q + `"`
}

func (s *systemd) Install(ctx context.Context, spec Spec) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil { //nolint:gosec // standard systemd user unit directory
		return err
	}
	if err := fsutil.WriteFileAtomic(s.UnitPath(), Unit(spec), 0o644); err != nil { //nolint:gosec // systemd requires a readable unit; it holds no secrets
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", SystemdUnit}, {"restart", SystemdUnit}} {
		if _, err := s.systemctl(ctx, args...); err != nil {
			return err
		}
	}
	return nil
}

func (s *systemd) Uninstall(ctx context.Context) error {
	if _, err := s.systemctl(ctx, "disable", "--now", SystemdUnit); err != nil && !unitMissing(err) {
		return err
	}
	if err := removeIfExists(s.UnitPath()); err != nil {
		return err
	}
	_, err := s.systemctl(ctx, "daemon-reload")
	return err
}

func (s *systemd) Start(ctx context.Context) error {
	if !fileExists(s.UnitPath()) {
		return notInstalled(s)
	}
	_, err := s.systemctl(ctx, "start", SystemdUnit)
	return err
}

func (s *systemd) Stop(ctx context.Context) error {
	if !fileExists(s.UnitPath()) {
		return notInstalled(s)
	}
	_, err := s.systemctl(ctx, "stop", SystemdUnit)
	return err
}

func (s *systemd) Status(ctx context.Context) (ServiceStatus, error) {
	st := ServiceStatus{Manager: s.Manager(), Unit: s.UnitPath(), Installed: fileExists(s.UnitPath())}
	res, err := s.systemctl(ctx, "show", SystemdUnit, "--property=LoadState,ActiveState,SubState,MainPID")
	if err != nil {
		return st, err
	}
	props := map[string]string{}
	for line := range strings.SplitSeq(string(res.Stdout), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			props[k] = v
		}
	}
	st.Loaded = props["LoadState"] == "loaded"
	st.State = props["ActiveState"]
	if sub := props["SubState"]; sub != "" && sub != st.State {
		st.State += " (" + sub + ")"
	}
	st.PID, _ = strconv.Atoi(props["MainPID"])
	st.Running = props["ActiveState"] == "active" && st.PID > 0
	return st, nil
}

func (s *systemd) systemctl(ctx context.Context, args ...string) (execx.Result, error) {
	res, err := s.run.Run(ctx, execx.Cmd{Name: "systemctl", Args: append([]string{"--user"}, args...)})
	if err == nil {
		return res, nil
	}
	var ee *execx.ExitError
	if errors.As(err, &ee) {
		msg := strings.ToLower(string(ee.Result.Stderr))
		if strings.Contains(msg, "failed to connect to bus") || strings.Contains(msg, "no medium found") {
			return res, errdefs.WithHint(errdefs.Wrap(errdefs.KindFailedPrecondition, fmt.Errorf("systemd user session unavailable: %w", err)),
				"run 'hangar ui' in a terminal (or tmux) instead, or enable systemd in this environment")
		}
		if unitMissing(err) {
			return res, err
		}
		return res, errdefs.Wrap(errdefs.KindUnavailable, fmt.Errorf("systemctl --user %s: %w", args[0], err))
	}
	return res, err
}

func unitMissing(err error) bool {
	var ee *execx.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	msg := strings.ToLower(string(ee.Result.Stderr))
	return strings.Contains(msg, "not loaded") || strings.Contains(msg, "does not exist") || strings.Contains(msg, "not found")
}
