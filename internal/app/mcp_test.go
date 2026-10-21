package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/mcphub"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/telemetry"
)

// toolServer is an in-memory MCP server with one read-only tool and one
// that changes things.
func toolServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	schema := map[string]any{"type": "object"}
	srv.AddTool(&mcp.Tool{Name: "get_issue", InputSchema: schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "issue #1"}}}, nil
		})
	srv.AddTool(&mcp.Tool{Name: "create_issue", InputSchema: schema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "created with " + string(req.Params.Arguments)}}}, nil
		})
	return srv
}

// mcpTestBed connects an App's hub to in-memory servers.
type mcpTestBed struct {
	mu       sync.Mutex
	servers  map[string]*mcp.Server
	sessions []*mcp.ServerSession
	dials    map[string]int
}

func useTestHub(t *testing.T, a *App, servers map[string]*mcp.Server) *mcpTestBed {
	t.Helper()
	b := &mcpTestBed{servers: servers, dials: map[string]int{}}
	h := mcphub.New(func(context.Context, string) (string, error) { return "", errors.New("no secrets in tests") }, a.Log,
		mcphub.WithTransport(func(ctx context.Context, ep mcphub.Endpoint) (mcp.Transport, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.dials[ep.Server]++
			srv, ok := b.servers[ep.Server]
			if !ok {
				return nil, errors.New("connection refused")
			}
			st, ct := mcp.NewInMemoryTransports()
			ss, err := srv.Connect(ctx, st, nil)
			if err != nil {
				return nil, err
			}
			b.sessions = append(b.sessions, ss)
			return ct, nil
		}))
	mcpHubs.Lock()
	mcpHubs.byApp[a] = &mcpHubEntry{hub: h}
	mcpHubs.Unlock()
	t.Cleanup(func() {
		_ = a.Close(context.Background())
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, ss := range b.sessions {
			_ = ss.Close()
		}
	})
	return b
}

func (b *mcpTestBed) dialCount(name string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dials[name]
}

// scriptedKeychain scripts the OS keychain commands of macOS and Linux.
func scriptedKeychain(entries ...string) *execx.Fake {
	f := execx.NewFake().Installed("security", "secret-tool").On("security -i", execx.FakeResponse{})
	for _, e := range entries {
		f.On("security delete-generic-password -s hangar -a "+e, execx.FakeResponse{})
		f.On("secret-tool store --label=hangar "+e+" service hangar account "+e, execx.FakeResponse{})
		f.On("secret-tool clear service hangar account "+e, execx.FakeResponse{})
	}
	return f
}

func mcpApp(t *testing.T, run execx.Runner) *App {
	t.Helper()
	root := t.TempDir()
	paths := config.Paths{ConfigDir: root, StateDir: filepath.Join(root, "state"), CacheDir: filepath.Join(root, "cache")}
	a := New(paths, config.Default(), telemetry.Discard(), func(string) string { return "" }, WithExec(run))
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a
}

