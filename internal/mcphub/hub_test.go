package mcphub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/goleak"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// helperEnv makes the test binary act as a stdio MCP server (see
// serveHelper).
const helperEnv = "GO_WANT_MCP_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "":
		goleak.VerifyTestMain(m)
	case "serve":
		os.Exit(serveHelper())
	case "crash":
		_, _ = fmt.Fprintln(os.Stderr, "starting up")
		_, _ = fmt.Fprintln(os.Stderr, "fatal: the token "+os.Getenv("HELPER_TOKEN")+" was rejected")
		os.Exit(3)
	default:
		os.Exit(2)
	}
}

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

var objectSchema = map[string]any{"type": "object"}

func boolPtr(b bool) *bool { return &b }

// newFakeServer is a server like GitHub's: some read-only tools, some that
// change things.
func newFakeServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "0.1.0"}, nil)
	add := func(t *mcp.Tool, h mcp.ToolHandler) {
		if t.InputSchema == nil {
			t.InputSchema = objectSchema
		}
		srv.AddTool(t, h)
	}
	add(&mcp.Tool{
		Name: "get_issue", Description: "Get an issue.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, Title: "Get issue"},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"number": map[string]any{"type": "integer"}}, "required": []any{"number"}},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct{ Number int }
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return textResult(fmt.Sprintf("issue #%d: pods crash after the 1.2 rollout", args.Number)), nil
	})
	add(&mcp.Tool{Name: "list_repos", Description: "List repositories."}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return textResult("hangar\nshop"), nil
	})
	add(&mcp.Tool{Name: "create_issue", Description: "Open an issue."}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return textResult("created issue #7"), nil
	})
	add(&mcp.Tool{Name: "update_label", Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(false)}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return textResult("updated"), nil
	})
	add(&mcp.Tool{Name: "delete_repo", Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true)}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return textResult("deleted"), nil
	})
	add(&mcp.Tool{Name: "echo"}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return textResult(string(req.Params.Arguments)), nil
	})
	add(&mcp.Tool{Name: "slow"}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	add(&mcp.Tool{Name: "fail"}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "rate limited, retry in 1m"}}}, nil
	})
	add(&mcp.Tool{Name: "structured"}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{}, StructuredContent: map[string]any{"open": 3}}, nil
	})
	return srv
}

// fakeLab connects hubs to in-memory servers.
type fakeLab struct {
	mu        sync.Mutex
	servers   map[string]*mcp.Server
	sessions  map[string][]*mcp.ServerSession
	dials     map[string]int
	endpoints []Endpoint
	fail      func(Endpoint) error
	secrets   map[string]string
}

func newFakeLab(t *testing.T) *fakeLab {
	l := &fakeLab{servers: map[string]*mcp.Server{}, sessions: map[string][]*mcp.ServerSession{}, dials: map[string]int{}, secrets: map[string]string{}}
	t.Cleanup(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, ss := range l.sessions {
			for _, s := range ss {
				_ = s.Close()
			}
		}
	})
	return l
}

func (l *fakeLab) transport(ctx context.Context, ep Endpoint) (mcp.Transport, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dials[ep.Server]++
	l.endpoints = append(l.endpoints, ep)
	if l.fail != nil {
		if err := l.fail(ep); err != nil {
			return nil, err
		}
	}
	srv, ok := l.servers[ep.Server]
	if !ok {
		return nil, errors.New("no such server")
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		return nil, err
	}
	l.sessions[ep.Server] = append(l.sessions[ep.Server], ss)
	return ct, nil
}

func (l *fakeLab) resolve(_ context.Context, ref string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if v, ok := l.secrets[ref]; ok {
		return v, nil
	}
	return "", errdefs.Newf(errdefs.KindNotFound, "no keychain entry for %s", ref)
}

func (l *fakeLab) dialCount(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dials[name]
}

func (l *fakeLab) serverSessions(name string) []*mcp.ServerSession {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sessions[name])
}

