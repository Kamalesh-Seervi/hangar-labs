// Package cli implements hangar's command-line interface. Commands are thin:
// they parse input, call services from package app, and render results.
package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/telemetry"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/termui"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
)

// IOStreams are the standard streams of one invocation.
type IOStreams struct {
	In     io.Reader
	Out    io.Writer
	ErrOut io.Writer
}

// annotationSkipConfig marks commands that must work even with a broken config file.
const annotationSkipConfig = "hangar/skip-config"

type globalFlags struct {
	configPath string
	lab        string
	output     string
	noColor    bool
	verbose    int
	yes        bool
}

// state is shared by all commands of one invocation.
type state struct {
	streams   IOStreams
	getenv    func(string) string
	flags     globalFlags
	ranPreRun bool

	printer *termui.Printer
	style   termui.Style // for stderr
	app     *app.App
}

const rootLong = `hangar spins up a production-style DevOps lab on your laptop: an
OpenShift-like platform, GitOps, observability, GCP emulation and IaC. Its
AIOps copilot finds root causes, and flight-sim drills train you on realistic
failures.

Exit codes:
  0    success
  1    error
  2    usage error
  3    precondition failed (try 'hangar doctor')
  4    changes or drift detected
  130  interrupted`

// Execute runs the CLI and returns the process exit code.
func Execute(ctx context.Context, args []string, streams IOStreams, getenv func(string) string) int {
	st := &state{streams: streams, getenv: getenv}
	st.style = termui.NewStyle(termui.ColorEnabled(streams.ErrOut, hasNoColorArg(args), getenv))
	root := newRootCmd(st)
	root.SetArgs(args)
	root.SetIn(streams.In)
	root.SetOut(streams.Out)
	root.SetErr(streams.ErrOut)

	_, err := root.ExecuteContextC(ctx)
	if st.app != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		if cerr := st.app.Close(cctx); cerr != nil && err == nil {
			err = cerr
		}
		cancel()
	}
	if err == nil {
		return errdefs.ExitOK
	}
	if !st.ranPreRun && errdefs.KindOf(err) == errdefs.KindUnknown {
		// Cobra failed before running the command: bad flags, args or command name.
		err = errdefs.WithHint(errdefs.Wrap(errdefs.KindInvalidArgument, err), "run 'hangar --help' for usage")
	}
	st.printError(err)
	return errdefs.ExitCode(err)
}

func newRootCmd(st *state) *cobra.Command {
	root := &cobra.Command{
		Use:               "hangar",
		Short:             "A flight simulator for DevOps",
		Long:              rootLong,
		Version:           version.Get().Version,
		SilenceUsage:      true,
		SilenceErrors:     true,
		PersistentPreRunE: st.preRun,
		CompletionOptions: cobra.CompletionOptions{HiddenDefaultCmd: false},
	}
	root.SetVersionTemplate("{{.Version}}\n")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindInvalidArgument, err), "run 'hangar --help' for usage")
	})

	pf := root.PersistentFlags()
	pf.StringVar(&st.flags.configPath, "config", "", "path to the global config file (default $XDG_CONFIG_HOME/hangar/config.yaml)")
	pf.StringVar(&st.flags.lab, "lab", st.getenv("HANGAR_LAB"), "lab to operate on (env HANGAR_LAB)")
	pf.StringVarP(&st.flags.output, "output", "o", "table", "output format: table, json or yaml")
	pf.BoolVar(&st.flags.noColor, "no-color", false, "disable colored output (also honors NO_COLOR)")
	pf.CountVarP(&st.flags.verbose, "verbose", "v", "increase log verbosity (-v debug, -vv trace)")
	pf.BoolVarP(&st.flags.yes, "yes", "y", false, "assume yes for confirmation prompts")

	root.AddGroup(
		&cobra.Group{ID: groupLab, Title: "Lab commands:"},
		&cobra.Group{ID: groupOps, Title: "Operations commands:"},
		&cobra.Group{ID: groupMeta, Title: "Other commands:"},
	)
	root.SetHelpCommandGroupID(groupMeta)
	root.SetCompletionCommandGroupID(groupMeta)

	root.AddCommand(
		newInitCmd(st),
		newPlanCmd(st),
		newUpCmd(st),
		newStatusCmd(st),
		newListCmd(st),
		newOpenCmd(st),
		newCredsCmd(st),
		newDownCmd(st),
		newResumeCmd(st),
		newDestroyCmd(st),
		newUICmd(st),
		newDoctorCmd(st),
		newTrustCmd(st),
		newDaemonCmd(st),
		newProblemsCmd(st),
		newInvestigateCmd(st),
		newAskCmd(st),
		newApprovalsCmd(st),
		newApproveCmd(st),
		newDenyCmd(st),
		newAuditCmd(st),
		newAICmd(st),
		newNotifyCmd(st),
		newGitCmd(st),
		newCloudRunCmd(st),
		newGCPCmd(st),
		newIaCCmd(st),
		newMCPCmd(st),
		newTargetsCmd(st),
		newAttachCmd(st),
		newDetachCmd(st),
		newModuleCmd(st),
		newProfileCmd(st),
		newVersionCmd(st),
		newConfigCmd(st),
		newJobsCmd(st),
		newDocsCmd(st),
	)
	return root
}

