package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/engine"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/termui"
)

// loadBlueprint reads the blueprint given with -f (default ./hangar.yaml).
func loadBlueprint(file string) (*blueprint.Lab, string, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return nil, "", err
	}
	bp, err := blueprint.Load(abs)
	if err != nil {
		return nil, "", err
	}
	return &bp, abs, nil
}

// labName picks the lab a command operates on: --lab, then ./hangar.yaml,
// then the only existing lab.
func (st *state) labName(ctx context.Context) (string, error) {
	if st.flags.lab != "" {
		return st.flags.lab, nil
	}
	if bp, err := blueprint.Load(blueprint.DefaultFile); err == nil {
		return bp.Metadata.Name, nil
	}
	db, err := st.app.DB(ctx)
	if err != nil {
		return "", err
	}
	labs, err := lab.NewStore(db).List(ctx)
	if err != nil {
		return "", err
	}
	switch len(labs) {
	case 0:
		return "", errdefs.WithHint(errdefs.New(errdefs.KindNotFound, "no labs yet"), "create one with 'hangar init' and 'hangar up'")
	case 1:
		return labs[0].Name, nil
	default:
		names := make([]string, 0, len(labs))
		for i := range labs {
			names = append(names, labs[i].Name)
		}
		return "", errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "several labs exist"),
			"choose one with --lab: "+strings.Join(names, ", "))
	}
}

// runJob runs fn as a background job while rendering its events, and
// returns the job function's own error (kind and hints intact).
func (st *state) runJob(ctx context.Context, spec jobs.Spec, fn jobs.Func) error {
	r, err := st.app.Jobs(ctx)
	if err != nil {
		return err
	}
	out := st.streams.ErrOut
	p := termui.NewProgress(out, st.style, termui.IsTerminal(out), st.flags.verbose > 0)
	p.Start()
	defer p.Stop()
	job, err := r.Start(ctx, spec, fn)
	if err != nil {
		return err
	}
	if _, err := r.Follow(ctx, job.ID, func(e jobs.Event) error {
		ev := toProgressEvent(e)
		ev.Final = false // the outcome is printed by the command itself
		if e.Status.Terminal() {
			return nil
		}
		p.Event(ev)
		return nil
	}); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	// Cancelling ctx (Ctrl-C) cancels the job too, because Start derives the
	// job's values from ctx; wait for it to stop.
	if ctx.Err() != nil {
		_ = r.Cancel(context.WithoutCancel(ctx), job.ID)
	}
	return r.Await(context.WithoutCancel(ctx), job.ID)
}