func TestMCPServerConfiguration(t *testing.T) {
	t.Parallel()
	a := mcpApp(t, execx.NewFake())
	github := config.MCPServerConfig{
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-github", "--api-key=sk-proj-abcdefghijklmnopqrstuvwxyz"},
		Env: map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": "keychain:mcp-github-github_personal_access_token", "LOG_LEVEL": "info"},
	}
	if err := a.SetMCPServer("github", github); err != nil {
		t.Fatal(err)
	}
	docs := config.MCPServerConfig{URL: "https://user:pw@docs.example.com/mcp?key=k3y", Headers: map[string]string{"Authorization": "env:DOCS_TOKEN"}, Targets: []string{"*"}}
	if err := a.SetMCPServer("docs", docs); err != nil {
		t.Fatal(err)
	}
	err := a.SetMCPServer("Bad", config.MCPServerConfig{})
	if !errdefs.Is(err, errdefs.KindInvalidArgument) || !strings.Contains(err.Error(), "mcp.servers.Bad: name must be") || !strings.Contains(err.Error(), "set command") {
		t.Fatalf("invalid server = %v", err)
	}
	err = a.SetMCPServer("leaky", config.MCPServerConfig{Command: "srv", Env: map[string]string{"TOKEN": "ghp_abcdefghijklmnopqrstuvwxyz0123456789"}})
	if !errdefs.Is(err, errdefs.KindInvalidArgument) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "hangar mcp server login leaky --env TOKEN") {
		t.Fatalf("literal credential = %v", err)
	}

	views := a.MCPServers()
	if len(views) != 2 || views[0].Name != "docs" || views[1].Name != "github" {
		t.Fatalf("views = %+v", views)
	}
	d, g := views[0], views[1]
	if d.Transport != "http" || d.URL != "https://docs.example.com/mcp?…" || d.Headers["Authorization"] != "env:DOCS_TOKEN" || d.Timeout != "30s" || d.Status.State != mcphub.StateIdle {
		t.Fatalf("docs = %+v", d)
	}
	if g.Transport != "stdio" || g.Command != "npx" || g.Env["LOG_LEVEL"] != HiddenValue || g.Env["GITHUB_PERSONAL_ACCESS_TOKEN"] != "keychain:mcp-github-github_personal_access_token" {
		t.Fatalf("github = %+v", g)
	}
	out, _ := json.Marshal(views)
	for _, secret := range []string{"user:pw", "k3y", "abcdefghijklmnopqrstuvwxyz", "info"} {
		if strings.Contains(string(out), secret) {
			t.Fatalf("views leak %q: %s", secret, out)
		}
	}

	// A form can save a view back: hidden values keep their value.
	edited := github
	edited.Env = g.Env
	edited.Timeout = "1m"
	if err := a.SetMCPServer("github", edited); err != nil {
		t.Fatal(err)
	}
	if s := a.Config().MCP.Servers["github"]; s.Env["LOG_LEVEL"] != "info" || s.Timeout != "1m" {
		t.Fatalf("saved = %+v", s)
	}
	edited.Env = map[string]string{"NEW": HiddenValue}
	if err := a.SetMCPServer("github", edited); !errdefs.Is(err, errdefs.KindInvalidArgument) || !strings.Contains(err.Error(), "env NEW has no value to keep") {
		t.Fatalf("hidden new value = %v", err)
	}

	// The hub follows the configuration.
	if st := a.MCPHub().Status("docs"); st.Server != "docs" {
		t.Fatalf("status = %+v", st)
	}
	if err := a.RemoveMCPServer(t.Context(), "docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.MCPServerTools(t.Context(), "docs"); !errdefs.IsNotFound(err) {
		t.Fatalf("removed server = %v", err)
	}
	if _, err := a.MCPHub().Tools(t.Context(), "docs"); !errdefs.IsNotFound(err) {
		t.Fatalf("the hub must drop removed servers: %v", err)
	}
	if err := a.RemoveMCPServer(t.Context(), "docs"); !errdefs.IsNotFound(err) {
		t.Fatalf("removing twice = %v", err)
	}
	raw, _ := os.ReadFile(a.ConfigStore().Path())
	if strings.Contains(string(raw), "docs.example.com") || !strings.Contains(string(raw), "keychain:mcp-github-github_personal_access_token") {
		t.Fatalf("config file:\n%s", raw)
	}
}

