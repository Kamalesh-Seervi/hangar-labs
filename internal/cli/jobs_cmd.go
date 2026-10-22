package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/termui"
)

func newJobsCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "jobs",
		Short:   "List, follow and cancel background jobs",
		GroupID: groupOps,
	}
	cmd.AddCommand(newJobsListCmd(st), newJobsLogsCmd(st), newJobsCancelCmd(st), newJobsPruneCmd(st))
	return cmd
}

func newJobsListCmd(st *state) *cobra.Command {
	var opts jobs.ListOptions
	var status string
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List recent jobs, newest first",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, err := st.app.Jobs(cmd.Context())
			if err != nil {
				return err
			}
			opts.Lab = st.flags.lab
			opts.Status = jobs.Status(status)
			list, err := r.List(cmd.Context(), opts)
			if err != nil {
				return err
			}
			if list == nil {
				list = []jobs.Job{}
			}
			return st.printer.Print(list, func(w io.Writer) error {
				if len(list) == 0 {
					_, err := fmt.Fprintln(w, "No jobs yet.")
					return err
				}
				_, _ = fmt.Fprintln(w, "ID\tKIND\tLAB\tSTATUS\tPROGRESS\tAGE\tERROR")
				for i := range list {
					j := &list[i]
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%3.0f%%\t%s\t%s\n", j.ID, j.Kind, dash(j.Lab),
						colorStatus(st.printer.Style, j.Status), j.Progress*100, humanAge(time.Since(j.CreatedAt)), truncate(j.Error, 60))
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&opts.Kind, "kind", "", "filter by job kind")
	cmd.Flags().StringVar(&status, "status", "", "filter by status (pending, running, succeeded, failed, canceled, interrupted)")
	cmd.Flags().IntVar(&opts.Limit, "limit", 20, "maximum number of jobs to show")
	return cmd
}

func newJobsLogsCmd(st *state) *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs JOB_ID",
		Short: "Show a job's event log",
		Args:  oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			r, err := st.app.Jobs(ctx)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			tty := termui.IsTerminal(out) && st.printer.Format == termui.FormatTable
			if !follow || st.printer.Format != termui.FormatTable {
				if _, err := r.Get(ctx, args[0]); err != nil {
					return err
				}
				evs, err := r.Events(ctx, args[0], 0, 0)
				if err != nil {
					return err
				}
				if st.printer.Format != termui.FormatTable {
					if evs == nil {
						evs = []jobs.Event{}
					}
					return st.printer.Print(evs, nil)
				}
				p := termui.NewProgress(out, st.printer.Style, false, st.flags.verbose > 0)
				for _, e := range evs {
					p.Event(toProgressEvent(e))
				}
				return nil
			}
			p := termui.NewProgress(out, st.printer.Style, tty, st.flags.verbose > 0)
			p.Start()
			defer p.Stop()
			job, err := r.Follow(ctx, args[0], func(e jobs.Event) error {
				p.Event(toProgressEvent(e))
				return nil
			})
			if err != nil {
				return err
			}
			return jobOutcome(job)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream new events until the job finishes")
	return cmd
}

func newJobsCancelCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel JOB_ID",
		Short: "Cancel a running job",
		Args:  oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := st.app.Jobs(cmd.Context())
			if err != nil {
				return err
			}
			if err := r.Cancel(cmd.Context(), args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Cancellation requested for job %s\n", args[0])
			return err
		},
	}
}

func newJobsPruneCmd(st *state) *cobra.Command {
	var olderThan time.Duration
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Delete finished jobs older than a given age",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if olderThan < 0 {
				return errdefs.New(errdefs.KindInvalidArgument, "--older-than must not be negative")
			}
			r, err := st.app.Jobs(cmd.Context())
			if err != nil {
				return err
			}
			n, err := r.Prune(cmd.Context(), olderThan)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Deleted %d finished job(s)\n", n)
			return err
		},
	}
	cmd.Flags().DurationVar(&olderThan, "older-than", 30*24*time.Hour, "minimum age of jobs to delete")
	return cmd
}

// jobOutcome turns a finished job into the command's result.
func jobOutcome(j jobs.Job) error {
	switch j.Status {
	case jobs.StatusSucceeded:
		return nil
	case jobs.StatusCanceled:
		return errdefs.New(errdefs.KindCanceled, "job canceled")
	case jobs.StatusInterrupted:
		return errdefs.WithHint(errdefs.Newf(errdefs.KindUnavailable, "job %s was interrupted", j.ID),
			"re-run the original command; lab operations resume where they stopped")
	default:
		return errdefs.Newf(errdefs.KindUnknown, "job %s %s: %s", j.ID, j.Status, j.Error)
	}
}

func toProgressEvent(e jobs.Event) termui.ProgressEvent {
	return termui.ProgressEvent{
		At: e.At, Level: string(e.Level), Step: e.Step, Message: e.Message, Progress: e.Progress,
		Final:  e.Status.Terminal(),
		Failed: e.Status == jobs.StatusFailed || e.Status == jobs.StatusInterrupted || e.Status == jobs.StatusCanceled,
	}
}

func colorStatus(s termui.Style, status jobs.Status) string {
	switch status {
	case jobs.StatusSucceeded:
		return s.Green(string(status))
	case jobs.StatusFailed, jobs.StatusInterrupted:
		return s.Red(string(status))
	case jobs.StatusRunning, jobs.StatusPending:
		return s.Cyan(string(status))
	default:
		return s.Yellow(string(status))
	}
}

func humanAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// oneArg wraps cobra.ExactArgs(1) so violations are reported as usage errors.
func oneArg(cmd *cobra.Command, args []string) error {
	if err := cobra.ExactArgs(1)(cmd, args); err != nil {
		return errdefs.WithHint(errdefs.Wrap(errdefs.KindInvalidArgument, err), "usage: "+cmd.UseLine())
	}
	return nil
}