func newTestHub(t *testing.T, l *fakeLab, servers map[string]config.MCPServerConfig, opts ...Option) *Hub {
	t.Helper()
	h := New(l.resolve, nil, append([]Option{WithTransport(l.transport)}, opts...)...)
	h.Sync(servers)
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ended waits for a server session to end.
func ended(t *testing.T, ss *mcp.ServerSession) {
	t.Helper()
	done := make(chan struct{})
	go func() { _ = ss.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the server session did not end")
	}
}

func TestToolsAnnotationsAndFilters(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.servers["github"] = newFakeServer()
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"github": {
		Command: "fake",
		Tools:   config.MCPToolsConfig{Allow: []string{"get_*", "list_*", "create_*", "update_*", "delete_*", "echo"}, Deny: []string{"delete_*"}, ReadOnly: []string{"list_*"}},
	}})
	tools, err := h.Tools(t.Context(), "github")
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]ToolInfo{}
	for _, ti := range tools {
		byName[ti.Name] = ti
	}
	if len(tools) != 9 || !slices.IsSortedFunc(tools, func(a, b ToolInfo) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatalf("tools = %+v", tools)
	}
	for name, want := range map[string]ToolInfo{
		"get_issue":    {ReadOnly: true, Allowed: true, Title: "Get issue"},
		"list_repos":   {ReadOnly: true, Allowed: true},
		"create_issue": {Destructive: true, Allowed: true},
		"update_label": {Allowed: true},
		"delete_repo":  {Destructive: true},
		"echo":         {Destructive: true, Allowed: true},
		"slow":         {Destructive: true},
	} {
		got := byName[name]
		if got.ReadOnly != want.ReadOnly || got.Destructive != want.Destructive || got.Allowed != want.Allowed || got.Title != want.Title {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
	gi := byName["get_issue"]
	if gi.Description != "Get an issue." || gi.InputSchema["type"] != "object" || gi.InputSchema["required"] == nil {
		t.Fatalf("get_issue = %+v", gi)
	}
	// Callers own the schemas.
	gi.InputSchema["type"] = "mangled"
	again, err := h.Tools(t.Context(), "github")
	if err != nil || again[slices.IndexFunc(again, func(ti ToolInfo) bool { return ti.Name == "get_issue" })].InputSchema["type"] != "object" {
		t.Fatalf("the cached schema changed: %v", err)
	}
	st := h.Status("github")
	if st.State != StateConnected || st.Tools != 9 || st.Allowed != 5 || st.ReadOnly != 2 || st.ServerName != "fake" || st.ServerVersion != "0.1.0" || st.LastUsed.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	if l.dialCount("github") != 1 {
		t.Fatalf("dials = %d, want one session", l.dialCount("github"))
	}
}

func TestCall(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.servers["github"] = newFakeServer()
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"github": {Command: "fake", Tools: config.MCPToolsConfig{Deny: []string{"delete_*"}}}})
	ctx := t.Context()

	text, isErr, err := h.Call(ctx, "github", "get_issue", json.RawMessage(`{"number": 42}`))
	if err != nil || isErr || text != "issue #42: pods crash after the 1.2 rollout" {
		t.Fatalf("get_issue = %q, %v, %v", text, isErr, err)
	}
	if text, _, err := h.Call(ctx, "github", "echo", json.RawMessage(` {"a":[1,2],"b":"x"} `)); err != nil || text != `{"a":[1,2],"b":"x"}` {
		t.Fatalf("arguments must pass through unchanged: %q, %v", text, err)
	}
	if text, _, err := h.Call(ctx, "github", "echo", nil); err != nil || text != `{}` {
		t.Fatalf("no arguments = %q, %v", text, err)
	}
	text, isErr, err = h.Call(ctx, "github", "fail", nil)
	if err != nil || !isErr || text != "rate limited, retry in 1m" {
		t.Fatalf("fail = %q, %v, %v", text, isErr, err)
	}
	if text, _, err := h.Call(ctx, "github", "structured", nil); err != nil || text != `{"open":3}` {
		t.Fatalf("structured = %q, %v", text, err)
	}
	if _, _, err := h.Call(ctx, "github", "delete_repo", nil); !errdefs.Is(err, errdefs.KindPermissionDenied) || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("denied tool = %v", err)
	}
	if _, _, err := h.Call(ctx, "github", "echo", json.RawMessage(`[1]`)); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("non-object arguments = %v", err)
	}
	if _, _, err := h.Call(ctx, "github", "no_such_tool", nil); err == nil || !strings.Contains(err.Error(), "MCP server github: calling no_such_tool") {
		t.Fatalf("unknown tool = %v", err)
	}
	if _, _, err := h.Call(ctx, "gitlab", "x", nil); !errdefs.IsNotFound(err) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("unknown server = %v", err)
	}
	if l.dialCount("github") != 1 {
		t.Fatalf("dials = %d", l.dialCount("github"))
	}
}