func TestMCPServerLoginAndRemove(t *testing.T) {
	t.Parallel()
	kc := scriptedKeychain("mcp-github-github_token", "mcp-github-shared", "mcp-docs-authorization", "mcp-github-other")
	a := mcpApp(t, kc)
	ctx := t.Context()
	for name, s := range map[string]config.MCPServerConfig{
		"github": {Command: "github-mcp-server", Args: []string{"stdio"}, Env: map[string]string{"SHARED": "keychain:mcp-github-shared", "OTHER": "keychain:someone-else"}},
		"docs":   {URL: "https://docs.example.com/mcp", Headers: map[string]string{"AUTHORIZATION": "keychain:old"}},
		"mirror": {Command: "srv", Env: map[string]string{"TOKEN": "keychain:mcp-github-shared"}},
	} {
		if err := a.SetMCPServer(name, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.MCPServerLogin(ctx, "github", MCPSecretEnv, "GITHUB_TOKEN", " ghp_0123456789abcdefghij \n"); err != nil {
		t.Fatal(err)
	}
	if got := a.Config().MCP.Servers["github"].Env["GITHUB_TOKEN"]; got != "keychain:mcp-github-github_token" {
		t.Fatalf("env = %q", got)
	}
	if err := a.MCPServerLogin(ctx, "docs", MCPSecretHeader, "Authorization", "Bearer abc"); err != nil {
		t.Fatal(err)
	}
	if got := a.Config().MCP.Servers["docs"].Headers; len(got) != 1 || got["Authorization"] != "keychain:mcp-docs-authorization" {
		t.Fatalf("headers = %v", got)
	}
	stored := strings.Join(kc.Inputs(), "\n")
	for _, entry := range []string{"mcp-github-github_token", "mcp-docs-authorization"} {
		if !slices.ContainsFunc(kc.Calls(), func(c string) bool { return strings.Contains(c, entry) }) && !strings.Contains(stored, entry) {
			t.Fatalf("%s was not stored: %v %q", entry, kc.Calls(), stored)
		}
	}
	raw, _ := os.ReadFile(a.ConfigStore().Path())
	if bytes.Contains(raw, []byte("ghp_0123456789")) || bytes.Contains(raw, []byte("Bearer abc")) {
		t.Fatalf("secrets in the config file:\n%s", raw)
	}

	calls := len(kc.Calls())
	for _, tc := range []struct {
		name, kind, key, secret string
		want                    errdefs.Kind
	}{
		{"docs", MCPSecretEnv, "TOKEN", "x", errdefs.KindInvalidArgument},
		{"github", MCPSecretHeader, "Authorization", "x", errdefs.KindInvalidArgument},
		{"github", "cookie", "x", "x", errdefs.KindInvalidArgument},
		{"github", MCPSecretEnv, "TOKEN", "  ", errdefs.KindInvalidArgument},
		{"docs", MCPSecretHeader, "Content-Type", "x", errdefs.KindInvalidArgument},
		{"github", MCPSecretEnv, "A=B", "x", errdefs.KindInvalidArgument},
		{"nope", MCPSecretEnv, "TOKEN", "x", errdefs.KindNotFound},
	} {
		if err := a.MCPServerLogin(ctx, tc.name, tc.kind, tc.key, tc.secret); errdefs.KindOf(err) != tc.want {
			t.Errorf("login %+v = %v", tc, err)
		}
	}
	if len(kc.Calls()) != calls {
		t.Fatalf("a rejected login must not touch the keychain: %v", kc.Calls()[calls:])
	}

	if err := a.RemoveMCPServer(ctx, "github"); err != nil {
		t.Fatal(err)
	}
	deleted := strings.Join(kc.Calls()[calls:], "\n")
	if !strings.Contains(deleted, "mcp-github-github_token") || strings.Contains(deleted, "mcp-github-shared") || strings.Contains(deleted, "someone-else") {
		t.Fatalf("deleted keychain entries:\n%s", deleted)
	}
	if _, ok := a.Config().MCP.Servers["github"]; ok {
		t.Fatal("github must be gone")
	}
}

func TestMCPPermitted(t *testing.T) {
	t.Parallel()
	lab := &AITarget{ID: "lab/dev", Name: "dev", Lab: true}
	cloud := &AITarget{ID: "cluster/prod", Name: "prod", Policy: config.DataPolicyCloud}
	local := &AITarget{ID: "cluster/secure", Name: "secure", Policy: config.DataPolicyLocalOnly}
	for _, tc := range []struct {
		s                 config.MCPServerConfig
		lab, cloud, local bool
	}{
		{config.MCPServerConfig{Command: "x"}, true, false, false},
		{config.MCPServerConfig{Command: "x", Disabled: true}, false, false, false},
		{config.MCPServerConfig{Command: "x", Targets: []string{"*"}}, true, true, false},
		{config.MCPServerConfig{Command: "x", Targets: []string{"*"}, Local: true}, true, true, true},
		{config.MCPServerConfig{Command: "x", Targets: []string{"prod"}}, false, true, false},
		{config.MCPServerConfig{Command: "x", Targets: []string{"secure"}, Local: true}, false, false, true},
		{config.MCPServerConfig{URL: "https://x", Targets: []string{"dev", "secure"}}, true, false, false},
	} {
		if got := [3]bool{mcpPermitted(tc.s, lab), mcpPermitted(tc.s, cloud), mcpPermitted(tc.s, local)}; got != [3]bool{tc.lab, tc.cloud, tc.local} {
			t.Errorf("%+v: lab/cloud/local = %v", tc.s, got)
		}
	}
}

func TestAgentsGetPermittedMCPTools(t *testing.T) {
	t.Parallel()
	a := mcpApp(t, execx.NewFake())
	var logs bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	cfg := config.Default()
	cfg.AI = config.AIConfig{Default: "local", Providers: map[string]config.ProviderConfig{"local": {Type: config.ProviderOllama, Model: "qwen3"}}}
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"github":   {Command: "github-mcp-server"},
		"docs":     {URL: "https://docs.example.com/mcp", Targets: []string{"prod"}},
		"local-db": {Command: "db-mcp", Targets: []string{"*"}, Local: true},
		"off":      {Command: "x", Targets: []string{"*"}, Disabled: true},
		"broken":   {Command: "x", Targets: []string{"*"}},
	}
	a.ConfigStore().Set(cfg)
	bed := useTestHub(t, a, map[string]*mcp.Server{"github": toolServer(), "docs": toolServer(), "local-db": toolServer(), "off": toolServer()})

	names := func(target *AITarget) []string {
		ag, err := a.NewAgent(t.Context(), target, "", "test", nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, tool := range ag.Tools.Tools() {
			if strings.Contains(tool.Name, "__") {
				out = append(out, tool.Name)
			}
		}
		slices.Sort(out)
		return out
	}
	for _, tc := range []struct {
		target *AITarget
		want   []string
	}{
		{&AITarget{ID: "lab/dev", Name: "dev", Lab: true}, []string{"github__create_issue", "github__get_issue", "local-db__create_issue", "local-db__get_issue"}},
		{&AITarget{ID: "cluster/prod", Name: "prod", Policy: config.DataPolicyRedactedCloud}, []string{"docs__get_issue", "local-db__get_issue"}},
		{&AITarget{ID: "cluster/secure", Name: "secure", Policy: config.DataPolicyLocalOnly}, []string{"local-db__get_issue"}},
	} {
		if got := names(tc.target); !slices.Equal(got, tc.want) {
			t.Errorf("%s: tools = %v, want %v", tc.target.ID, got, tc.want)
		}
	}
	if bed.dialCount("off") != 0 || bed.dialCount("github") != 1 {
		t.Fatalf("dials = %v", bed.dials)
	}
	if !strings.Contains(logs.String(), "skipping an external MCP server") || !strings.Contains(logs.String(), "server=broken") {
		t.Fatalf("logs = %s", logs.String())
	}
}

func TestChangeRegistry(t *testing.T) {
	t.Parallel()
	a := mcpApp(t, execx.NewFake())
	cfg := config.Default()
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"github": {Command: "github-mcp-server"},
		"other":  {Command: "x"},
		"prod":   {Command: "x", Targets: []string{"prod"}},
		"gone":   {Command: "x"},
	}
	a.ConfigStore().Set(cfg)
	bed := useTestHub(t, a, map[string]*mcp.Server{"github": toolServer(), "other": toolServer(), "prod": toolServer()})
	lab := &AITarget{ID: "lab/dev", Name: "dev", Lab: true}
	ctx := t.Context()

	if r, err := a.changeRegistry(ctx, lab, "rollout_undo"); err != nil || len(bed.dials) != 0 {
		t.Fatalf("built-in tool = %v, %v (dials %v)", r, err, bed.dials)
	}
	r, err := a.changeRegistry(ctx, lab, "github__create_issue")
	if err != nil {
		t.Fatal(err)
	}
	if bed.dialCount("github") != 1 || bed.dialCount("other") != 0 {
		t.Fatalf("only the tool's server is contacted: %v", bed.dials)
	}
	env := &agent.Env{Target: lab.ID, Lab: true}
	res, err := r.ApplyApproved(ctx, env, "github__create_issue", json.RawMessage(`{"title":"x"}`))
	if err != nil || res != `created with {"title":"x"}` {
		t.Fatalf("apply = %q, %v", res, err)
	}
	if _, err := a.changeRegistry(ctx, lab, "prod__create_issue"); !errdefs.Is(err, errdefs.KindFailedPrecondition) || !strings.Contains(err.Error(), "may not be used for lab/dev") {
		t.Fatalf("not permitted = %v", err)
	}
	if _, err := a.changeRegistry(ctx, lab, "github__delete_everything"); !errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("unknown tool = %v", err)
	}
	_, err = a.changeRegistry(ctx, lab, "gone__create_issue")
	if err == nil || !strings.Contains(strings.Join(errdefs.Hints(err), " "), "stays pending") {
		t.Fatalf("unreachable server = %v (hints %v)", err, errdefs.Hints(err))
	}
}

