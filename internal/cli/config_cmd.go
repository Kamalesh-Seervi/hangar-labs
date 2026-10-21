package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

func newConfigCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "config",
		Short:   "Inspect hangar's global configuration",
		GroupID: groupMeta,
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "paths",
			Short: "Show where hangar keeps configuration, state and caches",
			Args:  cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				p := st.app.Paths
				view := map[string]string{
					"config": p.ConfigFile(), "state": p.StateDir, "database": p.DBFile(), "cache": p.CacheDir,
				}
				return st.printer.Print(view, func(w io.Writer) error {
					_, err := fmt.Fprintf(w, "Config file:\t%s\nState dir:\t%s\nDatabase:\t%s\nCache dir:\t%s\n",
						p.ConfigFile(), p.StateDir, p.DBFile(), p.CacheDir)
					return err
				})
			},
		},
		&cobra.Command{
			Use:   "view",
			Short: "Print the effective configuration (file, then HANGAR_* overrides)",
			Args:  cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				return st.printer.Print(st.app.Config(), func(w io.Writer) error {
					b, err := yaml.Marshal(st.app.Config())
					if err != nil {
						return err
					}
					_, err = w.Write(b)
					return err
				})
			},
		},
		&cobra.Command{
			Use:   "validate",
			Short: "Validate the configuration file",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				// Loading already validated the file; reaching here means it is valid.
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s configuration is valid\n", st.printer.Style.Green("✓"))
				return err
			},
		},
	)
	return cmd
}
