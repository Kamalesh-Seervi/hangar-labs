package cli

import (
	"cmp"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/iac"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/termui"
)

func newIaCCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "iac",
		Short: "Infrastructure as code against the lab (OpenTofu, Terraform)",
		Long: `Work on infrastructure as code against the lab. 'hangar iac init' writes an
OpenTofu or Terraform project wired to the lab: kubernetes and helm providers
using the lab's kubeconfig, state stored in the lab, and an example that
publishes an app through the lab gateway. The iac profile adds Crossplane.`,
		GroupID: groupLab,
	}
	cmd.AddCommand(newIaCInitCmd(st), newIaCPlanCmd(st))
	return cmd
}

func newIaCInitCmd(st *state) *cobra.Command {
	var name, tool string
	var force bool
	cmd := &cobra.Command{
		Use:   "init [DIR]",
		Short: "Write an OpenTofu/Terraform project for the lab",
		Args:  cobra.MaximumNArgs(1),
		Example: `  hangar iac init infra
  cd infra && tofu init && tofu apply`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			dir := "iac"
			if len(args) == 1 {
				dir = args[0]
			}
			labName, err := st.labName(ctx)
			if err != nil {
				return err
			}
			db, err := st.app.DB(ctx)
			if err != nil {
				return err
			}
			rec, err := lab.NewStore(db).Get(ctx, labName)
			if err != nil {
				return err
			}
			if rec.Kubeconfig == "" || rec.HTTPSPort == 0 {
				return errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "lab %s has no cluster yet", rec.Name), "create it with 'hangar up'")
			}
			derived := name == ""
			if derived {
				abs, err := filepath.Abs(dir)
				if err != nil {
					return err
				}
				name = strings.ToLower(filepath.Base(abs))
			}
			detected := iac.DetectTool(iac.LookPath)
			switch {
			case tool == "":
				tool = detected
				if tool == "" {
					tool = iac.Tools[0]
				}
			case tool != "tofu" && tool != "terraform":
				return errdefs.Newf(errdefs.KindInvalidArgument, "--tool must be tofu or terraform, not %q", tool)
			}
			written, err := iac.Scaffold(dir, iac.Project{
				Name: name, Lab: rec.Name, Domain: cmp.Or(rec.Spec.Spec.Domain, blueprint.DefaultDomain), HTTPSPort: rec.HTTPSPort,
				Kubeconfig: rec.Kubeconfig, Tool: tool,
			}, force)
			if err != nil {
				if derived && errdefs.Is(err, errdefs.KindInvalidArgument) {
					err = errdefs.WithHint(err, "the project name comes from the directory name; choose one with --name")
				}
				return err
			}
			s := st.printer.Style
			_, _ = fmt.Fprintf(st.streams.Out, "%s Wrote %s for lab %s: %s\n", s.Green("✓"), dir, rec.Name, strings.Join(written, ", "))
			if detected == "" {
				_, _ = fmt.Fprintf(st.streams.Out, "Install OpenTofu first: %s\n", s.Cyan("brew install opentofu"))
			}
			_, _ = fmt.Fprintf(st.streams.Out, "Next: %s\n", s.Cyan(fmt.Sprintf("cd %s && %s init && %s apply", dir, tool, tool)))
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&name, "name", "", "project name: names its namespace and state (default: the directory name)")
	f.StringVar(&tool, "tool", "", "tofu or terraform (default: whichever is installed, preferring tofu)")
	f.BoolVar(&force, "force", false, "overwrite existing files")
	return cmd
}