// Command groups shown in `hangar --help`.
const (
	groupLab  = "lab"
	groupOps  = "ops"
	groupMeta = "meta"
)

func (st *state) preRun(cmd *cobra.Command, _ []string) error {
	st.ranPreRun = true
	format, err := termui.ParseFormat(st.flags.output)
	if err != nil {
		return errdefs.Wrap(errdefs.KindInvalidArgument, err)
	}
	out := cmd.OutOrStdout()
	st.printer = &termui.Printer{
		Out:    out,
		Format: format,
		Style:  termui.NewStyle(termui.ColorEnabled(out, st.flags.noColor, st.getenv)),
	}
	if skipsConfig(cmd) {
		return nil
	}

	paths, err := config.ResolvePaths(st.getenv)
	if err != nil {
		return errdefs.Wrap(errdefs.KindFailedPrecondition, err)
	}
	cfgPath, explicit := paths.ConfigFile(), st.flags.configPath != ""
	if explicit {
		cfgPath = st.flags.configPath
	}
	cfg, err := config.Load(cfgPath, explicit, st.getenv)
	if err != nil {
		return err
	}
	level, _ := telemetry.ParseLevel(cfg.Log.Level) // validated by config.Load
	switch {
	case st.flags.verbose >= 2:
		level = slog.LevelDebug - 4
	case st.flags.verbose == 1:
		level = slog.LevelDebug
	}
	logFormat, _ := telemetry.ParseLogFormat(cfg.Log.Format)
	log := telemetry.NewLogger(telemetry.LogOptions{Level: level, Format: logFormat, Writer: st.streams.ErrOut})
	// Libraries that log through slog (and the standard log package) follow
	// hangar's level and format.
	slog.SetDefault(log)
	st.app = app.New(paths, cfg, log, st.getenv, app.WithConfigFile(cfgPath))
	return nil
}

func skipsConfig(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if c.Annotations[annotationSkipConfig] == "true" {
			return true
		}
		switch c.Name() {
		case "help", "completion", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
			return true
		}
	}
	return false
}

func (st *state) printError(err error) {
	w := st.streams.ErrOut
	if errdefs.IsQuiet(err) {
		return
	}
	if errdefs.IsCanceled(err) {
		_, _ = fmt.Fprintln(w, st.style.Yellow("Interrupted."))
		return
	}
	_, _ = fmt.Fprintf(w, "%s %s\n", st.style.Red(st.style.Bold("Error:")), err)
	for _, h := range errdefs.Hints(err) {
		_, _ = fmt.Fprintf(w, "  %s %s\n", st.style.Cyan("Hint:"), h)
	}
}

// hasNoColorArg peeks at raw args so errors from flag parsing are styled correctly.
func hasNoColorArg(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--no-color" || strings.HasPrefix(a, "--no-color=true") {
			return true
		}
	}
	return false
}

// skipConfig returns annotations marking a command as config-independent.
func skipConfig() map[string]string { return map[string]string{annotationSkipConfig: "true"} }
