package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func newNotifyCmd(st *state) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "notify",
		Short: "Send problem notifications to Slack, Teams, Google Chat, Discord or the desktop",
		Long: `Tell people when problems open, escalate or resolve, when an AI analysis
finishes and when a fix waits for approval.

Channel types:
  slack        Slack incoming webhook
  teams        Microsoft Teams workflow ("Post to a channel when a webhook
               request is received") or a legacy incoming webhook
  googlechat   Google Chat space webhook
  discord      Discord channel webhook
  webhook      any HTTPS endpoint; the event is posted as JSON
  desktop      a notification on this machine (macOS, or notify-send on Linux)

Webhook URLs are credentials: 'hangar notify login' stores them in the OS
keychain, and the config file only references them.`,
		GroupID: groupOps,
		Example: `  hangar notify add team --type slack --min-severity critical
  hangar notify login team             # paste the webhook URL
  hangar notify add laptop --type desktop
  hangar notify test`,
	}
	cmd.AddCommand(newNotifyListCmd(st), newNotifyAddCmd(st), newNotifyLoginCmd(st), newNotifyRemoveCmd(st), newNotifyTestCmd(st))
	return cmd
}

type channelRow struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	URLRef      string   `json:"urlRef,omitempty"`
	Events      []string `json:"events,omitempty"`
	MinSeverity string   `json:"minSeverity"`
	Targets     []string `json:"targets,omitempty"`
}

func newNotifyListCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List notification channels",
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			chans := st.app.Config().Notify.Channels
			rows := make([]channelRow, 0, len(chans))
			for _, name := range sortedNames(chans) {
				c := chans[name]
				rows = append(rows, channelRow{Name: name, Type: string(c.Type), URLRef: c.URLRef, Events: c.Events, MinSeverity: cmpOr(c.MinSeverity, "warning"), Targets: c.Targets})
			}
			return st.printer.Print(rows, func(w io.Writer) error {
				if len(rows) == 0 {
					_, err := fmt.Fprintln(w, "No notification channels. Add one with 'hangar notify add' (see 'hangar notify --help').")
					return err
				}
				_, _ = fmt.Fprintln(w, "NAME\tTYPE\tEVENTS\tMIN SEVERITY\tTARGETS\tURL")
				for _, r := range rows {
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, r.Type, cmpOr(strings.Join(r.Events, ","), "all"), r.MinSeverity,
						cmpOr(strings.Join(r.Targets, ","), "all"), dash(r.URLRef))
				}
				return nil
			})
		},
	}
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func newNotifyAddCmd(st *state) *cobra.Command {
	var typ, urlRef, minSeverity string
	var events, targets []string
	cmd := &cobra.Command{
		Use:   "add NAME",
		Short: "Add or update a notification channel",
		Args:  oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if _, exists := st.app.Config().Notify.Channels[name]; !exists && typ == "" {
				return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "--type is required for a new channel"), "types: "+app.ChannelTypeList())
			}
			ch, err := st.app.SaveChannel(cmd.Context(), name, app.ChannelInput{
				Type: config.ChannelType(typ), URLRef: urlRef, Events: events, EventsSet: cmd.Flags().Changed("events"),
				MinSeverity: minSeverity, Targets: targets, TargetsSet: cmd.Flags().Changed("targets"),
			})
			if err != nil {
				return err
			}
			verb := "Added"
			if !ch.Created {
				verb = "Updated"
			}
			_, _ = fmt.Fprintf(st.streams.Out, "%s notification channel %s (%s).\n", verb, name, ch.Channel.Type)
			if ch.NeedsLogin {
				_, _ = fmt.Fprintf(st.streams.Out, "Next: store its webhook URL with 'hangar notify login %s', then 'hangar notify test %s'.\n", name, name)
				return nil
			}
			_, _ = fmt.Fprintf(st.streams.Out, "Check it with 'hangar notify test %s'.\n", name)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&typ, "type", "", "channel type: "+app.ChannelTypeList())
	f.StringVar(&urlRef, "url-ref", "", "webhook URL reference: keychain:NAME or env:VAR (default: keychain:notify-NAME, set by 'hangar notify login')")
	f.StringSliceVar(&events, "events", nil, "events to send (default all): "+strings.Join(config.Events, ", "))
	f.StringVar(&minSeverity, "min-severity", "", "least severe problem to send: info, warning (default) or critical")
	f.StringSliceVar(&targets, "targets", nil, "only these labs or attached clusters, by name (default all)")
	return cmd
}

func newNotifyLoginCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "login NAME",
		Short: "Store a channel's webhook URL in the OS keychain",
		Long:  "Store a channel's webhook URL in the OS keychain. The URL is read from the terminal without echo, or from standard input.",
		Args:  oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			ch, ok := st.app.Config().Notify.Channels[name]
			if !ok {
				return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "notification channel %q is not configured", name), "add it first with 'hangar notify add'")
			}
			if ch.Type == config.ChannelDesktop {
				return errdefs.Newf(errdefs.KindInvalidArgument, "desktop channels have no webhook URL")
			}
			raw, err := st.readSecret("Webhook URL for "+name+": ", `echo "$WEBHOOK_URL" | hangar notify login `+name)
			if err != nil {
				return err
			}
			if _, err := st.app.ChannelLogin(cmd.Context(), name, raw); err != nil {
				return err
			}
			entry := app.ChannelURLEntry(name)
			_, err = fmt.Fprintf(st.streams.Out, "Stored the webhook URL in the keychain (keychain:%s). Check it with 'hangar notify test %s'.\n", entry, name)
			return err
		},
	}
}

func newNotifyRemoveCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:     "remove NAME",
		Aliases: []string{"rm"},
		Short:   "Remove a notification channel and its stored webhook URL",
		Args:    oneArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := st.app.RemoveChannel(cmd.Context(), name); err != nil {
				return err
			}
			_, err := fmt.Fprintf(st.streams.Out, "Removed notification channel %s.\n", name)
			return err
		},
	}
}

func newNotifyTestCmd(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "test [NAME]",
		Short: "Send a test notification to one channel or all",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
			defer cancel()
			results, err := st.app.TestChannels(ctx, firstArg(args))
			if err != nil {
				return err
			}
			failed := 0
			for _, r := range results {
				if !r.OK {
					failed++
				}
			}
			if err := st.printer.Print(results, func(w io.Writer) error {
				s := st.printer.Style
				for _, r := range results {
					if r.OK {
						_, _ = fmt.Fprintf(w, "%s %s: sent\n", s.Green("✓"), r.Channel)
					} else {
						_, _ = fmt.Fprintf(w, "%s %s: %s\n", s.Red("✗"), r.Channel, r.Error)
					}
				}
				return nil
			}); err != nil {
				return err
			}
			if failed > 0 {
				return errdefs.Newf(errdefs.KindUnavailable, "%d of %d channels failed", failed, len(results))
			}
			return nil
		},
	}
}
