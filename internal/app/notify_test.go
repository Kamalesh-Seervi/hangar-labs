package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/telemetry"
)

type hook struct {
	mu     sync.Mutex
	bodies []string
}

func (h *hook) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.bodies = append(h.bodies, string(raw))
		h.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (h *hook) events(t *testing.T) []map[string]any {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, b := range h.bodies {
		var m map[string]any
		if err := json.Unmarshal([]byte(b), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func notifyApp(t *testing.T, url string) *App {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.Notify.Channels = map[string]config.ChannelConfig{
		"hook":     {Type: config.ChannelWebhook, URLRef: "env:HOOK_URL", MinSeverity: "info"},
		"nokey":    {Type: config.ChannelSlack, URLRef: "env:MISSING"},
		"labsonly": {Type: config.ChannelWebhook, URLRef: "env:HOOK_URL", Targets: []string{"other"}},
	}
	env := map[string]string{"HOOK_URL": url}
	paths := config.Paths{ConfigDir: root, StateDir: filepath.Join(root, "state"), CacheDir: filepath.Join(root, "cache")}
	return New(paths, cfg, telemetry.Discard(), func(k string) string { return env[k] })
}

func TestProblemNotifications(t *testing.T) {
	t.Parallel()
	var h hook
	a := notifyApp(t, h.server(t).URL+"/hook")
	n, err := a.Notifier(t.Context())
	if err == nil || !strings.Contains(err.Error(), "channel nokey") || len(n.Channels) != 2 {
		t.Fatalf("notifier = %d channels, %v", len(n.Channels), err)
	}

	tgt := &AITarget{ID: LabTargetPrefix + "e2e", Name: "e2e", Lab: true}
	at := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	f := aiops.Finding{Rule: aiops.RuleCrashLoop, Title: "web is crash-looping"}
	newP := aiops.Problem{ID: "01HXAAAAAAAAAAAAAAAAAAAAAA", Title: "web is crash-looping", Severity: aiops.SeverityCritical, Findings: []aiops.Finding{f}, FirstSeen: at, LastSeen: at}
	back := newP
	back.ID, back.FirstSeen = "01HXBBBBBBBBBBBBBBBBBBBBBB", at.Add(-time.Hour)
	gone := newP
	gone.ID, gone.FirstSeen = "01HXCCCCCCCCCCCCCCCCCCCCCC", at.Add(-30*time.Minute)
	events := a.problemEvents(tgt, aiops.SyncResult{Opened: []aiops.Problem{newP, back}, Escalated: []aiops.Problem{newP}, Resolved: []aiops.Problem{gone}}, at)
	if len(events) != 4 {
		t.Fatalf("events = %+v", events)
	}
	if e := events[0]; e.Kind != config.EventOpened || e.Command != "hangar investigate "+aiops.ShortID(newP.ID) || e.Text != "• web is crash-looping" ||
		e.URL != "http://127.0.0.1:4264/problems/"+newP.ID || e.TargetName != "e2e" {
		t.Errorf("opened = %+v", e)
	}
	if e := events[1]; !strings.HasPrefix(e.Text, "It came back after resolving.") {
		t.Errorf("reopened = %+v", e)
	}
	if e := events[2]; e.Kind != config.EventEscalated {
		t.Errorf("escalated = %+v", e)
	}
	if e := events[3]; e.Kind != config.EventResolved || e.Text != "Its findings have cleared after 30 minutes." || e.Command != "" {
		t.Errorf("resolved = %+v", e)
	}

	a.notify(t.Context(), events...)
	got := h.events(t)
	if len(got) != 4 || got[0]["kind"] != "opened" || got[0]["headline"] != "Problem opened in lab e2e" || got[3]["kind"] != "resolved" {
		t.Fatalf("delivered = %v", got)
	}
}

type recordingApprover struct{ proposals int }

func (r *recordingApprover) Propose(context.Context, string, string, json.RawMessage, agent.Proposal) (string, error) {
	r.proposals++
	return "01HXDDDDDDDDDDDDDDDDDDDDDD", nil
}

func TestAnalysisAndApprovalNotifications(t *testing.T) {
	t.Parallel()
	var h hook
	a := notifyApp(t, h.server(t).URL+"/hook")
	tgt := &AITarget{ID: LabTargetPrefix + "e2e", Name: "e2e", Lab: true}
	p := aiops.Problem{ID: "01HXAAAAAAAAAAAAAAAAAAAAAA", Title: "web is crash-looping", Severity: aiops.SeverityCritical}

	if _, ok := a.rcaEvent(tgt, p, &agent.Run{}); ok {
		t.Fatal("no report, no event")
	}
	e, ok := a.rcaEvent(tgt, p, &agent.Run{Report: &agent.Report{RootCause: "bad image tag", Confidence: agent.ConfidenceHigh}})
	if !ok || e.Kind != config.EventRCA || e.Text != "Root cause (high confidence): bad image tag" || !strings.HasPrefix(e.Command, "hangar problems show ") {
		t.Fatalf("rca = %+v", e)
	}

	inner := &recordingApprover{}
	ap := &notifyingApprover{Approver: inner, app: a, target: tgt, severity: string(p.Severity)}
	id, err := ap.Propose(t.Context(), tgt.ID, "rollout_undo", json.RawMessage(`{}`), agent.Proposal{Summary: "Roll back Deployment shop/web to revision 6"})
	if err != nil || id == "" || inner.proposals != 1 {
		t.Fatalf("propose = %q, %v", id, err)
	}
	got := h.events(t)
	if len(got) != 1 || got[0]["kind"] != "approval" || got[0]["title"] != "Roll back Deployment shop/web to revision 6" ||
		got[0]["command"] != "hangar approve "+aiops.ShortID(id) || got[0]["url"] != "http://127.0.0.1:4264/approvals" {
		t.Fatalf("approval = %v", got)
	}

	// Without channels nothing is resolved or sent.
	quiet := newTestApp(t)
	quiet.notify(t.Context(), e)
}
