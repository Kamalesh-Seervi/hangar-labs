// Package notify tells people about problems: chat webhooks (Slack,
// Microsoft Teams, Google Chat, Discord), a generic JSON webhook and
// desktop notifications.
//
// Delivery is best effort and bounded in time: a broken channel is
// reported, never a reason to fail the scan or investigation behind the
// event. Webhook URLs are credentials, so they never appear in errors.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/retry"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
)

// Event is something worth telling people about.
type Event struct {
	// Kind is one of config.EventOpened, EventEscalated, EventResolved,
	// EventRCA or EventApproval.
	Kind string `json:"kind"`
	// Target is the target ID ("lab/e2e"); TargetName its name ("e2e").
	Target     string `json:"target"`
	TargetName string `json:"targetName"`
	Severity   string `json:"severity"`
	// Title is one line; Text optional detail lines.
	Title      string    `json:"title"`
	Text       string    `json:"text,omitempty"`
	ProblemID  string    `json:"problemId,omitempty"`
	ApprovalID string    `json:"approvalId,omitempty"`
	URL        string    `json:"url,omitempty"`
	Command    string    `json:"command,omitempty"`
	At         time.Time `json:"at"`
}

// Headline summarizes the event: "Problem opened in lab e2e".
func (e Event) Headline() string {
	what := map[string]string{
		config.EventOpened: "Problem opened", config.EventEscalated: "Problem escalated", config.EventResolved: "Problem resolved",
		config.EventRCA: "Root cause found", config.EventApproval: "Fix waiting for approval",
	}[e.Kind]
	if what == "" {
		what = "Notification"
	}
	where := e.TargetName
	if kind, name, ok := strings.Cut(e.Target, "/"); ok {
		where = map[string]string{"lab": "lab ", "cluster": "cluster "}[kind] + name
	}
	if where == "" {
		return what
	}
	return what + " in " + where
}

// icon marks an event by outcome and severity.
func (e Event) icon() string {
	switch {
	case e.Kind == config.EventResolved:
		return "✅"
	case e.Kind == config.EventRCA:
		return "🧠"
	case e.Kind == config.EventApproval:
		return "✋"
	case e.Severity == "critical":
		return "🔴"
	case e.Severity == "warning":
		return "🟠"
	default:
		return "🔵"
	}
}

// Channel is a configured destination with its resolved webhook URL.
type Channel struct {
	Name   string
	Config config.ChannelConfig
	URL    string
}

// CheckURL accepts https webhooks, and http ones on loopback (for local
// relays and tests).
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errdefs.New(errdefs.KindInvalidArgument, "the webhook URL is not a valid URL")
	}
	switch {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"):
		return nil
	}
	return errdefs.New(errdefs.KindInvalidArgument, "the webhook URL must use https")
}

// Notifier delivers events.
type Notifier struct {
	Channels []Channel
	HTTP     *http.Client
	Log      *slog.Logger
	// Desktop shows a desktop notification; nil uses the operating system's.
	Desktop func(ctx context.Context, title, subtitle, body string, urgent bool) error
	// MaxPerBatch is how many events of one kind a channel gets one by one;
	// more are summarized in a digest (default 5).
	MaxPerBatch int
}

