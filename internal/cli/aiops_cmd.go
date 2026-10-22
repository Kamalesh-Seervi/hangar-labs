package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
)

// aiTarget resolves the target of an AIOps command: an attached cluster
// when named, else the current lab.
func (st *state) aiTarget(ctx context.Context, attached string) (*app.AITarget, error) {
	if attached != "" {
		return st.app.AttachedTarget(attached)
	}
	name, err := st.labName(ctx)
	if err != nil {
		return nil, err
	}
	return st.app.LabTarget(ctx, name)
}

func newProblemsCmd(st *state) *cobra.Command {
	var target string
	var all, noScan bool
	cmd := &cobra.Command{
		Use:   "problems",
		Short: "Detect and list problems in the lab or an attached cluster",
		Long: `Scan the cluster with hangar's detection rules (no AI needed) and list
the problems found: crash loops, OOM kills, image pull failures, unschedulable
pods, Services without endpoints, failing routes, certificates and Argo CD
applications, and more. Findings about one workload are grouped into one
problem; problems resolve automatically when the findings disappear.`,
		GroupID: groupOps,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			t, err := st.aiTarget(ctx, target)
			if err != nil {
				return err
			}
			var snap *aiops.Snapshot
			if !noScan {
				if snap, _, err = st.app.Scan(ctx, t); err != nil {
					return err
				}
			}
			ps, _, err := st.app.AIOpsStores(ctx)
			if err != nil {
				return err
			}
			list, err := ps.List(ctx, aiops.ListOptions{Target: t.ID, Active: !all})
			if err != nil {
				return err
			}
			return st.printer.Print(list, func(w io.Writer) error {
				s := st.printer.Style
				if snap != nil {
					for _, warn := range snap.Warnings {
						_, _ = fmt.Fprintf(st.streams.ErrOut, "%s %s\n", s.Yellow("warning:"), warn)
					}
				}
				if len(list) == 0 {
					checked := ""
					if snap != nil {
						checked = fmt.Sprintf(" (%d pods, %d services checked)", len(snap.Pods), len(snap.Services))
					}
					_, err := fmt.Fprintf(w, "%s No problems in %s%s.\n", s.Green("✓"), t.ID, checked)
					return err
				}
				_, _ = fmt.Fprintln(w, "ID\tSEVERITY\tSTATUS\tSINCE\tPROBLEM")
				for i := range list {
					p := &list[i]
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", aiops.ShortID(p.ID), severity(s, p.Severity), p.Status, humanAge(time.Since(p.FirstSeen)), p.Title)
				}
				_, _ = fmt.Fprintf(w, "\n%s %s, or let AI find the root cause: %s\n", s.Dim("Details:"), s.Cyan("hangar problems show ID"), s.Cyan("hangar investigate ID"))
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "attached cluster to scan instead of the lab")
	cmd.Flags().BoolVar(&all, "all", false, "include resolved and closed problems")
	cmd.Flags().BoolVar(&noScan, "no-scan", false, "list stored problems without scanning")
	cmd.AddCommand(newProblemShowCmd(st), newProblemCloseCmd(st))
	return cmd
}

func severity(s styler, sev aiops.Severity) string {
	switch sev {
	case aiops.SeverityCritical:
		return s.Red(string(sev))
	case aiops.SeverityWarning:
		return s.Yellow(string(sev))
	default:
		return string(sev)
	}
}

type styler interface {
	Red(string) string
	Yellow(string) string
}

type problemDetail struct {
	aiops.Problem
	Analyses []agent.Analysis `json:"analyses,omitempty"`
}

func newProblemShowCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "show ID",
		Short: "Show a problem's findings, evidence and analyses",
		Args:  oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			ps, as, err := st.app.AIOpsStores(ctx)
			if err != nil {
				return err
			}
			p, err := ps.Get(ctx, args[0])
			if err != nil {
				return err
			}
			analyses, err := as.Analyses(ctx, p.ID, 5)
			if err != nil {
				return err
			}
			return st.printer.Print(problemDetail{Problem: p, Analyses: analyses}, func(w io.Writer) error {
				s := st.printer.Style
				_, _ = fmt.Fprintf(w, "%s\n", s.Bold(p.Title))
				_, _ = fmt.Fprintf(w, "ID %s · %s · %s · %s · first seen %s ago\n\n", aiops.ShortID(p.ID), p.Target, severity(s, p.Severity), p.Status, humanAge(time.Since(p.FirstSeen)))
				for j := range p.Findings {
					f := &p.Findings[j]
					_, _ = fmt.Fprintf(w, "%s %s on %s\n  %s\n", severity(s, f.Severity), f.Rule, f.Object, f.Detail)
					for _, e := range f.Evidence {
						_, _ = fmt.Fprintf(w, "  %s %s\n", s.Dim("event:"), e)
					}
					if rb := agent.Runbooks().ForRule(f.Rule); rb != nil {
						_, _ = fmt.Fprintf(w, "  %s %s\n", s.Dim("runbook:"), rb.Title)
					}
				}
				for i := range analyses {
					if a := &analyses[i]; a.Report != nil {
						_, _ = fmt.Fprintf(w, "\n%s (%s, %s ago, confidence %s)\n  %s\n", s.Bold("Root cause"), a.Model, humanAge(time.Since(a.CreatedAt)), a.Report.Confidence, a.Report.RootCause)
						break
					}
				}
				if len(analyses) == 0 {
					_, _ = fmt.Fprintf(w, "\nFind the root cause with: %s\n", s.Cyan("hangar investigate "+aiops.ShortID(p.ID)))
				}
				return nil
			})
		},
	}
}

func newProblemCloseCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "close ID",
		Short: "Close a problem",
		Args:  oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			ps, _, err := st.app.AIOpsStores(cmd.Context())
			if err != nil {
				return err
			}
			p, err := ps.Get(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if err := ps.SetStatus(cmd.Context(), p.ID, aiops.StatusClosed); err != nil {
				return err
			}
			_, err = fmt.Fprintf(st.streams.Out, "Closed %s: %s\n", aiops.ShortID(p.ID), p.Title)
			return err
		},
	}
}

// progress prints agent activity to stderr.
func (st *state) progress() func(agent.Event) {
	s := st.style
	return func(e agent.Event) {
		w := st.streams.ErrOut
		switch e.Kind {
		case "tool_call":
			_, _ = fmt.Fprintf(w, "  %s %s %s\n", s.Cyan("→"), e.Tool, s.Dim(compactArgs(e.Args)))
		case "tool_result":
			if e.IsError {
				_, _ = fmt.Fprintf(w, "    %s %s\n", s.Yellow("!"), truncate(firstLine(e.Text), 120))
			} else if strings.HasPrefix(e.Text, "Proposed change") {
				_, _ = fmt.Fprintf(w, "    %s %s\n", s.Yellow("⚑"), "change proposed; it waits for your approval")
			}
		}
	}
}

func compactArgs(raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return ""
	}
	var parts []string
	for _, k := range sortedNames(m) {
		parts = append(parts, fmt.Sprintf("%s=%v", k, m[k]))
	}
	return truncate(strings.Join(parts, " "), 100)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

