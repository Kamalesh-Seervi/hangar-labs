package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
)

func newVersionCmd(st *state) *cobra.Command {
	var short bool
	cmd := &cobra.Command{
		Use:         "version",
		Short:       "Print version information",
		Args:        cobra.NoArgs,
		GroupID:     groupMeta,
		Annotations: skipConfig(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := version.Get()
			if short {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), info.Version)
				return err
			}
			return st.printer.Print(info, func(w io.Writer) error {
				modified := ""
				if info.Modified {
					modified = " (modified)"
				}
				_, err := fmt.Fprintf(w, "Version:\t%s\nCommit:\t%s%s\nBuilt:\t%s\nGo:\t%s\nPlatform:\t%s\n",
					info.Version, info.Commit, modified, info.Date, info.GoVersion, info.Platform)
				return err
			})
		},
	}
	cmd.Flags().BoolVar(&short, "short", false, "print only the version number")
	return cmd
}
