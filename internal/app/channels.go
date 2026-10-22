package app

import (
	"context"
	"slices"
	"strings"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/notify"
)

// ChannelInput describes a change to a notification channel. Unless Replace
// is set, empty fields keep their current value; Events and Targets change
// only when their *Set flag is true.
type ChannelInput struct {
	Type        config.ChannelType
	URLRef      string
	Events      []string
	EventsSet   bool
	MinSeverity string
	Targets     []string
	TargetsSet  bool
	Replace     bool
}

// ChannelChange reports what SaveChannel did.
type ChannelChange struct {
	Name    string
	Channel config.ChannelConfig
	Created bool
	// NeedsLogin is set when the channel's webhook URL is not stored yet.
	NeedsLogin bool
}

// ChannelTypeList names the channel types, for messages.
func ChannelTypeList() string {
	names := make([]string, 0, len(config.ChannelTypes))
	for _, t := range config.ChannelTypes {
		names = append(names, string(t))
	}
	return strings.Join(names, ", ")
}

// ChannelURLEntry is the keychain entry holding a channel's webhook URL.
func ChannelURLEntry(name string) string { return "notify-" + name }

// SaveChannel adds or updates a notification channel. Webhook channels
// default to a keychain entry that ChannelLogin fills.
func (a *App) SaveChannel(ctx context.Context, name string, in ChannelInput) (ChannelChange, error) {
	if in.Type != "" && !slices.Contains(config.ChannelTypes, in.Type) {
		return ChannelChange{}, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "unknown channel type %q", in.Type), "types: "+ChannelTypeList())
	}
	if !config.ValidName(name) {
		return ChannelChange{}, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "invalid channel name %q", name),
			"use lowercase letters, digits and dashes, e.g. team-alerts")
	}
	var out ChannelChange
	_, err := a.cfg.Update(func(c *config.Config) error {
		if c.Notify.Channels == nil {
			c.Notify.Channels = map[string]config.ChannelConfig{}
		}
		ch, exists := c.Notify.Channels[name]
		if in.Replace {
			ch = config.ChannelConfig{Type: ch.Type, URLRef: ch.URLRef}
		}
		if in.Type != "" {
			ch.Type = in.Type
		}
		if !exists && ch.Type == "" {
			return errdefs.WithHint(errdefs.New(errdefs.KindInvalidArgument, "a type is required for a new channel"), "types: "+ChannelTypeList())
		}
		if in.URLRef != "" {
			ch.URLRef = in.URLRef
		}
		if ch.Type != config.ChannelDesktop && ch.URLRef == "" {
			ch.URLRef = "keychain:" + ChannelURLEntry(name)
		}
		if ch.Type == config.ChannelDesktop {
			ch.URLRef = ""
		}
		if in.EventsSet || in.Replace {
			ch.Events = slices.Clone(in.Events)
		}
		setString(&ch.MinSeverity, in.MinSeverity, in.Replace)
		if in.TargetsSet || in.Replace {
			ch.Targets = slices.Clone(in.Targets)
		}
		c.Notify.Channels[name] = ch
		out = ChannelChange{Name: name, Channel: ch, Created: !exists}
		return nil
	})
	if err != nil {
		return ChannelChange{}, err
	}
	out.NeedsLogin = strings.HasPrefix(out.Channel.URLRef, "keychain:"+ChannelURLEntry(name)) && !a.SecretStatus(ctx, out.Channel.URLRef)
	return out, nil
}

// ChannelLogin stores a channel's webhook URL in the OS keychain.
func (a *App) ChannelLogin(ctx context.Context, name, rawURL string) (string, error) {
	ch, ok := a.Config().Notify.Channels[name]
	if !ok {
		return "", errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "notification channel %q is not configured", name), "add it first")
	}
	if ch.Type == config.ChannelDesktop {
		return "", errdefs.Newf(errdefs.KindInvalidArgument, "desktop channels have no webhook URL")
	}
	rawURL = strings.TrimSpace(rawURL)
	if err := notify.CheckURL(rawURL); err != nil {
		return "", err
	}
	entry := ChannelURLEntry(name)
	if err := a.Secrets().Set(ctx, entry, rawURL); err != nil {
		return "", err
	}
	ref := "keychain:" + entry
	_, err := a.cfg.Update(func(c *config.Config) error {
		ch, ok := c.Notify.Channels[name]
		if !ok {
			return errdefs.Newf(errdefs.KindNotFound, "notification channel %q is not configured", name)
		}
		ch.URLRef = ref
		c.Notify.Channels[name] = ch
		return nil
	})
	return ref, err
}

// RemoveChannel deletes a channel and the webhook URL hangar stored for it.
func (a *App) RemoveChannel(ctx context.Context, name string) error {
	var ref string
	if _, err := a.cfg.Update(func(c *config.Config) error {
		ch, ok := c.Notify.Channels[name]
		if !ok {
			return errdefs.Newf(errdefs.KindNotFound, "notification channel %q is not configured", name)
		}
		ref = ch.URLRef
		delete(c.Notify.Channels, name)
		return nil
	}); err != nil {
		return err
	}
	if entry, ok := strings.CutPrefix(ref, "keychain:"); ok && entry == ChannelURLEntry(name) {
		_ = a.Secrets().Delete(ctx, entry)
	}
	return nil
}

// ChannelTestResult is the outcome of a test notification.
type ChannelTestResult struct {
	Channel string `json:"channel"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// TestChannels sends a test notification to one channel (or all when name
// is empty) and reports each outcome.
func (a *App) TestChannels(ctx context.Context, name string) ([]ChannelTestResult, error) {
	chans := a.Config().Notify.Channels
	if len(chans) == 0 {
		return nil, errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "no notification channels are configured"), "add one with 'hangar notify add' or in the dashboard")
	}
	if name != "" {
		if _, ok := chans[name]; !ok {
			return nil, errdefs.Newf(errdefs.KindNotFound, "notification channel %q is not configured", name)
		}
	}
	n, resolveErr := a.Notifier(ctx)
	ev := TestEvent()
	sent := map[string]bool{}
	var results []ChannelTestResult
	for i := range n.Channels {
		ch := &n.Channels[i]
		if name != "" && ch.Name != name {
			continue
		}
		sent[ch.Name] = true
		r := ChannelTestResult{Channel: ch.Name, OK: true}
		if err := n.Send(ctx, *ch, ev); err != nil {
			r.OK, r.Error = false, err.Error()
		}
		results = append(results, r)
	}
	if resolveErr != nil {
		for _, ch := range sortedNames(chans) {
			if !sent[ch] && (name == "" || name == ch) {
				results = append(results, ChannelTestResult{Channel: ch, Error: "its webhook URL is unavailable: store it with 'hangar notify login " + ch + "' or in the dashboard"})
			}
		}
	}
	return results, nil
}

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}