func newInvestigateCmd(st *state) *cobra.Command {
	var providerName, export string
	var maxSteps int
	cmd := &cobra.Command{
		Use:   "investigate ID",
		Short: "Find a problem's root cause with the AI agent",
		Long: `Investigate a problem with an AI agent that uses read-only tools (describe,
logs, events, recent changes, topology, PromQL, LogQL, runbooks) and writes a
root-cause report. Every claim cites the tool calls behind it, and hangar
checks the citations.

In labs the agent may propose fixes (rollback, patch, scale, restart); they
are applied only when you approve them with 'hangar approve'. Attached
clusters are strictly read-only.`,
		GroupID: groupOps,
		Args:    oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			run, p, id, err := st.app.Investigate(ctx, args[0], app.InvestigateOptions{
				Provider: providerName, MaxSteps: maxSteps, OnEvent: st.progress(),
				OnStart: func(prov llm.Provider) {
					_, _ = fmt.Fprintf(st.streams.ErrOut, "Investigating with %s (%s)…\n", prov.Name(), prov.Model())
				},
			})
			if err != nil {
				return err
			}
			if export != "" {
				if err := os.WriteFile(export, []byte(run.Report.Markdown(&p, run.Model, time.Now())), 0o600); err != nil {
					return err
				}
			}
			return st.printer.Print(run, func(w io.Writer) error {
				st.printReport(w, run, id, export)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&providerName, "provider", "", "AI provider (default: the configured default)")
	cmd.Flags().StringVar(&export, "export", "", "also write the report as a Markdown postmortem to this file")
	cmd.Flags().IntVar(&maxSteps, "max-steps", 0, "maximum model calls (default 14)")
	return cmd
}

func (st *state) printReport(w io.Writer, run *agent.Run, analysisID, export string) {
	s := st.printer.Style
	r := run.Report
	_, _ = fmt.Fprintf(w, "\n%s %s\n  %s\n\n", s.Bold("Root cause"), s.Dim("(confidence: "+r.Confidence+")"), r.RootCause)
	_, _ = fmt.Fprintf(w, "%s\n  %s\n", s.Bold("Summary"), r.Summary)
	if r.Impact != "" {
		_, _ = fmt.Fprintf(w, "\n%s\n  %s\n", s.Bold("Impact"), r.Impact)
	}
	if len(r.Evidence) > 0 {
		_, _ = fmt.Fprintf(w, "\n%s\n", s.Bold("Evidence"))
		for _, e := range r.Evidence {
			_, _ = fmt.Fprintf(w, "  • %s %s\n", e.Claim, s.Dim("["+strings.Join(e.ToolCallIDs, ", ")+"]"))
		}
	}
	if len(r.Remediation) > 0 {
		_, _ = fmt.Fprintf(w, "\n%s\n", s.Bold("Remediation"))
		for i, m := range r.Remediation {
			_, _ = fmt.Fprintf(w, "  %d. %s (risk: %s)\n     %s\n", i+1, m.Title, m.Risk, strings.ReplaceAll(strings.TrimSpace(m.Steps), "\n", "\n     "))
			if m.ApprovalID != "" && len(m.ApprovalID) >= 8 {
				_, _ = fmt.Fprintf(w, "     %s %s\n", s.Yellow("approve with:"), s.Cyan("hangar approve "+aiops.ShortID(m.ApprovalID)))
			}
		}
	}
	if len(r.Prevention) > 0 {
		_, _ = fmt.Fprintf(w, "\n%s\n", s.Bold("Prevention"))
		for _, x := range r.Prevention {
			_, _ = fmt.Fprintf(w, "  • %s\n", x)
		}
	}
	if v := r.Validation; v != nil && len(v.Uncited) > 0 {
		note := fmt.Sprintf("%d claim(s) are not supported by a tool call", len(v.Uncited))
		if v.Downgraded {
			note += "; confidence lowered"
		}
		_, _ = fmt.Fprintf(w, "\n%s %s\n", s.Yellow("Evidence check:"), note)
	}
	_, _ = fmt.Fprintf(w, "\n%s\n", s.Dim(fmt.Sprintf("%d steps, %d tool calls, %s tokens in / %s out, model %s. Saved as analysis %s.",
		run.Steps, len(run.Calls), kilo(run.Usage.InputTokens), kilo(run.Usage.OutputTokens), run.Model, aiops.ShortID(analysisID))))
	if export != "" {
		_, _ = fmt.Fprintf(w, "%s\n", s.Dim("Postmortem written to "+export))
	}
	_, _ = fmt.Fprintf(w, "%s %s\n", s.Dim("Pending changes:"), s.Cyan("hangar approvals"))
}

func kilo(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	return fmt.Sprintf("%.1fk", float64(n)/1000)
}

func newAskCmd(st *state) *cobra.Command {
	var target, providerName string
	cmd := &cobra.Command{
		Use:     "ask QUESTION",
		Short:   "Ask the AI agent about the lab or an attached cluster",
		Example: `  hangar ask "why is podinfo slow?"` + "\n" + `  hangar ask --target prod "which pods restarted in the last hour?"`,
		GroupID: groupOps,
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			question := strings.Join(args, " ")
			t, err := st.aiTarget(ctx, target)
			if err != nil {
				return err
			}
			_, as, err := st.app.AIOpsStores(ctx)
			if err != nil {
				return err
			}
			id, err := as.StartAnalysis(ctx, agent.Analysis{Target: t.ID, Question: question, Provider: providerName, Model: "-"})
			if err != nil {
				return err
			}
			ag, err := st.app.NewAgent(ctx, t, providerName, "agent:"+id, as.Approver(id), 0)
			if err != nil {
				_ = as.FinishAnalysis(ctx, id, nil, err)
				return err
			}
			_ = as.SetAnalysisProvider(ctx, id, ag.Provider.Name(), ag.Provider.Model())
			streamed := false
			inner := st.progress()
			ag.OnEvent = func(e agent.Event) {
				if e.Kind == "text" && st.printer.Format == "table" {
					streamed = true
					_, _ = io.WriteString(st.streams.Out, e.Text)
					return
				}
				inner(e)
			}
			run, err := ag.Ask(ctx, question, nil)
			_ = as.FinishAnalysis(ctx, id, run, err)
			if err != nil {
				return err
			}
			if st.printer.Format != "table" {
				return st.printer.Print(map[string]any{"answer": run.Answer, "usage": run.Usage, "calls": len(run.Calls)}, nil)
			}
			if !streamed {
				_, _ = fmt.Fprint(st.streams.Out, run.Answer)
			}
			_, _ = fmt.Fprintln(st.streams.Out)
			return nil
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "attached cluster to ask about instead of the lab")
	cmd.Flags().StringVar(&providerName, "provider", "", "AI provider (default: the configured default)")
	return cmd
}

func newApprovalsCmd(st *state) *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:     "approvals",
		Short:   "List changes proposed by the AI agent",
		GroupID: groupOps,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, as, err := st.app.AIOpsStores(cmd.Context())
			if err != nil {
				return err
			}
			status := agent.ApprovalPending
			if all {
				status = ""
			}
			list, err := as.Approvals(cmd.Context(), status, 50)
			if err != nil {
				return err
			}
			return st.printer.Print(list, func(w io.Writer) error {
				if len(list) == 0 {
					_, err := fmt.Fprintln(w, "No pending changes.")
					return err
				}
				_, _ = fmt.Fprintln(w, "ID\tSTATUS\tTARGET\tAGE\tCHANGE")
				for i := range list {
					a := &list[i]
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", aiops.ShortID(a.ID), a.Status, a.Target, humanAge(time.Since(a.CreatedAt)), a.Summary)
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "include decided changes")
	return cmd
}

func newApproveCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "approve ID",
		Short:   "Review and apply a change proposed by the AI agent",
		GroupID: groupOps,
		Args:    oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			_, as, err := st.app.AIOpsStores(ctx)
			if err != nil {
				return err
			}
			a, err := as.Approval(ctx, args[0])
			if err != nil {
				return err
			}
			if a.Status != agent.ApprovalPending {
				return errdefs.Newf(errdefs.KindConflict, "change %s is %s, not pending", aiops.ShortID(a.ID), a.Status)
			}
			s := st.printer.Style
			out := st.streams.Out
			_, _ = fmt.Fprintf(out, "%s\n%s\n%s\n%s %s\n", s.Bold(a.Summary), s.Dim("on "+a.Target), a.Diff, s.Dim("Rollback:"), a.Rollback)
			if !st.flags.yes {
				if !st.interactive() {
					return errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "confirmation required"), "re-run with --yes")
				}
				if !st.confirm("Apply this change?") {
					_, _ = fmt.Fprintln(out, "Not applied.")
					return nil
				}
			}
			_, result, err := st.app.ApplyApproval(ctx, a.ID, currentUser())
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "%s %s\n", s.Green("✓"), result)
			return err
		},
	}
}

func newDenyCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "deny ID",
		Short:   "Reject a change proposed by the AI agent",
		GroupID: groupOps,
		Args:    oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := st.app.DenyApproval(cmd.Context(), args[0], currentUser())
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(st.streams.Out, "Denied: %s\n", a.Summary)
			return err
		},
	}
}

func newAuditCmd(st *state) *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:     "audit",
		Short:   "Show the audit log of AI tool calls and approvals",
		GroupID: groupOps,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, as, err := st.app.AIOpsStores(cmd.Context())
			if err != nil {
				return err
			}
			entries, err := as.Audit(cmd.Context(), limit)
			if err != nil {
				return err
			}
			return st.printer.Print(entries, func(w io.Writer) error {
				_, _ = fmt.Fprintln(w, "TIME\tACTOR\tTARGET\tTOOL\tOUTCOME\tDETAIL")
				for i := range entries {
					e := &entries[i]
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", e.At.Local().Format("15:04:05"), truncate(e.Actor, 20), e.Target, e.Tool, e.Outcome, truncate(e.Detail, 60))
				}
				return nil
			})
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "number of entries")
	return cmd
}

func currentUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "unknown"
}

type targetRow struct {
	Name       string `json:"name"`
	Context    string `json:"context"`
	Kubeconfig string `json:"kubeconfig,omitempty"`
	DataPolicy string `json:"dataPolicy"`
}

func newTargetsCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "targets",
		Short:   "List attached clusters (read-only AIOps targets)",
		GroupID: groupOps,
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			rows := make([]targetRow, 0, len(st.app.Config().Targets))
			for _, n := range sortedNames(st.app.Config().Targets) {
				t := st.app.Config().Targets[n]
				rows = append(rows, targetRow{Name: n, Context: t.Context, Kubeconfig: t.Kubeconfig, DataPolicy: string(t.DataPolicy)})
			}
			return st.printer.Print(rows, func(w io.Writer) error {
				if len(rows) == 0 {
					_, err := fmt.Fprintln(w, "No attached clusters. Attach one with 'hangar attach NAME --context CONTEXT'.")
					return err
				}
				_, _ = fmt.Fprintln(w, "NAME\tCONTEXT\tDATA POLICY\tKUBECONFIG")
				for _, r := range rows {
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.Name, r.Context, r.DataPolicy, dash(r.Kubeconfig))
				}
				return nil
			})
		},
	}
}

func newAttachCmd(st *state) *cobra.Command {
	var kctx, kubeconfig, policy string
	cmd := &cobra.Command{
		Use:   "attach NAME",
		Short: "Attach an existing cluster for read-only AIOps",
		Long: `Attach a cluster from your kubeconfig so 'hangar problems', 'investigate' and
'ask' can work on it. hangar never changes attached clusters: writes,
exec, attach and kubelet proxying are refused in its HTTP transport, and the
agent gets no change tools.

The data policy controls which AI providers may see the cluster's data:
local-only (default; e.g. Ollama), redacted-cloud (cloud models, with emails
and IPs pseudonymized on top of secret redaction) or cloud.`,
		GroupID: groupOps,
		Args:    oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if kctx == "" {
				return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "--context is required"), "list contexts with 'kubectl config get-contexts'")
			}
			res, err := st.app.Attach(cmd.Context(), name, app.AttachInput{Context: kctx, Kubeconfig: kubeconfig, DataPolicy: config.DataPolicy(policy)})
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(st.streams.Out, "%s Attached %s (Kubernetes %s, read-only, data policy %s). Try: hangar problems --target %s\n",
				st.printer.Style.Green("✓"), name, res.Version, policy, name)
			return err
		},
	}
	cmd.Flags().StringVar(&kctx, "context", "", "kubeconfig context (required)")
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "kubeconfig file (default: $KUBECONFIG or ~/.kube/config)")
	cmd.Flags().StringVar(&policy, "data-policy", string(config.DataPolicyLocalOnly), "local-only, redacted-cloud or cloud")
	return cmd
}

func newDetachCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "detach NAME",
		Short:   "Forget an attached cluster",
		GroupID: groupOps,
		Args:    oneArg,
		RunE: func(_ *cobra.Command, args []string) error {
			if err := st.app.Detach(args[0]); err != nil {
				return err
			}
			_, err := fmt.Fprintf(st.streams.Out, "Detached %s.\n", args[0])
			return err
		},
	}
}

// confirm asks a yes/no question on the terminal; anything but y/yes,
// including end of input, is no.
func (st *state) confirm(question string) bool {
	_, _ = fmt.Fprintf(st.streams.Out, "%s [y/N] ", question)
	line, _ := bufio.NewReader(st.streams.In).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}