// Notify delivers events to every channel that wants them, channels in
// parallel. Errors name the channel and are joined.
func (n *Notifier) Notify(ctx context.Context, events ...Event) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for i := range n.Channels {
		ch := &n.Channels[i]
		var mine []Event
		for j := range events {
			if Wants(ch.Config, events[j]) {
				mine = append(mine, events[j])
			}
		}
		if len(mine) == 0 {
			continue
		}
		wg.Go(func() {
			for _, e := range batch(mine, n.maxPerBatch()) { //nolint:gocritic // a few events per channel
				if err := n.Send(ctx, *ch, e); err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
					return
				}
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (n *Notifier) maxPerBatch() int {
	if n.MaxPerBatch > 0 {
		return n.MaxPerBatch
	}
	return 5
}

// Wants reports whether a channel takes an event: its kind, the severity
// of the problem behind it and its target.
func Wants(c config.ChannelConfig, e Event) bool {
	if len(c.Events) > 0 && !slices.Contains(c.Events, e.Kind) {
		return false
	}
	if severityRank(e.Severity) < severityRank(cmpOr(c.MinSeverity, "warning")) {
		return false
	}
	return len(c.Targets) == 0 || slices.Contains(c.Targets, e.TargetName) || slices.Contains(c.Targets, e.Target)
}

func severityRank(s string) int {
	switch s {
	case "critical":
		return 3
	case "warning":
		return 2
	case "info":
		return 1
	}
	return 2 // events without a severity (approvals) count as warnings
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// batch keeps the first max events of each kind and folds the rest into a
// digest per kind and target, so a lab-wide outage is one message, not
// fifty.
func batch(events []Event, maxPer int) []Event {
	type key struct{ kind, target string }
	byKey := map[key][]Event{}
	var order []key
	for i := range events {
		k := key{events[i].Kind, events[i].Target}
		if _, ok := byKey[k]; !ok {
			order = append(order, k)
		}
		byKey[k] = append(byKey[k], events[i])
	}
	var out []Event
	for _, k := range order {
		es := byKey[k]
		if len(es) <= maxPer {
			out = append(out, es...)
			continue
		}
		slices.SortStableFunc(es, func(a, b Event) int { return severityRank(b.Severity) - severityRank(a.Severity) })
		d := es[0]
		d.Title = fmt.Sprintf("%d problems", len(es))
		d.ProblemID, d.ApprovalID, d.Command = "", "", ""
		var lines []string
		for i := range es {
			if i == 10 {
				lines = append(lines, fmt.Sprintf("…and %d more", len(es)-10))
				break
			}
			lines = append(lines, "• "+es[i].Title)
		}
		d.Text = strings.Join(lines, "\n")
		out = append(out, d)
	}
	return out
}

// Send delivers one event to one channel.
func (n *Notifier) Send(ctx context.Context, ch Channel, e Event) error {
	if ch.Config.Type == config.ChannelDesktop {
		show := n.Desktop
		if show == nil {
			show = desktop
		}
		if err := show(ctx, "hangar: "+e.Headline(), e.Title, cmpOr(e.Command, e.Text), e.Severity == "critical"); err != nil {
			return fmt.Errorf("notification channel %s: %w", ch.Name, err)
		}
		return nil
	}
	body, err := Payload(ch.Config.Type, e)
	if err != nil {
		return fmt.Errorf("notification channel %s: %w", ch.Name, err)
	}
	if err := CheckURL(ch.URL); err != nil {
		return fmt.Errorf("notification channel %s: %w", ch.Name, err)
	}
	if err := n.post(ctx, ch.URL, body); err != nil {
		return fmt.Errorf("notification channel %s: %w", ch.Name, err)
	}
	if n.Log != nil {
		n.Log.Debug("notification sent", "channel", ch.Name, "kind", e.Kind)
	}
	return nil
}

// deliveryError is a failed attempt, without the URL.
type deliveryError struct {
	status int
	msg    string
}

func (e *deliveryError) Error() string {
	if e.status == 0 {
		return e.msg
	}
	return "HTTP " + strconv.Itoa(e.status) + ": " + e.msg
}

func (n *Notifier) post(ctx context.Context, rawURL string, body []byte) error {
	hc := n.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	policy := retry.Policy{Initial: 500 * time.Millisecond, Max: 2 * time.Second, MaxAttempts: 3, Retryable: func(err error) bool {
		var de *deliveryError
		return errors.As(err, &de) && (de.status == 0 || de.status == http.StatusTooManyRequests || de.status >= 500)
	}}
	return retry.Do(ctx, policy, func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
		if err != nil {
			return retry.Permanent(errors.New("the webhook URL is not valid"))
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "hangar/"+version.Get().Version)
		resp, err := hc.Do(req)
		if err != nil {
			// *url.Error embeds the URL, which is a secret.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return &deliveryError{msg: err.Error()}
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if resp.StatusCode >= 300 {
			return &deliveryError{status: resp.StatusCode, msg: cut(strings.TrimSpace(string(raw)), 200)}
		}
		return nil
	})
}

// Payload renders an event in a channel type's webhook format.
func Payload(t config.ChannelType, e Event) ([]byte, error) {
	switch t {
	case config.ChannelSlack:
		return json.Marshal(slackPayload(e))
	case config.ChannelTeams:
		return json.Marshal(teamsPayload(e))
	case config.ChannelGoogleChat:
		return json.Marshal(map[string]string{"text": chatText(e, "*", googleLink)})
	case config.ChannelDiscord:
		return json.Marshal(discordPayload(e))
	case config.ChannelWebhook:
		return json.Marshal(struct {
			Source   string `json:"source"`
			Version  int    `json:"version"`
			Headline string `json:"headline"`
			Event
		}{"hangar", 1, e.Headline(), e})
	case config.ChannelDesktop:
		return nil, errdefs.New(errdefs.KindInvalidArgument, "desktop channels have no webhook payload")
	}
	return nil, errdefs.Newf(errdefs.KindInvalidArgument, "unknown channel type %q", t)
}

// chatText renders an event for chat tools with lightweight markup.
func chatText(e Event, bold string, link func(url, text string) string) string {
	var b strings.Builder
	b.WriteString(e.icon() + " " + bold + e.Headline() + bold + "\n" + e.Title)
	if e.Text != "" {
		b.WriteString("\n" + e.Text)
	}
	var tail []string
	if e.Command != "" {
		tail = append(tail, "`"+e.Command+"`")
	}
	if e.URL != "" {
		tail = append(tail, link(e.URL, "Open in hangar"))
	}
	if len(tail) > 0 {
		b.WriteString("\n" + strings.Join(tail, " · "))
	}
	return b.String()
}

func googleLink(u, text string) string { return "<" + u + "|" + text + ">" }

// slackEscape escapes the characters Slack's mrkdwn treats as markup.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func slackPayload(e Event) map[string]any {
	esc := e
	esc.Title, esc.Text, esc.Command = slackEscape(e.Title), slackEscape(e.Text), slackEscape(e.Command)
	text := chatText(esc, "*", func(u, t string) string { return "<" + u + "|" + t + ">" })
	return map[string]any{
		"text":   e.icon() + " " + e.Headline() + ": " + e.Title,
		"blocks": []any{map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": cut(text, 2900)}}},
	}
}

func teamsPayload(e Event) map[string]any {
	color := map[string]string{"critical": "Attention", "warning": "Warning"}[e.Severity]
	if e.Kind == config.EventResolved {
		color = "Good"
	}
	body := []any{
		map[string]any{"type": "TextBlock", "text": e.icon() + " " + e.Headline(), "weight": "Bolder", "size": "Medium", "color": cmpOr(color, "Default"), "wrap": true},
		map[string]any{"type": "TextBlock", "text": e.Title, "wrap": true},
	}
	if e.Text != "" {
		body = append(body, map[string]any{"type": "TextBlock", "text": e.Text, "wrap": true, "isSubtle": true})
	}
	facts := []any{map[string]any{"title": "Severity", "value": cmpOr(e.Severity, "-")}}
	if e.Command != "" {
		facts = append(facts, map[string]any{"title": "Next", "value": e.Command})
	}
	body = append(body, map[string]any{"type": "FactSet", "facts": facts})
	card := map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.4", "body": body}
	if e.URL != "" {
		card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": "Open in hangar", "url": e.URL}}
	}
	return map[string]any{"type": "message", "attachments": []any{map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card}}}
}

func discordPayload(e Event) map[string]any {
	color := map[string]int{"critical": 0xE74C3C, "warning": 0xE67E22}[e.Severity]
	switch e.Kind {
	case config.EventResolved:
		color = 0x2ECC71
	case config.EventRCA, config.EventApproval:
		color = 0x3498DB
	}
	desc := e.Title
	if e.Text != "" {
		desc += "\n" + e.Text
	}
	embed := map[string]any{"title": cut(e.icon()+" "+e.Headline(), 256), "description": cut(desc, 4000), "color": color, "timestamp": e.At.UTC().Format(time.RFC3339)}
	if e.Command != "" {
		embed["fields"] = []any{map[string]any{"name": "Next", "value": "`" + e.Command + "`"}}
	}
	if strings.HasPrefix(e.URL, "https://") {
		embed["url"] = e.URL // Discord rejects plain-http and loopback links
	}
	return map[string]any{"username": "hangar", "embeds": []any{embed}}
}

// desktop shows a notification with the operating system's tool, passing
// text as arguments (never through a shell or a script string).
func desktop(ctx context.Context, title, subtitle, body string, urgent bool) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "osascript",
			"-e", "on run argv",
			"-e", "display notification (item 3 of argv) with title (item 1 of argv) subtitle (item 2 of argv)",
			"-e", "end run", title, subtitle, body)
	case "linux":
		urgency := "normal"
		if urgent {
			urgency = "critical"
		}
		cmd = exec.CommandContext(ctx, "notify-send", "--app-name=hangar", "--urgency="+urgency, title, strings.TrimSpace(subtitle+"\n"+body))
	default:
		return errdefs.Newf(errdefs.KindNotImplemented, "desktop notifications are not supported on %s", runtime.GOOS)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", cmd.Path, err, cut(strings.TrimSpace(string(out)), 200))
	}
	return nil
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
