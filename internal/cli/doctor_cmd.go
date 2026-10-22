package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/doctor"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/termui"
)

func newDoctorCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check that this machine can run hangar labs",
		Long: `Check the container engine, its resources, ports, DNS, hangar's state
directory and optional tools, and explain how to fix any problem.

Exits with code 3 when a required check fails; warnings do not fail.`,
		Args:    cobra.NoArgs,
		GroupID: groupLab,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rep := st.app.Doctor().Run(cmd.Context())
			if err := st.printer.Print(rep, func(w io.Writer) error {
				return renderDoctor(w, st.printer.Style, rep)
			}); err != nil {
				return err
			}
			// The report already explains every failure; only set the exit code.
			return errdefs.Quiet(rep.Err())
		},
	}
}

func renderDoctor(w io.Writer, s termui.Style, rep doctor.Report) error {
	width := 0
	for _, r := range rep.Results {
		width = max(width, len([]rune(r.Title)))
	}
	indent := strings.Repeat(" ", 2+1+1+width+2)
	for _, r := range rep.Results {
		title := r.Title + strings.Repeat(" ", width-len([]rune(r.Title)))
		if _, err := fmt.Fprintf(w, "  %s %s  %s\n", statusIcon(s, r.Status), title, r.Message); err != nil {
			return err
		}
		if r.Hint != "" {
			if _, err := fmt.Fprintf(w, "%s%s %s\n", indent, s.Cyan("↳"), r.Hint); err != nil {
				return err
			}
		}
	}
	fails, warns := rep.Count(doctor.StatusFail), rep.Count(doctor.StatusWarn)
	var summary string
	switch {
	case fails > 0:
		summary = s.Red(fmt.Sprintf("✗ %d problem(s) must be fixed before creating a lab.", fails))
	case warns > 0:
		summary = s.Green("✓ Ready to create labs") + s.Yellow(fmt.Sprintf(" (%d warning(s)).", warns))
	default:
		summary = s.Green("✓ Ready to create labs.")
	}
	_, err := fmt.Fprintf(w, "\n%s\n", summary)
	return err
}

func statusIcon(s termui.Style, st doctor.Status) string {
	switch st {
	case doctor.StatusOK:
		return s.Green("✓")
	case doctor.StatusWarn:
		return s.Yellow("!")
	case doctor.StatusFail:
		return s.Red("✗")
	default:
		return s.Dim("·")
	}
}