func newPlanCmd(st *state) *cobra.Command {
	var file string
	var detailed bool
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Show what 'hangar up' would change",
		Long: `Compare the blueprint with the lab and list the changes 'hangar up' would
make. Nothing is changed. With --detailed-exitcode the command exits with 4
when there are changes (like terraform plan).`,
		Args:    cobra.NoArgs,
		GroupID: groupLab,
		RunE: func(cmd *cobra.Command, _ []string) error {
			bp, _, err := loadBlueprint(file)
			if err != nil {
				return err
			}
			eng, err := st.app.Engine(cmd.Context())
			if err != nil {
				return err
			}
			plan, err := eng.Plan(cmd.Context(), bp)
			if err != nil {
				return err
			}
			if err := st.printer.Print(plan, func(w io.Writer) error { return renderPlan(w, st.printer.Style, plan) }); err != nil {
				return err
			}
			if detailed && plan.HasChanges() {
				return errdefs.Quiet(errdefs.ErrChangesDetected)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", blueprint.DefaultFile, "lab blueprint")
	cmd.Flags().BoolVar(&detailed, "detailed-exitcode", false, "exit with 4 when there are changes")
	return cmd
}

func renderPlan(w io.Writer, s termui.Style, p *engine.Plan) error {
	head := fmt.Sprintf("Lab %s (%s), gateway on 127.0.0.1:%d (https) and :%d (http)", s.Bold(p.Lab), p.Provider, p.HTTPSPort, p.HTTPPort)
	_, _ = fmt.Fprintln(w, head)
	_, _ = fmt.Fprintln(w)
	counts := map[engine.ActionKind]int{}
	for _, a := range p.Actions {
		counts[a.Kind]++
		sym, kind := "+", string(a.Kind)
		switch a.Kind {
		case engine.ActionUpgrade:
			sym = s.Yellow("~")
		case engine.ActionRepair:
			sym = s.Yellow("↻")
		case engine.ActionRemove:
			sym = s.Red("-")
		case engine.ActionStartCluster:
			sym = s.Cyan(">")
		default:
			sym = s.Green(sym)
		}
		_, _ = fmt.Fprintf(w, "  %s %-15s %-26s %s\n", sym, kind, a.Target, s.Dim(a.Reason))
	}
	if !p.HasChanges() {
		_, _ = fmt.Fprintf(w, "  %s\n", s.Green("No changes: the lab matches the blueprint."))
	}
	for _, warn := range p.Warnings {
		_, _ = fmt.Fprintf(w, "\n%s %s", s.Yellow("Warning:"), warn)
	}
	if len(p.Warnings) > 0 {
		_, _ = fmt.Fprintln(w)
	}
	_, _ = fmt.Fprintf(w, "\nPlan: %d to install, %d to upgrade, %d to repair, %d to remove; %d unchanged.\n",
		counts[engine.ActionInstall], counts[engine.ActionUpgrade], counts[engine.ActionRepair], counts[engine.ActionRemove], len(p.Unchanged))
	_, _ = fmt.Fprintf(w, "Module requests: %.1f CPUs, %.1f GiB memory.\n", float64(p.CPUMillis)/1000, float64(p.MemoryBytes)/(1<<30))
	return nil
}

func newUpCmd(st *state) *cobra.Command {
	var file string
	var force bool
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Create or update the lab described by hangar.yaml",
		Long: `Create the lab's cluster if needed, start image caches, then install,
upgrade or remove modules so the lab matches the blueprint. Safe to re-run:
unchanged modules are skipped and failed ones are retried.`,
		Args:    cobra.NoArgs,
		GroupID: groupLab,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			bp, path, err := loadBlueprint(file)
			if err != nil {
				return err
			}
			eng, err := st.app.Engine(ctx)
			if err != nil {
				return err
			}
			start := time.Now()
			err = st.runJob(ctx, jobs.Spec{Kind: "lab.up", Lab: bp.Metadata.Name}, func(ctx context.Context, rep *jobs.Reporter) error {
				_, err := eng.Up(ctx, bp, engine.UpOptions{BlueprintPath: path, Force: force}, rep)
				return err
			})
			if err != nil {
				return err
			}
			s := st.printer.Style
			_, _ = fmt.Fprintf(st.streams.Out, "%s Lab %s is ready (%s).\n\n", s.Green("✓"), s.Bold(bp.Metadata.Name), time.Since(start).Round(time.Second))
			return printEndpoints(ctx, st, eng, bp.Metadata.Name)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", blueprint.DefaultFile, "lab blueprint")
	cmd.Flags().BoolVar(&force, "force", false, "skip the memory capacity check")
	return cmd
}

func printEndpoints(ctx context.Context, st *state, eng *engine.Engine, name string) error {
	status, err := eng.Status(ctx, name)
	if err != nil {
		return err
	}
	s := st.printer.Style
	if len(status.Endpoints) > 0 {
		_, _ = fmt.Fprintln(st.streams.Out, s.Bold("Endpoints"))
		width := 0
		for i := range status.Endpoints {
			width = max(width, utf8.RuneCountInString(status.Endpoints[i].Title))
		}
		for _, ep := range status.Endpoints {
			login := ""
			if ep.HasCredentials {
				login = s.Dim("  (login: hangar creds " + ep.Ref + ")")
			}
			_, _ = fmt.Fprintf(st.streams.Out, "  %-*s  %s%s\n", width, ep.Title, ep.URL, login)
		}
		_, _ = fmt.Fprintf(st.streams.Out, "\n%s run %s once so browsers trust lab certificates.\n", s.Dim("Tip:"), s.Cyan("hangar trust"))
	}
	_, _ = fmt.Fprintf(st.streams.Out, "kubectl: %s\n", s.Cyan("export KUBECONFIG="+status.Lab.Kubeconfig))
	return nil
}

func labJobCmd(st *state, use, short, kind string, run func(ctx context.Context, eng *engine.Engine, name string, rep *jobs.Reporter) error, done string) *cobra.Command {
	return &cobra.Command{
		Use:     use,
		Short:   short,
		Args:    cobra.NoArgs,
		GroupID: groupLab,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			name, err := st.labName(ctx)
			if err != nil {
				return err
			}
			eng, err := st.app.Engine(ctx)
			if err != nil {
				return err
			}
			if err := st.runJob(ctx, jobs.Spec{Kind: kind, Lab: name}, func(ctx context.Context, rep *jobs.Reporter) error {
				return run(ctx, eng, name, rep)
			}); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(st.streams.Out, "%s Lab %s %s.\n", st.printer.Style.Green("✓"), name, done)
			return nil
		},
	}
}

func newDownCmd(st *state) *cobra.Command {
	return labJobCmd(st, "down", "Stop the lab's cluster to free CPU and memory (data is kept)", "lab.down",
		func(ctx context.Context, eng *engine.Engine, name string, rep *jobs.Reporter) error {
			return eng.Stop(ctx, name, rep)
		}, "is stopped; 'hangar resume' brings it back")
}

func newResumeCmd(st *state) *cobra.Command {
	return labJobCmd(st, "resume", "Start a stopped lab", "lab.resume",
		func(ctx context.Context, eng *engine.Engine, name string, rep *jobs.Reporter) error {
			return eng.Resume(ctx, name, rep)
		}, "is running")
}

func newDestroyCmd(st *state) *cobra.Command {
	cmd := labJobCmd(st, "destroy", "Delete the lab's cluster and data", "lab.destroy",
		func(ctx context.Context, eng *engine.Engine, name string, rep *jobs.Reporter) error {
			return eng.Destroy(ctx, name, rep)
		}, "was destroyed (image caches are kept)")
	run := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		name, err := st.labName(c.Context())
		if err != nil {
			return err
		}
		if !st.flags.yes {
			if !st.interactive() {
				return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "destroy needs confirmation"), "pass --yes to confirm non-interactively")
			}
			_, _ = fmt.Fprintf(st.streams.Out, "This deletes lab %s, its cluster and all data in it.\nType the lab name to confirm: ", st.printer.Style.Bold(name))
			line, _ := bufio.NewReader(st.streams.In).ReadString('\n')
			if strings.TrimSpace(line) != name {
				return errdefs.New(errdefs.KindCanceled, "destroy aborted")
			}
		}
		st.flags.lab = name
		return run(c, args)
	}
	return cmd
}

func newStatusCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "status",
		Short:   "Show a lab's cluster, modules and endpoints",
		Args:    cobra.NoArgs,
		GroupID: groupLab,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			name, err := st.labName(ctx)
			if err != nil {
				return err
			}
			eng, err := st.app.Engine(ctx)
			if err != nil {
				return err
			}
			status, err := eng.Status(ctx, name)
			if err != nil {
				return err
			}
			return st.printer.Print(status, func(w io.Writer) error { return renderStatus(w, st.printer.Style, status) })
		},
	}
}

func renderStatus(w io.Writer, s termui.Style, st engine.LabStatus) error {
	l := st.Lab
	_, _ = fmt.Fprintf(w, "Lab:\t%s\n", s.Bold(l.Name))
	_, _ = fmt.Fprintf(w, "Status:\t%s\n", colorLabStatus(s, l.Status))
	if l.Message != "" {
		_, _ = fmt.Fprintf(w, "Message:\t%s\n", l.Message)
	}
	_, _ = fmt.Fprintf(w, "Provider:\t%s (cluster %s)\n", l.Provider, l.ClusterName)
	nodes := make([]string, 0, len(st.Cluster.Nodes))
	for _, n := range st.Cluster.Nodes {
		nodes = append(nodes, fmt.Sprintf("%s=%s", strings.TrimPrefix(n.Name, l.ClusterName+"-"), n.State))
	}
	_, _ = fmt.Fprintf(w, "Nodes:\t%s\n", dash(strings.Join(nodes, ", ")))
	if st.ClusterMissing {
		_, _ = fmt.Fprintf(w, "Cluster:\t%s: its containers are gone (was the container engine reset?); recreate it with 'hangar up'\n", s.Red("missing"))
	}
	if st.ClockWarning != "" {
		_, _ = fmt.Fprintf(w, "Clock:\t%s\n", s.Yellow(st.ClockWarning))
	}
	_, _ = fmt.Fprintf(w, "Gateway:\thttps://*.%s:%d\n", l.Spec.Spec.Domain, l.HTTPSPort)
	_, _ = fmt.Fprintf(w, "Kubeconfig:\t%s\n", l.Kubeconfig)
	_, _ = fmt.Fprintln(w, "\nMODULE\tSTATUS\tVERSION\tUPDATED\tMESSAGE")
	for _, m := range st.Modules {
		status := string(m.Status)
		if m.Status == lab.ModuleInstalled {
			status = s.Green(status)
		} else {
			status = s.Red(status)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s ago\t%s\n", m.Module, status, dash(m.Version), humanAge(time.Since(m.UpdatedAt)), truncate(m.Message, 60))
	}
	for _, m := range st.Missing {
		_, _ = fmt.Fprintf(w, "%s\t%s\t-\t-\trun 'hangar up'\n", m, s.Yellow("pending"))
	}
	if len(st.Endpoints) > 0 {
		_, _ = fmt.Fprintln(w, "\nENDPOINT\tURL")
		for _, ep := range st.Endpoints {
			_, _ = fmt.Fprintf(w, "%s\t%s\n", ep.Ref, ep.URL)
		}
	}
	return nil
}

func colorLabStatus(s termui.Style, st lab.Status) string {
	switch st {
	case lab.StatusReady:
		return s.Green(string(st))
	case lab.StatusFailed, lab.StatusDegraded:
		return s.Red(string(st))
	default:
		return s.Yellow(string(st))
	}
}

func newListCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List labs",
		Args:    cobra.NoArgs,
		GroupID: groupLab,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := st.app.DB(cmd.Context())
			if err != nil {
				return err
			}
			labs, err := lab.NewStore(db).List(cmd.Context())
			if err != nil {
				return err
			}
			if labs == nil {
				labs = []lab.Record{}
			}
			return st.printer.Print(labs, func(w io.Writer) error {
				if len(labs) == 0 {
					_, err := fmt.Fprintln(w, "No labs yet. Create one with 'hangar init' and 'hangar up'.")
					return err
				}
				_, _ = fmt.Fprintln(w, "LAB\tSTATUS\tPROVIDER\tPROFILES\tGATEWAY\tAGE")
				for i := range labs {
					l := &labs[i]
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\thttps://*.%s:%d\t%s\n", l.Name, colorLabStatus(st.printer.Style, l.Status), l.Provider,
						dash(strings.Join(l.Spec.Spec.Profiles, ",")), l.Spec.Spec.Domain, l.HTTPSPort, humanAge(time.Since(l.CreatedAt)))
				}
				return nil
			})
		},
	}
}

