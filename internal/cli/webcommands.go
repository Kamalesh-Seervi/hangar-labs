package cli

import (
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/web"
)

// webCommands describes the CLI for the dashboard's console (validation
// and autocomplete) and command palette.
func webCommands(root *cobra.Command) []web.Command {
	var out []web.Command
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			if sub.Hidden || sub.Deprecated != "" {
				continue
			}
			wc := web.Command{
				Path:     strings.TrimPrefix(sub.CommandPath(), root.Name()+" "),
				Short:    sub.Short,
				Use:      sub.Use,
				Runnable: sub.Runnable(),
			}
			sub.LocalFlags().VisitAll(func(f *pflag.Flag) {
				if f.Hidden || f.Name == "help" {
					return
				}
				wc.Flags = append(wc.Flags, web.CommandFlag{
					Name: f.Name, Shorthand: f.Shorthand, Usage: f.Usage, Default: f.DefValue, Bool: f.Value.Type() == "bool",
				})
			})
			out = append(out, wc)
			walk(sub)
		}
	}
	walk(root)
	return out
}