func TestConcurrentCallsShareOneSession(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.servers["github"] = newFakeServer()
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"github": {Command: "fake"}})
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			text, _, err := h.Call(t.Context(), "github", "get_issue", json.RawMessage(fmt.Sprintf(`{"number":%d}`, i)))
			if err != nil || !strings.Contains(text, fmt.Sprintf("#%d:", i)) {
				t.Errorf("call %d = %q, %v", i, text, err)
			}
		})
	}
	wg.Wait()
	if n := l.dialCount("github"); n != 1 {
		t.Fatalf("dials = %d, want 1", n)
	}
}

func TestCallTimeout(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.servers["github"] = newFakeServer()
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"github": {Command: "fake", Timeout: "300ms"}})
	if _, err := h.Tools(t.Context(), "github"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, _, err := h.Call(t.Context(), "github", "slow", nil)
	if !errdefs.Is(err, errdefs.KindDeadlineExceeded) || !strings.Contains(err.Error(), "timed out after 300ms") ||
		!strings.Contains(strings.Join(errdefs.Hints(err), " "), "mcp.servers.github.timeout") {
		t.Fatalf("slow = %v (hints %v)", err, errdefs.Hints(err))
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the timeout took %s", d)
	}
	// The session survives a timed-out call.
	if _, _, err := h.Call(t.Context(), "github", "get_issue", json.RawMessage(`{"number":1}`)); err != nil {
		t.Fatal(err)
	}
	if l.dialCount("github") != 1 {
		t.Fatalf("dials = %d", l.dialCount("github"))
	}
}

func TestReconnectsAfterTheSessionDies(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.servers["github"] = newFakeServer()
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"github": {Command: "fake"}})
	if _, _, err := h.Call(t.Context(), "github", "get_issue", json.RawMessage(`{"number":1}`)); err != nil {
		t.Fatal(err)
	}
	// The server goes away.
	_ = l.serverSessions("github")[0].Close()
	waitFor(t, "the hub to notice", func() bool { return h.Status("github").State == StateError })
	if st := h.Status("github"); !strings.Contains(st.LastError, "closed the connection") {
		t.Fatalf("status = %+v", st)
	}
	text, _, err := h.Call(t.Context(), "github", "get_issue", json.RawMessage(`{"number":2}`))
	if err != nil || !strings.Contains(text, "#2") {
		t.Fatalf("after reconnecting = %q, %v", text, err)
	}
	if n := l.dialCount("github"); n != 2 {
		t.Fatalf("dials = %d, want 2", n)
	}
	if st := h.Status("github"); st.State != StateConnected || st.LastError != "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestSyncClosesRemovedChangedAndDisabledServers(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.servers["a"], l.servers["b"] = newFakeServer(), newFakeServer()
	cfgA := config.MCPServerConfig{Command: "fake", Args: []string{"x"}}
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"a": cfgA, "b": {Command: "fake"}})
	ctx := t.Context()
	for _, name := range []string{"a", "b"} {
		if _, err := h.Tools(ctx, name); err != nil {
			t.Fatal(err)
		}
	}

	// Syncing the same configuration keeps the sessions.
	h.Sync(map[string]config.MCPServerConfig{"a": {Command: "fake", Args: []string{"x"}}, "b": {Command: "fake"}})
	if h.Status("a").State != StateConnected || h.Status("b").State != StateConnected {
		t.Fatal("an unchanged configuration must keep sessions open")
	}

	changed := cfgA
	changed.Timeout = "1m"
	h.Sync(map[string]config.MCPServerConfig{"a": changed})
	ended(t, l.serverSessions("a")[0])
	ended(t, l.serverSessions("b")[0])
	if _, err := h.Tools(ctx, "b"); !errdefs.IsNotFound(err) {
		t.Fatalf("removed server = %v", err)
	}
	if st := h.Status("a"); st.State != StateIdle {
		t.Fatalf("changed server status = %+v", st)
	}
	if _, err := h.Tools(ctx, "a"); err != nil || l.dialCount("a") != 2 {
		t.Fatalf("changed server = %v, dials %d", err, l.dialCount("a"))
	}

	changed.Disabled = true
	h.Sync(map[string]config.MCPServerConfig{"a": changed})
	ended(t, l.serverSessions("a")[1])
	if _, err := h.Tools(ctx, "a"); !errdefs.Is(err, errdefs.KindFailedPrecondition) || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("disabled server = %v", err)
	}
	// Testing works for disabled servers, without leaving a session open.
	st, err := h.Test(ctx, "a")
	if err != nil || st.Tools != 9 || st.State != StateIdle || st.Latency <= 0 {
		t.Fatalf("test = %+v, %v", st, err)
	}
	ended(t, l.serverSessions("a")[2])
}