func endpointArgs(st *state) cobra.CompletionFunc {
	return func(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		name, err := st.labName(cmd.Context())
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		eng, err := st.app.Engine(cmd.Context())
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		status, err := eng.Status(cmd.Context(), name)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		var out []string
		for _, ep := range status.Endpoints {
			out = append(out, ep.Ref+"\t"+ep.Title)
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

func (st *state) findEndpoint(ctx context.Context, query string) (*engine.Engine, string, engine.Endpoint, error) {
	name, err := st.labName(ctx)
	if err != nil {
		return nil, "", engine.Endpoint{}, err
	}
	eng, err := st.app.Engine(ctx)
	if err != nil {
		return nil, "", engine.Endpoint{}, err
	}
	status, err := eng.Status(ctx, name)
	if err != nil {
		return nil, "", engine.Endpoint{}, err
	}
	ep, err := engine.FindEndpoint(status.Endpoints, query)
	return eng, name, ep, err
}

func newOpenCmd(st *state) *cobra.Command {
	var printOnly bool
	cmd := &cobra.Command{
		Use:               "open ENDPOINT",
		Short:             "Open a lab endpoint (grafana, argocd, ...) in the browser",
		Args:              oneArg,
		GroupID:           groupLab,
		ValidArgsFunction: endpointArgs(st),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, _, ep, err := st.findEndpoint(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if printOnly || !st.interactive() {
				_, err := fmt.Fprintln(st.streams.Out, ep.URL)
				return err
			}
			if err := openBrowser(cmd.Context(), ep.URL); err != nil {
				_, _ = fmt.Fprintln(st.streams.Out, ep.URL)
				return nil //nolint:nilerr // printing the URL is the fallback
			}
			_, _ = fmt.Fprintf(st.streams.Out, "Opening %s\n", ep.URL)
			return nil
		},
	}
	cmd.Flags().BoolVar(&printOnly, "print", false, "print the URL instead of opening a browser")
	return cmd
}

func newCredsCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:               "creds ENDPOINT",
		Short:             "Show the login for a lab endpoint",
		Args:              oneArg,
		GroupID:           groupLab,
		ValidArgsFunction: endpointArgs(st),
		RunE: func(cmd *cobra.Command, args []string) error {
			eng, name, ep, err := st.findEndpoint(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			user, pass, err := eng.Credentials(cmd.Context(), name, ep)
			if err != nil {
				return err
			}
			view := map[string]string{"url": ep.URL, "username": user, "password": pass}
			return st.printer.Print(view, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "URL:\t%s\nUsername:\t%s\nPassword:\t%s\n", ep.URL, user, pass)
				return err
			})
		},
	}
}
