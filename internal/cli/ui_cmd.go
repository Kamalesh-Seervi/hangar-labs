package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/daemon"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func newUICmd(st *state) *cobra.Command {
	var addr string
	var noOpen, pprof bool
	var scanEvery time.Duration
	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Open the web dashboard",
		Long: `Open the web dashboard. If the background service runs ('hangar daemon
install'), this signs your browser in to it; otherwise the dashboard runs in
this terminal until you press Ctrl-C.

The dashboard listens on loopback only and needs the sign-in link this
command prints or opens.`,
		Args:    cobra.NoArgs,
		GroupID: groupLab,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			open := !noOpen && st.app.Config().UI.ShouldOpenBrowser() && st.interactive()
			if info, ok := daemon.Running(ctx, st.app.Paths); ok {
				link, err := daemon.LoginURL(ctx, info)
				if err != nil {
					return err
				}
				st.showDashboard(ctx, info, link, open)
				return nil
			}
			if addr == "" {
				addr = st.app.Config().UI.Address
			}
			control := st.control()
			err := daemon.Serve(ctx, st.app, daemon.ServeOptions{
				Address: addr, Mode: daemon.ModeForeground, Pprof: pprof, ScanInterval: scanEvery,
				Control: &control, Commands: webCommands(cmd.Root()),
				Ready: func(info daemon.Info, link string) {
					st.showDashboard(ctx, info, link, open)
					_, _ = fmt.Fprintln(st.streams.Out, st.printer.Style.Dim("Press Ctrl-C to stop. Tip: 'hangar daemon install' keeps it running in the background."))
				},
			})
			if ctx.Err() != nil {
				_, _ = fmt.Fprintln(st.streams.Out, "Dashboard stopped.")
				return nil //nolint:nilerr // Ctrl-C is the normal way to stop it
			}
			return err
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "", "loopback address to listen on (default from config ui.address, 127.0.0.1:4264)")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "do not open a browser")
	cmd.Flags().BoolVar(&pprof, "pprof", false, "serve Go profiling endpoints under /debug/pprof/ (signed-in users only)")
	cmd.Flags().DurationVar(&scanEvery, "scan-interval", daemon.DefaultScanInterval, "how often to scan running labs for problems (0 disables)")
	return cmd
}

// showDashboard prints how to reach the dashboard and, if asked, opens a
// browser with a single-use sign-in link.
func (st *state) showDashboard(ctx context.Context, info daemon.Info, link string, open bool) {
	s := st.printer.Style
	out := st.streams.Out
	_, _ = fmt.Fprintf(out, "%s %s %s\n", s.Green("✓"), s.Bold("Dashboard:"), info.URL())
	_, _ = fmt.Fprintf(out, "  Sign in: %s\n", info.LoginURL())
	if open {
		if err := openBrowser(ctx, link); err != nil {
			st.app.Log.Debug("opening a browser failed", "err", err)
		} else {
			_, _ = fmt.Fprintln(out, "  Opened in your browser.")
		}
	}
}

// openBrowser opens url with the desktop's default handler.
func openBrowser(ctx context.Context, url string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	c := exec.CommandContext(ctx, opener, url) //nolint:gosec // URL built by hangar
	if err := c.Start(); err != nil {
		return err
	}
	go func() { _ = c.Wait() }()
	return nil
}

func newDaemonCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Run hangar's server in the background (launchd or systemd)",
		Long: `Manage hangar's background service. It serves the dashboard and runs
lab jobs started from it; installing it starts it at login.

macOS runs it as a launchd agent (logs in the hangar state directory), Linux
as a systemd user service (logs in the journal). Run
'loginctl enable-linger' on Linux servers to keep it running after logout.`,
		GroupID: groupOps,
	}
	cmd.AddCommand(newDaemonInstallCmd(st), newDaemonUninstallCmd(st), newDaemonStartCmd(st), newDaemonStopCmd(st),
		newDaemonStatusCmd(st), newDaemonLogsCmd(st), newDaemonRunCmd(st))
	return cmd
}

// control manages the background service for this hangar home.
func (st *state) control() daemon.Control {
	return daemon.Control{Paths: st.app.Paths, Run: st.app.Exec(), Getenv: st.getenv, ConfigFile: st.flags.configPath}
}

func (st *state) service() (daemon.Service, error) { return st.control().Service() }

func newDaemonInstallCmd(st *state) *cobra.Command {
	var addr string
	var pprof bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install and start the background service (re-run after upgrades to refresh it)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			svc, err := st.service()
			if err != nil {
				return err
			}
			if err := st.control().Install(ctx, daemon.InstallOptions{Addr: addr, Pprof: pprof}); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(st.streams.Out, "Installed %s service %s\n", svc.Manager(), svc.UnitPath())
			info, err := st.control().WaitForServer(ctx, 20*time.Second)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(st.streams.Out, "%s Server running at %s (pid %d). Open it with: %s\n",
				st.printer.Style.Green("✓"), info.URL(), info.PID, st.printer.Style.Cyan("hangar ui"))
			return nil
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "", "loopback address to listen on (default from config ui.address)")
	cmd.Flags().BoolVar(&pprof, "pprof", false, "serve Go profiling endpoints under /debug/pprof/")
	return cmd
}

func newDaemonUninstallCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Stop the background service and remove it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := st.service()
			if err != nil {
				return err
			}
			if err := svc.Uninstall(cmd.Context()); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(st.streams.Out, "Removed %s service %s\n", svc.Manager(), svc.UnitPath())
			return nil
		},
	}
}

func newDaemonStartCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Start the installed background service",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := st.service()
			if err != nil {
				return err
			}
			if err := svc.Start(cmd.Context()); err != nil {
				return err
			}
			info, err := st.control().WaitForServer(cmd.Context(), 20*time.Second)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(st.streams.Out, "Server running at %s (pid %d)\n", info.URL(), info.PID)
			return nil
		},
	}
}

func newDaemonStopCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the background service (it starts again at login)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := st.service()
			if err != nil {
				return err
			}
			if err := svc.Stop(cmd.Context()); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(st.streams.Out, "Stopped. Use 'hangar daemon uninstall' to keep it from starting at login.")
			return nil
		},
	}
}

func newDaemonStatusCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the background service and server status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out, err := st.control().Status(cmd.Context())
			if err != nil {
				return err
			}
			ss := out.Service
			return st.printer.Print(out, func(w io.Writer) error {
				s := st.printer.Style
				state := s.Yellow("not installed")
				switch {
				case ss.Running:
					state = s.Green("running") + " (pid " + strconv.Itoa(ss.PID) + ")"
				case ss.Installed && ss.Loaded:
					state = s.Yellow(dash(ss.State))
				case ss.Installed:
					state = s.Yellow("stopped")
				}
				_, _ = fmt.Fprintf(w, "Service:  %s %s\n", ss.Manager, state)
				_, _ = fmt.Fprintf(w, "Unit:     %s\n", ss.Unit)
				if out.Server != nil {
					_, _ = fmt.Fprintf(w, "Server:   %s (pid %d, %s, %s, up %s)\n", out.Server.URL, out.Server.PID, out.Server.Mode,
						out.Server.Version, humanAge(time.Since(out.Server.StartedAt)))
				} else {
					_, _ = fmt.Fprintln(w, "Server:   not running")
				}
				_, _ = fmt.Fprintf(w, "Logs:     %s\n", out.Logs)
				return nil
			})
		},
	}
}

func newDaemonLogsCmd(st *state) *cobra.Command {
	var follow bool
	var lines int
	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Show the background service's logs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := st.service()
			if err != nil {
				return err
			}
			n := strconv.Itoa(max(lines, 1))
			var c *exec.Cmd
			if svc.Manager() == "systemd" {
				args := []string{"--user", "-u", daemon.SystemdUnit, "-n", n, "--no-pager"}
				if follow {
					args = append(args, "-f")
				}
				c = exec.CommandContext(cmd.Context(), "journalctl", args...)
			} else {
				file := daemon.LogFile(st.app.Paths)
				if _, err := os.Stat(file); err != nil {
					return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "no service log at %s yet", file), "install the service with 'hangar daemon install'")
				}
				args := []string{"-n", n}
				if follow {
					args = append(args, "-f")
				}
				c = exec.CommandContext(cmd.Context(), "tail", append(args, file)...) //nolint:gosec // fixed binary, hangar-owned path
			}
			c.Stdout, c.Stderr = st.streams.Out, st.streams.ErrOut
			if err := c.Run(); err != nil && cmd.Context().Err() == nil {
				return fmt.Errorf("reading logs: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new lines")
	cmd.Flags().IntVarP(&lines, "lines", "n", 100, "number of recent lines to show")
	return cmd
}

func newDaemonRunCmd(st *state) *cobra.Command {
	var addr string
	var pprof bool
	var scanEvery time.Duration
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the server in the foreground (what the service runs)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if addr == "" {
				addr = st.app.Config().UI.Address
			}
			if err := daemon.TrimLog(daemon.LogFile(st.app.Paths), daemon.MaxLogBytes); err != nil {
				st.app.Log.Warn("could not trim the service log", "err", err)
			}
			control := st.control()
			err := daemon.Serve(ctx, st.app, daemon.ServeOptions{
				Address: addr, Mode: daemon.ModeService, Pprof: pprof, ScanInterval: scanEvery,
				Control: &control, Commands: webCommands(cmd.Root()),
			})
			if ctx.Err() != nil {
				return nil //nolint:nilerr // stopped by the service manager: a clean exit keeps it from restarting us
			}
			return err
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "", "loopback address to listen on (default from config ui.address)")
	cmd.Flags().BoolVar(&pprof, "pprof", false, "serve Go profiling endpoints under /debug/pprof/")
	cmd.Flags().DurationVar(&scanEvery, "scan-interval", daemon.DefaultScanInterval, "how often to scan running labs for problems (0 disables)")
	return cmd
}
