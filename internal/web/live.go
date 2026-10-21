package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// liveHub watches the state database and the configuration, and tells
// every open page what changed over one Server-Sent Events stream per tab
// (/events/live). It notices changes made by other processes too (a CLI
// command, the background scan) because it polls the database instead of
// listening to in-process events. One poller serves all tabs and runs only
// while a tab is connected.
type liveHub struct {
	s        *Server
	interval time.Duration

	mu      sync.Mutex
	subs    map[chan liveMsg]struct{}
	running bool
	last    liveSnapshot
}

type liveMsg struct{ event, data string }

// liveCounts is the "counts" event payload.
type liveCounts struct {
	Problems  int          `json:"problems"`
	Critical  int          `json:"critical"`
	Approvals int          `json:"approvals"`
	Running   []runningJob `json:"running"`
}

type runningJob struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Lab      string `json:"lab"`
	Progress int    `json:"progress"`
}

// liveSnapshot fingerprints each topic, to send only what changed.
type liveSnapshot struct {
	counts string
	topics map[string]string
}

// liveTopics are refreshed by pages with hx-trigger="live:<topic> from:body".
var liveTopics = map[string]string{
	"problems":  `SELECT COUNT(*) || ':' || COALESCE(MAX(updated_at), 0) FROM problems`,
	"approvals": `SELECT COUNT(*) || ':' || COALESCE(MAX(created_at), 0) || ':' || COALESCE(MAX(decided_at), 0) FROM approvals`,
	"jobs":      `SELECT COUNT(*) || ':' || COALESCE(MAX(created_at), 0) || ':' || COALESCE(MAX(finished_at), 0) || ':' || COALESCE(SUM(progress), 0) FROM jobs`,
	"labs":      `SELECT (SELECT COUNT(*) || ':' || COALESCE(MAX(updated_at), 0) FROM labs) || '/' || (SELECT COUNT(*) || ':' || COALESCE(MAX(updated_at), 0) FROM lab_modules)`,
	"audit":     `SELECT COALESCE(MAX(id), 0) FROM audit`,
}

func newLiveHub(s *Server) *liveHub {
	return &liveHub{s: s, interval: 1500 * time.Millisecond, subs: map[chan liveMsg]struct{}{}}
}

// subscribe registers a stream and starts the poller if needed.
func (h *liveHub) subscribe(ctx context.Context) (<-chan liveMsg, func()) {
	ch := make(chan liveMsg, 16)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	start := !h.running
	h.running = true
	h.mu.Unlock()
	if start {
		go h.run(context.WithoutCancel(ctx))
	}
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *liveHub) run(ctx context.Context) {
	t := time.NewTicker(h.interval)
	defer t.Stop()
	for {
		h.poll(ctx)
		<-t.C
		h.mu.Lock()
		if len(h.subs) == 0 {
			h.running = false
			h.last = liveSnapshot{}
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
	}
}

func (h *liveHub) poll(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	snap, counts, err := h.snapshot(ctx)
	if err != nil {
		h.s.log.Debug("live poll failed", "err", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var changed []string
	for topic, sig := range snap.topics {
		if old, ok := h.last.topics[topic]; ok && old != sig {
			changed = append(changed, topic)
		}
	}
	msgs := []liveMsg{}
	if snap.counts != h.last.counts {
		msgs = append(msgs, liveMsg{event: "counts", data: counts})
	}
	if len(changed) > 0 {
		msgs = append(msgs, liveMsg{event: "refresh", data: strings.Join(changed, ",")})
	}
	h.last = snap
	for ch := range h.subs {
		for _, m := range msgs {
			select {
			case ch <- m:
			default: // a stalled tab drops updates; the next poll catches up
			}
		}
	}
}

func (h *liveHub) snapshot(ctx context.Context) (liveSnapshot, string, error) {
	db, err := h.s.app.DB(ctx)
	if err != nil {
		return liveSnapshot{}, "", err
	}
	r := db.Reader()
	snap := liveSnapshot{topics: map[string]string{}}
	for topic, q := range liveTopics {
		var sig string
		if err := r.QueryRowContext(ctx, q).Scan(&sig); err != nil {
			return liveSnapshot{}, "", fmt.Errorf("%s: %w", topic, err)
		}
		snap.topics[topic] = sig
	}
	snap.topics["config"] = strconv.FormatUint(h.s.app.ConfigStore().Version(), 10)

	var c liveCounts
	nav := h.s.counts(ctx)
	c.Problems, c.Critical, c.Approvals = nav.Problems, nav.Critical, nav.Approvals
	rows, err := r.QueryContext(ctx, `SELECT id, kind, lab, progress FROM jobs WHERE status IN ('pending', 'running') ORDER BY created_at DESC LIMIT 10`)
	if err != nil {
		return liveSnapshot{}, "", err
	}
	defer func() { _ = rows.Close() }()
	c.Running = []runningJob{}
	for rows.Next() {
		var j runningJob
		var p float64
		if err := rows.Scan(&j.ID, &j.Kind, &j.Lab, &p); err != nil {
			return liveSnapshot{}, "", err
		}
		j.Progress = int(p * 100)
		c.Running = append(c.Running, j)
	}
	if err := rows.Err(); err != nil {
		return liveSnapshot{}, "", err
	}
	b, _ := json.Marshal(c)
	snap.counts = string(b)
	return snap, snap.counts, nil
}

// liveEvents streams counts and refresh topics to one browser tab.
func (s *Server) liveEvents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// The first snapshot goes out at once, so counters are right on load.
	if _, counts, err := s.live.snapshot(ctx); err == nil {
		_ = writeSSE(w, "counts", counts)
	}
	_ = rc.Flush()
	ch, unsubscribe := s.live.subscribe(ctx)
	defer unsubscribe()
	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-ch:
			if err := writeSSE(w, m.event, m.data); err != nil {
				return
			}
			_ = rc.Flush()
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			_ = rc.Flush()
		}
	}
}

// session answers 200 for a signed-in browser (the session check of app.js).
func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, r, map[string]any{"signedIn": true, "mode": s.opts.Mode}, nil)
}
