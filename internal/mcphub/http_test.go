package mcphub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func TestHTTPServerWithHeaders(t *testing.T) {
	t.Parallel()
	const good, bad = "Bearer good-token-0123456789", "Bearer wrong-token-0123456789"
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return newFakeServer() }, nil)
	var requests atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("X-Team") != "platform" {
			http.Error(w, "missing team", http.StatusBadRequest)
			return
		}
		if auth := r.Header.Get("Authorization"); auth != good {
			// Like some servers, echo the credential in a JSON-RPC error.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "error": map[string]any{"code": -32001, "message": "invalid credential " + auth}})
			return
		}
		mcpHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	secrets := map[string]string{"keychain:mcp-docs-authorization": good, "keychain:mcp-bad-authorization": bad}
	h := New(func(_ context.Context, ref string) (string, error) { return secrets[ref], nil }, nil)
	t.Cleanup(func() { _ = h.Close() })
	h.Sync(map[string]config.MCPServerConfig{
		"docs": {URL: ts.URL + "/mcp", Headers: map[string]string{"Authorization": "keychain:mcp-docs-authorization", "X-Team": "platform"}},
		"bad":  {URL: ts.URL + "/mcp", Headers: map[string]string{"Authorization": "keychain:mcp-bad-authorization", "X-Team": "platform"}},
	})
	ctx := t.Context()
	tools, err := h.Tools(ctx, "docs")
	if err != nil || len(tools) != 9 {
		t.Fatalf("tools = %d, %v", len(tools), err)
	}
	text, _, err := h.Call(ctx, "docs", "get_issue", json.RawMessage(`{"number": 3}`))
	if err != nil || !strings.Contains(text, "#3") {
		t.Fatalf("call = %q, %v", text, err)
	}

	_, err = h.Tools(ctx, "bad")
	if !errdefs.Is(err, errdefs.KindUnauthenticated) || strings.Contains(err.Error(), "wrong-token") ||
		!strings.Contains(strings.Join(errdefs.Hints(err), " "), "hangar mcp server login bad --header Authorization") {
		t.Fatalf("bad credential = %v (hints %v)", err, errdefs.Hints(err))
	}
	if !strings.Contains(err.Error(), ts.URL+"/mcp") {
		t.Fatalf("the error should say where: %v", err)
	}
	if requests.Load() == 0 {
		t.Fatal("no requests reached the server")
	}
}

func TestHTTPServerDown(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.NotFoundHandler())
	u := ts.URL
	ts.Close()
	h := New(nil, nil)
	t.Cleanup(func() { _ = h.Close() })
	h.Sync(map[string]config.MCPServerConfig{"down": {URL: u + "/mcp?token=hunter2hunter2", Timeout: "10s"}})
	_, err := h.Tools(t.Context(), "down")
	if !errdefs.Is(err, errdefs.KindUnavailable) || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHeadersOnlyGoToTheServer(t *testing.T) {
	t.Parallel()
	var got []string
	base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})
	u, _ := url.Parse("https://MCP.example.com/mcp")
	rt := &headerRoundTripper{base: base, origin: origin(u), headers: http.Header{"Authorization": {"Bearer x"}}}
	for _, target := range []string{
		"https://mcp.example.com/mcp", "https://mcp.example.com:443/other",
		"https://evil.example.com/mcp", "http://mcp.example.com/mcp", "https://mcp.example.com:8443/mcp",
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if req.Header.Get("Authorization") != "" {
			t.Fatal("RoundTrip must not modify the request")
		}
	}
	if want := []string{"Bearer x", "Bearer x", "", "", ""}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Authorization sent = %q, want %q", got, want)
	}
}
