package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/notify"
)

// notifyBudget bounds notification delivery for one scan or analysis.
const notifyBudget = 15 * time.Second

// Notifier builds the configured notification channels, resolving their
// webhook URLs from the keychain or environment. Channels whose URL cannot
// be resolved are skipped and reported in the error.
func (a *App) Notifier(ctx context.Context) (*notify.Notifier, error) {
	n := &notify.Notifier{Log: a.Log}
	var errs []error
	names := make([]string, 0, len(a.Config().Notify.Channels))
	for name := range a.Config().Notify.Channels {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		cc := a.Config().Notify.Channels[name]
		ch := notify.Channel{Name: name, Config: cc}
		if cc.Type != config.ChannelDesktop {
			u, err := a.Secrets().Resolve(ctx, cc.URLRef)
			if err == nil && u == "" {
				err = errors.New("the webhook URL is empty")
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("notification channel %s: %w", name, err))
				continue
			}
			ch.URL = strings.TrimSpace(u)
		}
		n.Channels = append(n.Channels, ch)
	}
	return n, errors.Join(errs...)
}

// notify delivers events within notifyBudget, even if ctx ends first (a
// finished CLI command still reports what it found). Failures are logged:
// notifications never fail the operation behind them.
func (a *App) notify(ctx context.Context, events ...notify.Event) {
	if len(events) == 0 || len(a.Config().Notify.Channels) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyBudget)
	defer cancel()
	n, err := a.Notifier(ctx)
	if err != nil {
		a.Log.Warn("some notification channels are unavailable", "err", err)
	}
	if err := n.Notify(ctx, events...); err != nil {
		a.Log.Warn("sending notifications failed", "err", err)
	}
}

// dashboardURL links to a dashboard page.
func (a *App) dashboardURL(path string) string {
	if a.Config().UI.Address == "" {
		return ""
	}
	return "http://" + a.Config().UI.Address + path
}

// problemEvents describes a scan's problem transitions.
func (a *App) problemEvents(t *AITarget, res aiops.SyncResult, at time.Time) []notify.Event {
	var out []notify.Event
	add := func(kind string, p *aiops.Problem) {
		e := notify.Event{
			Kind: kind, Target: t.ID, TargetName: t.Name, Severity: string(p.Severity), Title: p.Title, ProblemID: p.ID,
			URL: a.dashboardURL("/problems/" + p.ID), At: at,
		}
		switch kind {
		case config.EventResolved:
			e.Text = "Its findings have cleared after " + humanize(at.Sub(p.FirstSeen)) + "."
		default:
			e.Text = findingLines(p.Findings, 3)
			e.Command = "hangar investigate " + aiops.ShortID(p.ID)
			if kind == config.EventOpened && p.FirstSeen.Before(p.LastSeen) {
				e.Text = "It came back after resolving.\n" + e.Text
			}
		}
		out = append(out, e)
	}
	for i := range res.Opened {
		add(config.EventOpened, &res.Opened[i])
	}
	for i := range res.Escalated {
		add(config.EventEscalated, &res.Escalated[i])
	}
	for i := range res.Resolved {
		add(config.EventResolved, &res.Resolved[i])
	}
	return out
}

func findingLines(fs []aiops.Finding, n int) string {
	var lines []string
	for i := range fs {
		if i == n {
			lines = append(lines, fmt.Sprintf("…and %d more findings", len(fs)-n))
			break
		}
		lines = append(lines, "• "+fs[i].Title)
	}
	return strings.Join(lines, "\n")
}

// rcaEvent describes a finished analysis.
func (a *App) rcaEvent(t *AITarget, p aiops.Problem, run *agent.Run) (notify.Event, bool) {
	if run == nil || run.Report == nil {
		return notify.Event{}, false
	}
	r := run.Report
	text := fmt.Sprintf("Root cause (%s confidence): %s", r.Confidence, r.RootCause)
	if r.RootCause == "" {
		text = r.Summary
	}
	return notify.Event{
		Kind: config.EventRCA, Target: t.ID, TargetName: t.Name, Severity: string(p.Severity), Title: p.Title, Text: text,
		ProblemID: p.ID, URL: a.dashboardURL("/problems/" + p.ID), Command: "hangar problems show " + aiops.ShortID(p.ID), At: time.Now(),
	}, true
}

// notifyingApprover announces proposed fixes.
type notifyingApprover struct {
	agent.Approver
	app      *App
	target   *AITarget
	severity string
}

func (n *notifyingApprover) Propose(ctx context.Context, target, tool string, args json.RawMessage, p agent.Proposal) (string, error) {
	id, err := n.Approver.Propose(ctx, target, tool, args, p)
	if err == nil {
		n.app.notify(ctx, notify.Event{
			Kind: config.EventApproval, Target: n.target.ID, TargetName: n.target.Name, Severity: n.severity,
			Title: p.Summary, Text: "Proposed by the AI agent; nothing changes until you approve it.", ApprovalID: id,
			URL: n.app.dashboardURL("/approvals"), Command: "hangar approve " + aiops.ShortID(id), At: time.Now(),
		})
	}
	return id, err
}

func humanize(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.1f hours", d.Hours())
	default:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
}