func TestMCPHubLifecycle(t *testing.T) {
	t.Parallel()
	a := mcpApp(t, execx.NewFake())
	cfg := config.Default()
	cfg.MCP.Servers = map[string]config.MCPServerConfig{"github": {Command: "github-mcp-server"}}
	a.ConfigStore().Set(cfg)
	bed := useTestHub(t, a, map[string]*mcp.Server{"github": toolServer()})
	h := a.MCPHub()
	if a.MCPHub() != h {
		t.Fatal("the hub must be shared")
	}
	st, err := a.TestMCPServer(t.Context(), "github")
	if err != nil || st.Tools != 2 || st.ReadOnly != 1 {
		t.Fatalf("test = %+v, %v", st, err)
	}
	tools, err := a.MCPServerTools(t.Context(), "github")
	if err != nil || len(tools) != 2 {
		t.Fatalf("tools = %+v, %v", tools, err)
	}
	if _, err := a.TestMCPServer(t.Context(), "nope"); !errdefs.IsNotFound(err) {
		t.Fatalf("unknown server = %v", err)
	}
	if err := a.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	bed.mu.Lock()
	sessions := slices.Clone(bed.sessions)
	bed.mu.Unlock()
	for _, ss := range sessions {
		_ = ss.Wait() // ended by Close
	}
	mcpHubs.Lock()
	_, kept := mcpHubs.byApp[a]
	mcpHubs.Unlock()
	if kept {
		t.Fatal("Close must drop the hub")
	}
	if _, err := a.MCPHub().Tools(t.Context(), "github"); !errdefs.Is(err, errdefs.KindUnavailable) {
		t.Fatalf("after Close = %v", err)
	}
}