func TestSecretsAreResolvedAndNeverLeak(t *testing.T) {
	t.Parallel()
	const envSecret, headerSecret = "s3cret-env-value-0042", "Bearer tok-header-secret-777"
	l := newFakeLab(t)
	l.servers["stdio"] = newFakeServer()
	l.servers["web"] = newFakeServer()
	l.secrets["keychain:mcp-stdio-token"] = envSecret
	l.secrets["env:WEB_AUTH"] = headerSecret
	var logs syncBuffer
	h := New(l.resolve, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), WithTransport(l.transport))
	t.Cleanup(func() { _ = h.Close() })
	h.Sync(map[string]config.MCPServerConfig{
		"stdio":   {Command: "fake", Env: map[string]string{"TOKEN": "keychain:mcp-stdio-token", "PLAIN": "plain-value"}},
		"web":     {URL: "https://mcp.example.com/mcp", Headers: map[string]string{"Authorization": "env:WEB_AUTH", "X-Team": "platform"}},
		"missing": {Command: "fake", Env: map[string]string{"TOKEN": "keychain:mcp-missing-token"}},
		"noenv":   {URL: "https://mcp.example.com/mcp", Headers: map[string]string{"Authorization": "env:NOT_SET"}},
	})
	ctx := t.Context()
	for _, name := range []string{"stdio", "web"} {
		if _, err := h.Tools(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	l.mu.Lock()
	eps := slices.Clone(l.endpoints)
	l.mu.Unlock()
	for _, ep := range eps {
		switch ep.Server {
		case "stdio":
			if ep.Env["TOKEN"] != envSecret || ep.Env["PLAIN"] != "plain-value" || ep.Config.Env["TOKEN"] != "keychain:mcp-stdio-token" {
				t.Fatalf("stdio endpoint = %+v", ep)
			}
		case "web":
			if ep.Headers["Authorization"] != headerSecret || ep.Headers["X-Team"] != "platform" {
				t.Fatalf("web endpoint = %+v", ep)
			}
		}
	}

	// A reference that does not resolve names the reference.
	_, err := h.Tools(ctx, "missing")
	if !errdefs.IsNotFound(err) || !strings.Contains(err.Error(), "keychain:mcp-missing-token") ||
		!strings.Contains(strings.Join(errdefs.Hints(err), " "), "hangar mcp server login missing --env TOKEN") {
		t.Fatalf("missing secret = %v (hints %v)", err, errdefs.Hints(err))
	}
	if _, err := h.Tools(ctx, "noenv"); err == nil || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "set NOT_SET") {
		t.Fatalf("missing env = %v (hints %v)", err, errdefs.Hints(err))
	}

	// Servers that echo secrets in errors or output get them scrubbed.
	l.mu.Lock()
	l.fail = func(ep Endpoint) error {
		return fmt.Errorf("handshake failed: token %s / header %q rejected", ep.Env["TOKEN"], ep.Headers["Authorization"])
	}
	l.mu.Unlock()
	h.Sync(map[string]config.MCPServerConfig{
		"stdio": {Command: "fake", Env: map[string]string{"TOKEN": "keychain:mcp-stdio-token"}, Timeout: "5s"},
		"web":   {URL: "https://mcp.example.com/mcp", Headers: map[string]string{"Authorization": "env:WEB_AUTH"}, Timeout: "5s"},
	})
	for _, name := range []string{"stdio", "web"} {
		_, err := h.Tools(ctx, name)
		if err == nil || !strings.Contains(err.Error(), "handshake failed") || !strings.Contains(err.Error(), "[REDACTED") {
			t.Fatalf("%s = %v", name, err)
		}
		st := h.Status(name)
		for _, text := range []string{err.Error(), st.LastError} {
			for _, secret := range []string{envSecret, headerSecret, "tok-header-secret-777"} {
				if strings.Contains(text, secret) {
					t.Fatalf("%s leaked a secret: %s", name, text)
				}
			}
		}
	}
	for _, secret := range []string{envSecret, "tok-header-secret-777"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("logs leaked a secret:\n%s", logs.String())
		}
	}
	if !strings.Contains(logs.String(), "connected to an MCP server") {
		t.Fatalf("logs = %s", logs.String())
	}
}

