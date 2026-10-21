package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
)

var opened = Event{
	Kind: config.EventOpened, Target: "lab/e2e", TargetName: "e2e", Severity: "critical",
	Title: "Deployment shop/web is crash-looping <exit 1>", Text: "• crashloop: web restarts", ProblemID: "01ABC",
	URL: "http://127.0.0.1:4264/problems/01ABC", Command: "hangar investigate 7x2k9q1m", At: time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC),
}

func TestWants(t *testing.T) {
	t.Parallel()
	warn := opened
	warn.Severity = "warning"
	info := opened
	info.Severity = "info"
	approval := Event{Kind: config.EventApproval, Target: "lab/e2e", TargetName: "e2e"}
	for _, tc := range []struct {
		c    config.ChannelConfig
		e    Event
		want bool
	}{
		{config.ChannelConfig{}, opened, true},
		{config.ChannelConfig{}, warn, true},
		{config.ChannelConfig{}, info, false}, // default minimum is warning
		{config.ChannelConfig{MinSeverity: "info"}, info, true},
		{config.ChannelConfig{MinSeverity: "critical"}, warn, false},
		{config.ChannelConfig{}, approval, true},
		{config.ChannelConfig{Events: []string{config.EventResolved}}, opened, false},
		{config.ChannelConfig{Events: []string{config.EventOpened}}, opened, true},
		{config.ChannelConfig{Targets: []string{"prod"}}, opened, false},
		{config.ChannelConfig{Targets: []string{"e2e"}}, opened, true},
		{config.ChannelConfig{Targets: []string{"lab/e2e"}}, opened, true},
	} {
		if got := Wants(tc.c, tc.e); got != tc.want {
			t.Errorf("Wants(%+v, %s/%s) = %v", tc.c, tc.e.Kind, tc.e.Severity, got)
		}
	}
}

func TestHeadlineAndBatch(t *testing.T) {
	t.Parallel()
	if h := opened.Headline(); h != "Problem opened in lab e2e" {
		t.Fatalf("headline = %q", h)
	}
	if h := (Event{Kind: config.EventRCA, Target: "cluster/prod"}).Headline(); h != "Root cause found in cluster prod" {
		t.Fatalf("headline = %q", h)
	}
	var many []Event
	for i := range 12 {
		e := opened
		e.Severity = "warning"
		if i == 7 {
			e.Severity = "critical"
		}
		e.Title = "problem " + string(rune('a'+i))
		many = append(many, e)
	}
	resolved := opened
	resolved.Kind = config.EventResolved
	out := batch(append(many, resolved), 5)
	if len(out) != 2 || out[0].Title != "12 problems" || out[0].Severity != "critical" || out[0].Command != "" ||
		!strings.HasPrefix(out[0].Text, "• problem h\n") || !strings.HasSuffix(out[0].Text, "…and 2 more") || out[1].Kind != config.EventResolved {
		t.Fatalf("batch = %+v", out)
	}
	if out := batch(many[:3], 5); len(out) != 3 {
		t.Fatalf("small batch = %d", len(out))
	}
}

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPayloads(t *testing.T) {
	t.Parallel()
	raw, _ := Payload(config.ChannelSlack, opened)
	slack := decode(t, raw)
	block := slack["blocks"].([]any)[0].(map[string]any)["text"].(map[string]any)["text"].(string)
	if !strings.Contains(block, "*Problem opened in lab e2e*") || !strings.Contains(block, "&lt;exit 1&gt;") ||
		!strings.Contains(block, "<http://127.0.0.1:4264/problems/01ABC|Open in hangar>") || !strings.Contains(block, "`hangar investigate 7x2k9q1m`") ||
		!strings.HasPrefix(slack["text"].(string), "🔴 Problem opened in lab e2e: ") {
		t.Errorf("slack = %s", raw)
	}

	raw, _ = Payload(config.ChannelTeams, opened)
	teams := decode(t, raw)
	card := teams["attachments"].([]any)[0].(map[string]any)["content"].(map[string]any)
	if card["type"] != "AdaptiveCard" || card["actions"] == nil || !strings.Contains(string(raw), `"color":"Attention"`) || !strings.Contains(string(raw), `"FactSet"`) {
		t.Errorf("teams = %s", raw)
	}
	noURL := opened
	noURL.URL = ""
	raw, _ = Payload(config.ChannelTeams, noURL)
	if strings.Contains(string(raw), "actions") {
		t.Errorf("teams without a URL has no actions: %s", raw)
	}

	raw, _ = Payload(config.ChannelGoogleChat, opened)
	if text := decode(t, raw)["text"].(string); !strings.Contains(text, "*Problem opened in lab e2e*") || !strings.Contains(text, "|Open in hangar>") {
		t.Errorf("google chat = %s", raw)
	}

	raw, _ = Payload(config.ChannelDiscord, opened)
	embed := decode(t, raw)["embeds"].([]any)[0].(map[string]any)
	if embed["color"].(float64) != 0xE74C3C || embed["url"] != nil || embed["timestamp"] != "2024-05-01T10:00:00Z" {
		t.Errorf("discord = %s", raw)
	}
	https := opened
	https.URL = "https://hangar.example/problems/1"
	https.Kind = config.EventResolved
	raw, _ = Payload(config.ChannelDiscord, https)
	if embed := decode(t, raw)["embeds"].([]any)[0].(map[string]any); embed["url"] != https.URL || embed["color"].(float64) != 0x2ECC71 {
		t.Errorf("discord resolved = %s", raw)
	}

	raw, _ = Payload(config.ChannelWebhook, opened)
	hook := decode(t, raw)
	if hook["source"] != "hangar" || hook["version"].(float64) != 1 || hook["headline"] != "Problem opened in lab e2e" || hook["problemId"] != "01ABC" || hook["kind"] != "opened" {
		t.Errorf("webhook = %s", raw)
	}
	if _, err := Payload("pager", opened); err == nil {
		t.Error("unknown type must fail")
	}
}