func newIaCPlanCmd(st *state) *cobra.Command {
	var tool string
	var refreshOnly, exitCode bool
	var lockTimeout time.Duration
	cmd := &cobra.Command{
		Use:   "plan [DIR]",
		Short: "Summarize what a plan would change, and drift",
		Long: `Plan the OpenTofu or Terraform project in DIR (default: the current directory)
and summarize the resources it would change and those changed outside the
tool (drift). Nothing is applied. The summary names attributes but never
shows their values, since plans can contain secrets.

--refresh-only checks drift alone. --exit-code exits 4 when there are changes,
for scripts and CI.`,
		Args: cobra.MaximumNArgs(1),
		Example: `  hangar iac plan infra
  hangar iac plan --refresh-only --exit-code -o json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			if tool != "" && !slices.Contains(iac.Tools, tool) {
				return errdefs.Newf(errdefs.KindInvalidArgument, "--tool must be tofu or terraform, not %q", tool)
			}
			tool = cmp.Or(tool, iac.ProjectTool(dir), iac.DetectTool(iac.LookPath))
			if tool == "" {
				return errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "neither tofu nor terraform is installed"), iac.InstallHint("tofu"))
			}
			_, _ = fmt.Fprintf(st.streams.ErrOut, "Planning %s with %s…\n", dir, tool)
			plan, err := iac.Runner{Exec: execx.OS{}, Tool: tool, Dir: dir}.Plan(cmd.Context(), iac.PlanOptions{RefreshOnly: refreshOnly, LockTimeout: lockTimeout})
			if err != nil {
				return err
			}
			view := planView{Plan: plan, Summary: plan.Counts(), Changed: plan.HasChanges()}
			if err := st.printer.Print(view, func(w io.Writer) error { return printPlan(w, st.printer.Style, tool, plan) }); err != nil {
				return err
			}
			if exitCode && plan.HasChanges() {
				return errdefs.Quiet(errdefs.ErrChangesDetected)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&tool, "tool", "", "tofu or terraform (default: the one that initialized DIR)")
	f.BoolVar(&refreshOnly, "refresh-only", false, "only check for drift")
	f.BoolVar(&exitCode, "exit-code", false, "exit 4 when there are changes")
	f.DurationVar(&lockTimeout, "lock-timeout", 30*time.Second, "how long to wait for the state lock")
	return cmd
}

// planView is the machine-readable form of a plan summary.
type planView struct {
	*iac.Plan
	Summary iac.Counts `json:"summary"`
	Changed bool       `json:"changed"`
}

func printPlan(w io.Writer, s termui.Style, tool string, p *iac.Plan) error {
	ver := tool
	if p.Version != "" {
		ver += " " + p.Version
	}
	if len(p.Drift) > 0 {
		_, _ = fmt.Fprintln(w, s.Bold(fmt.Sprintf("Changed outside %s:", tool)))
		printChanges(w, s, p.Drift)
	}
	switch {
	case p.RefreshOnly && len(p.Drift) == 0:
		_, _ = fmt.Fprintf(w, "%s No drift: the infrastructure matches the state (%s).\n", s.Green("✓"), ver)
	case p.RefreshOnly:
		noun := "resources"
		if len(p.Drift) == 1 {
			noun = "resource"
		}
		_, _ = fmt.Fprintf(w, "%d %s drifted; '%s apply -refresh-only' records the changes in the state.\n", len(p.Drift), noun, tool)
	case !p.HasChanges():
		_, _ = fmt.Fprintf(w, "%s No changes: the infrastructure matches the configuration (%s).\n", s.Green("✓"), ver)
	default:
		n := p.Counts()
		parts := []string{fmt.Sprintf("%d to add", n.Add), fmt.Sprintf("%d to change", n.Change), fmt.Sprintf("%d to destroy", n.Destroy)}
		if n.Import > 0 {
			parts = append([]string{fmt.Sprintf("%d to import", n.Import)}, parts...)
		}
		if n.Forget > 0 {
			parts = append(parts, fmt.Sprintf("%d to forget", n.Forget))
		}
		_, _ = fmt.Fprintf(w, "%s %s (%s)\n", s.Bold("Plan:"), strings.Join(parts, ", "), ver)
		printChanges(w, s, p.Changes)
		if len(p.Outputs) > 0 {
			_, _ = fmt.Fprintf(w, "Outputs that change: %s\n", strings.Join(p.Outputs, ", "))
		}
	}
	return nil
}

func printChanges(w io.Writer, s termui.Style, changes []iac.Change) {
	for i := range changes {
		c := &changes[i]
		var notes []string
		if c.PreviousAddress != "" {
			notes = append(notes, "moved from "+c.PreviousAddress)
		}
		if c.Import && c.Action != iac.ActionImport {
			notes = append(notes, "imported")
		}
		if c.Reason != "" {
			notes = append(notes, c.Reason)
		}
		detail := strings.Join(c.Attributes, ", ")
		if len(notes) > 0 {
			detail = strings.TrimSpace(detail + " (" + strings.Join(notes, "; ") + ")")
		}
		_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\n", actionStyle(s, c.Action)(c.Action.Symbol()), c.Address, s.Dim(detail))
	}
}

func actionStyle(s termui.Style, a iac.Action) func(string) string {
	switch a {
	case iac.ActionCreate, iac.ActionImport:
		return s.Green
	case iac.ActionDelete, iac.ActionReplace:
		return s.Red
	case iac.ActionUpdate, iac.ActionMove:
		return s.Yellow
	default:
		return s.Dim
	}
}