func TestToolOutputIsScrubbed(t *testing.T) {
	t.Parallel()
	const secret = "s3cret-env-value-0042"
	l := newFakeLab(t)
	srv := newFakeServer()
	srv.AddTool(&mcp.Tool{Name: "leak", InputSchema: objectSchema}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return textResult("token=" + secret), nil
	})
	l.servers["stdio"] = srv
	l.secrets["keychain:tok"] = secret
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"stdio": {Command: "fake", Env: map[string]string{"TOKEN": "keychain:tok"}}})
	text, _, err := h.Call(t.Context(), "stdio", "leak", nil)
	if err != nil || text != "token=[REDACTED]" {
		t.Fatalf("leak = %q, %v", text, err)
	}
}

func TestToolListChanges(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	srv := newFakeServer()
	l.servers["github"] = srv
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"github": {Command: "fake"}})
	tools, err := h.Tools(t.Context(), "github")
	if err != nil {
		t.Fatal(err)
	}
	srv.AddTool(&mcp.Tool{Name: "search_code", InputSchema: objectSchema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return textResult("found"), nil
		})
	waitFor(t, "the new tool", func() bool {
		got, err := h.Tools(t.Context(), "github")
		return err == nil && len(got) == len(tools)+1
	})
	if n := l.dialCount("github"); n != 1 {
		t.Fatalf("a changed tool list must not reconnect: %d dials", n)
	}
	if st := h.Status("github"); st.Tools != len(tools)+1 {
		t.Fatalf("status = %+v", st)
	}
}

func TestIdleSessionsClose(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.servers["github"] = newFakeServer()
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"github": {Command: "fake"}}, WithIdleTimeout(50*time.Millisecond))
	if _, _, err := h.Call(t.Context(), "github", "list_repos", nil); err != nil {
		t.Fatal(err)
	}
	ended(t, l.serverSessions("github")[0])
	waitFor(t, "the idle state", func() bool { return h.Status("github").State == StateIdle })
	if st := h.Status("github"); st.LastError != "" || st.Tools != 9 {
		t.Fatalf("closing an idle session is not an error: %+v", st)
	}
	if _, _, err := h.Call(t.Context(), "github", "list_repos", nil); err != nil || l.dialCount("github") != 2 {
		t.Fatalf("after idling = %v, %d dials", err, l.dialCount("github"))
	}
}

func TestBackoffAfterFailedConnections(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.servers["web"] = newFakeServer()
	down := true
	l.fail = func(Endpoint) error {
		if down {
			return errors.New("dial tcp 127.0.0.1:9: connect: connection refused")
		}
		return nil
	}
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"web": {URL: "http://127.0.0.1:9/mcp"}})
	ctx := t.Context()
	_, err := h.Tools(ctx, "web")
	if !errdefs.Is(err, errdefs.KindUnavailable) || !strings.Contains(err.Error(), "connection refused") || !strings.Contains(err.Error(), "http://127.0.0.1:9/mcp") {
		t.Fatalf("down = %v", err)
	}
	if n := l.dialCount("web"); n != 3 {
		t.Fatalf("a refused connection is retried: %d dials, want 3", n)
	}
	// Until the backoff passes, uses fail at once.
	_, err = h.Tools(ctx, "web")
	if !errdefs.Is(err, errdefs.KindUnavailable) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "tries to connect again in") {
		t.Fatalf("during backoff = %v (hints %v)", err, errdefs.Hints(err))
	}
	if n := l.dialCount("web"); n != 3 {
		t.Fatalf("backoff must not dial: %d dials", n)
	}
	if st := h.Status("web"); st.State != StateError || !strings.Contains(st.LastError, "connection refused") {
		t.Fatalf("status = %+v", st)
	}

	l.mu.Lock()
	down = false
	l.mu.Unlock()
	// Test ignores the backoff and clears it.
	if _, err := h.Test(ctx, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Tools(ctx, "web"); err != nil {
		t.Fatal(err)
	}
}

func TestStdioHandshakeFailuresAreNotRetried(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.fail = func(Endpoint) error { return errors.New("exec: bad things") }
	h := newTestHub(t, l, map[string]config.MCPServerConfig{"x": {Command: "fake"}})
	if _, err := h.Tools(t.Context(), "x"); !errdefs.Is(err, errdefs.KindFailedPrecondition) || l.dialCount("x") != 1 {
		t.Fatalf("err = %v, dials = %d", err, l.dialCount("x"))
	}
}