func TestSend(t *testing.T) {
	t.Parallel()
	var (
		calls atomic.Int32
		mu    sync.Mutex
		got   []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/flaky/T0K3N":
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		case "/bad/T0K3N":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "no_service")
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		mu.Lock()
		got = append(got, r.URL.Path+" "+string(body))
		mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	slack := config.ChannelConfig{Type: config.ChannelSlack}
	n := &Notifier{}

	if err := n.Send(t.Context(), Channel{Name: "flaky", Config: slack, URL: srv.URL + "/flaky/T0K3N"}, opened); err != nil || calls.Load() != 2 {
		t.Fatalf("retried send = %v after %d calls", err, calls.Load())
	}
	err := n.Send(t.Context(), Channel{Name: "bad", Config: slack, URL: srv.URL + "/bad/T0K3N"}, opened)
	if err == nil || !strings.Contains(err.Error(), "channel bad") || !strings.Contains(err.Error(), "HTTP 404: no_service") {
		t.Fatalf("permanent failure = %v", err)
	}
	// Connection errors must not leak the webhook URL, which is a secret.
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL + "/services/T0K3N"
	dead.Close()
	err = n.Send(t.Context(), Channel{Name: "dead", Config: slack, URL: deadURL}, opened)
	if err == nil || strings.Contains(err.Error(), "T0K3N") || strings.Contains(err.Error(), deadURL) {
		t.Fatalf("unreachable = %v", err)
	}
	if err := n.Send(t.Context(), Channel{Name: "plain", Config: slack, URL: "http://hooks.example.com/x"}, opened); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("plain http = %v", err)
	}

	// Fan-out: every channel gets its events; one failing does not stop
	// the others, and its error names it.
	var shown []string
	n = &Notifier{
		Desktop: func(_ context.Context, title, subtitle, body string, urgent bool) error {
			shown = append(shown, title+"|"+subtitle+"|"+body)
			if !urgent {
				return errors.New("expected an urgent notification")
			}
			return nil
		},
		Channels: []Channel{
			{Name: "ok", Config: config.ChannelConfig{Type: config.ChannelDiscord}, URL: srv.URL + "/ok/T0K3N"},
			{Name: "broken", Config: slack, URL: srv.URL + "/bad/T0K3N"},
			{Name: "laptop", Config: config.ChannelConfig{Type: config.ChannelDesktop}},
			{Name: "prod-only", Config: config.ChannelConfig{Type: config.ChannelSlack, Targets: []string{"prod"}}, URL: srv.URL + "/prod/T0K3N"},
		},
	}
	err = n.Notify(t.Context(), opened)
	if err == nil || !strings.Contains(err.Error(), "channel broken") || strings.Contains(err.Error(), "channel ok") {
		t.Fatalf("notify = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(strings.Join(got, "\n"), "/ok/T0K3N {\"embeds\"") || strings.Contains(strings.Join(got, "\n"), "/prod/") {
		t.Fatalf("delivered = %v", got)
	}
	if len(shown) != 1 || shown[0] != "hangar: Problem opened in lab e2e|"+opened.Title+"|"+opened.Command {
		t.Fatalf("desktop = %v", shown)
	}
}

func TestCheckURL(t *testing.T) {
	t.Parallel()
	for u, ok := range map[string]bool{
		"https://hooks.slack.com/services/T/B/X": true,
		"http://127.0.0.1:8080/hook":             true,
		"http://localhost/hook":                  true,
		"http://hooks.example.com/hook":          false,
		"ftp://example.com":                      false,
		"not a url":                              false,
	} {
		if err := CheckURL(u); (err == nil) != ok {
			t.Errorf("CheckURL(%q) = %v", u, err)
		}
	}
}
