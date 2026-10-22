package llmhttp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func TestErrorMessage(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		`{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: required"}}`: "max_tokens: required",
		`{"error":{"code":400,"message":"API key not valid","status":"INVALID_ARGUMENT"}}`:           "API key not valid",
		`[{"error":{"code":429,"message":"quota exceeded"}}]`:                                        "quota exceeded",
		`{"error":"model 'nope' not found"}`:                                                         "model 'nope' not found",
		`{"object":"error","message":"vllm says no","code":400}`:                                     "vllm says no",
		`{"detail":"Not authenticated"}`:                                                             "Not authenticated",
		`  plain text failure  `:                                                                     "plain text failure",
		`{"unrelated":true}`:                                                                         `{"unrelated":true}`,
		``:                                                                                           "",
	} {
		if got := ErrorMessage([]byte(body)); got != want {
			t.Errorf("ErrorMessage(%q) = %q, want %q", body, got, want)
		}
	}
}

func TestEvents(t *testing.T) {
	t.Parallel()
	stream := ": keep-alive\n\nevent: message_start\ndata: {\"a\":1}\n\nevent: ping\ndata:{\"b\":2}\r\ndata: {\"c\":3}\n\ndata: [DONE]\n\ndata: {\"after\":true}\n"
	type got struct{ event, data string }
	var events []got
	err := Events(strings.NewReader(stream), func(event string, data []byte) error {
		if string(data) == "[DONE]" {
			return ErrStop
		}
		events = append(events, got{event, string(data)})
		return nil
	})
	want := []got{{"message_start", `{"a":1}`}, {"ping", `{"b":2}`}, {"ping", `{"c":3}`}}
	if err != nil || len(events) != len(want) {
		t.Fatalf("events = %+v, err = %v", events, err)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event %d = %+v, want %+v", i, events[i], want[i])
		}
	}

	boom := errors.New("handler failed")
	if err := Events(strings.NewReader("data: x\n"), func(string, []byte) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("handler error = %v", err)
	}
	huge := "data: " + strings.Repeat("x", MaxEventBytes+1) + "\n"
	if err := Events(strings.NewReader(huge), func(string, []byte) error { return nil }); err == nil || !strings.Contains(err.Error(), "reading the stream") {
		t.Fatalf("oversized event = %v", err)
	}
}

func TestDo(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/flaky":
			if calls.Load() == 1 {
				w.WriteHeader(529)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
				return
			}
			if r.Header.Get("X-Test") != "set" || r.Header.Get("Accept") != "text/event-stream" {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			_, _ = io.WriteString(w, "ok")
		case "/badkey":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"API key not valid. Please pass a valid API key."}}`)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	c := &Client{
		Provider: "p", BaseURL: srv.URL, MaxRetries: 1, AuthHint: "log in with gcloud",
		Header: func(_ context.Context, h http.Header) error { h.Set("X-Test", "set"); return nil },
		Status: func(status int, msg string) int {
			if strings.Contains(msg, "API key not valid") {
				return http.StatusUnauthorized
			}
			return status
		},
	}
	resp, err := c.Do(t.Context(), http.MethodPost, "/flaky", []byte(`{}`), true)
	if err != nil {
		t.Fatalf("retried request = %v", err)
	}
	_ = resp.Body.Close()
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want a retry after 529", calls.Load())
	}

	_, err = c.Do(t.Context(), http.MethodGet, "/badkey", nil, false)
	if !errdefs.Is(err, errdefs.KindUnauthenticated) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "log in with gcloud") {
		t.Fatalf("bad key = %v (hints %v)", err, errdefs.Hints(err))
	}

	// A failing Header ends the request without retries, keeping its kind.
	calls.Store(0)
	denied := errdefs.New(errdefs.KindUnauthenticated, "no credentials")
	c.Header = func(context.Context, http.Header) error { return denied }
	if _, err := c.Do(t.Context(), http.MethodGet, "/flaky", nil, false); !errors.Is(err, denied) || calls.Load() != 0 {
		t.Fatalf("header error = %v, calls = %d", err, calls.Load())
	}
}

func TestTrimBase(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://api.anthropic.com/v1/": "https://api.anthropic.com",
		"https://api.anthropic.com":     "https://api.anthropic.com",
		"http://proxy:8080/anthropic":   "http://proxy:8080/anthropic",
		"":                              "",
	} {
		if got := TrimBase(in, "/v1"); got != want {
			t.Errorf("TrimBase(%q) = %q, want %q", in, got, want)
		}
	}
}