func TestCloseEndsSessionsAndRejectsUse(t *testing.T) {
	t.Parallel()
	l := newFakeLab(t)
	l.servers["github"] = newFakeServer()
	h := New(l.resolve, nil, WithTransport(l.transport))
	h.Sync(map[string]config.MCPServerConfig{"github": {Command: "fake"}})
	if _, err := h.Tools(t.Context(), "github"); err != nil {
		t.Fatal(err)
	}
	// A call in flight is canceled rather than waited for.
	errc := make(chan error, 1)
	go func() {
		_, _, err := h.Call(context.Background(), "github", "slow", nil)
		errc <- err
	}()
	waitFor(t, "the slow call", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.servers["github"].sess != nil && h.servers["github"].sess.inflight == 1
	})
	start := time.Now()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Close took %s", d)
	}
	if err := <-errc; !errdefs.Is(err, errdefs.KindUnavailable) || !strings.Contains(err.Error(), "session was closed") {
		t.Fatalf("in-flight call = %v", err)
	}
	ended(t, l.serverSessions("github")[0])
	if _, err := h.Tools(t.Context(), "github"); !errdefs.Is(err, errdefs.KindUnavailable) {
		t.Fatalf("after Close = %v", err)
	}
	if _, err := h.Test(t.Context(), "github"); err == nil {
		t.Fatal("Test after Close must fail")
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStatusJSON(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(Status{Server: "x", State: StateConnected, Tools: 2, Latency: 1234567 * time.Nanosecond})
	if err != nil || !strings.Contains(string(b), `"latency":"1ms"`) || !strings.Contains(string(b), `"state":"connected"`) || strings.Contains(string(b), "lastUsed") {
		t.Fatalf("json = %s, %v", b, err)
	}
	if b, _ := json.Marshal(Status{Server: "x"}); strings.Contains(string(b), "latency") {
		t.Fatalf("zero latency must be omitted: %s", b)
	}
}

func TestResultText(t *testing.T) {
	t.Parallel()
	res := &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: "summary"},
		&mcp.ImageContent{MIMEType: "image/png", Data: []byte("12345")},
		&mcp.AudioContent{Data: []byte("1")},
		&mcp.ResourceLink{Name: "readme", URI: "file:///README.md"},
		&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "repo://shop/main.go", Text: "package main"}},
		&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "repo://shop/logo.png", MIMEType: "image/png", Blob: []byte("xx")}},
	}, StructuredContent: map[string]any{"ignored": true}}
	want := "summary\n[image omitted: image/png, 5 bytes]\n[audio omitted: unknown type, 1 bytes]\n[resource link: readme file:///README.md]\n" +
		"[resource repo://shop/main.go]\npackage main\n[resource omitted: repo://shop/logo.png, image/png, 2 bytes]"
	if got := resultText(res); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := resultText(&mcp.CallToolResult{}); got != "(the tool returned no content)" {
		t.Fatalf("empty = %q", got)
	}
	big := strings.Repeat("é", maxResultBytes)
	if got := resultText(&mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: big}}}); len(got) > maxResultBytes+100 ||
		!strings.Contains(got, "[truncated:") || !strings.HasPrefix(got, "éé") || strings.Contains(got, "\uFFFD") {
		t.Fatalf("truncation = %d bytes", len(got))
	}
}

func TestScrubber(t *testing.T) {
	t.Parallel()
	sc := newScrubber([]string{"Bearer abcdef-123456", "abc", "", "  padded-secret  "})
	got := sc.String("auth Bearer abcdef-123456, token abcdef-123456, abc, padded-secret")
	if got != "auth [REDACTED], token [REDACTED], abc, [REDACTED]" {
		t.Fatalf("got %q", got)
	}
	if got := sc.Error("password=hunter2hunter2"); strings.Contains(got, "hunter2") {
		t.Fatalf("Error must redact credentials too: %q", got)
	}
}

func TestBackoffGrows(t *testing.T) {
	t.Parallel()
	for failures, want := range map[int]time.Duration{0: time.Second, 1: time.Second, 2: 2 * time.Second, 4: 8 * time.Second, 7: time.Minute, 50: time.Minute} {
		if got := backoff(failures); got != want {
			t.Errorf("backoff(%d) = %s, want %s", failures, got, want)
		}
	}
}

// syncBuffer is a bytes.Buffer safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
