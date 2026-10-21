package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/pki"
)

func newTrustCmd(st *state) *cobra.Command {
	var uninstall bool
	cmd := &cobra.Command{
		Use:   "trust",
		Short: "Trust the hangar CA so lab URLs open without certificate warnings",
		Long: `Add hangar's local certificate authority to the operating system trust
store (on macOS, the login keychain; macOS asks you to confirm).

The CA is name-constrained: it can only sign certificates for reserved
development domains (` + strings.Join(pki.PermittedDomains, ", ") + `) and
loopback addresses, so trusting it cannot expose you to impersonation of
real websites.`,
		Args:    cobra.NoArgs,
		GroupID: groupLab,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ca, err := st.app.CA()
			if err != nil {
				return err
			}
			out := st.streams.Out
			s := st.printer.Style
			_, _ = fmt.Fprintf(out, "%s %s\n", s.Bold("CA certificate:"), ca.CertPath())
			_, _ = fmt.Fprintf(out, "%s %s\n", s.Bold("SHA-256:"), ca.Fingerprint())
			_, _ = fmt.Fprintf(out, "%s %s and loopback IPs\n\n", s.Bold("Can only sign for:"), strings.Join(pki.PermittedDomains, ", "))

			plan, err := st.app.TrustCA(cmd.Context(), uninstall)
			if err != nil {
				return err
			}
			if len(plan.Commands) > 0 {
				verb := "Trusted"
				if uninstall {
					verb = "Removed"
				}
				_, _ = fmt.Fprintf(out, "%s %s the hangar CA.\n", s.Green("✓"), verb)
			}
			if len(plan.Manual) > 0 {
				_, _ = fmt.Fprintln(out, "Run one of these (they need sudo):")
				for _, m := range plan.Manual {
					_, _ = fmt.Fprintf(out, "  %s\n", m)
				}
			}
			for _, n := range plan.Notes {
				_, _ = fmt.Fprintf(out, "%s %s\n", s.Dim("Note:"), n)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&uninstall, "uninstall", false, "remove the CA from the trust store")
	return cmd
}
