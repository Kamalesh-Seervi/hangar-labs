package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/gcpemu"
)

func newGCPCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gcp",
		Short: "Use the gcp profile's Pub/Sub, Firestore, Spanner, Cloud Storage and BigQuery emulators",
		Long: `Point Google Cloud client libraries at the gcp profile's emulators.

Workloads in the lab use the in-cluster addresses ('hangar gcp env'). From
this machine, run 'hangar gcp forward' and use the local addresses it
prints ('hangar gcp env --local' prints the default ones). Cloud Storage,
Pub/Sub and BigQuery also answer over HTTPS through the lab gateway, e.g.
https://storage.<lab domain>:<port>.`,
		GroupID: groupLab,
		Example: `  hangar gcp forward                      # in one terminal
  eval "$(hangar gcp env --local)"        # in another
  gcloud pubsub topics list --project hangar-lab`,
	}
	cmd.AddCommand(newGCPEnvCmd(st), newGCPForwardCmd(st))
	return cmd
}

func printVars(st *state, vars []gcpemu.Var) error {
	return st.printer.Print(vars, func(w io.Writer) error {
		for _, v := range vars {
			_, _ = fmt.Fprintf(w, "export %s=%s\n", v.Name, v.Value)
		}
		return nil
	})
}

func newGCPEnvCmd(st *state) *cobra.Command {
	var local bool
	cmd := &cobra.Command{
		Use:   "env",
		Short: "Print the variables that point client libraries at the emulators",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if local {
				return printVars(st, gcpemu.Local(nil))
			}
			return printVars(st, gcpemu.InCluster())
		},
	}
	cmd.Flags().BoolVar(&local, "local", false, "addresses on this machine, for use with 'hangar gcp forward'")
	return cmd
}

func newGCPForwardCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "forward",
		Short: "Forward the emulators to this machine until interrupted",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			labName, err := st.labName(ctx)
			if err != nil {
				return err
			}
			var printErr error
			err = st.app.ForwardGCP(ctx, labName, func(vars []gcpemu.Var, started int) {
				printErr = printVars(st, vars)
				_, _ = fmt.Fprintf(st.streams.ErrOut, "Forwarding %d emulators from lab %s; press Ctrl-C to stop.\n", started, labName)
			}, func(msg string) {
				_, _ = fmt.Fprintf(st.streams.ErrOut, "%s %s\n", st.printer.Style.Yellow("warning:"), msg)
			})
			if err != nil {
				return err
			}
			return printErr
		},
	}
}
