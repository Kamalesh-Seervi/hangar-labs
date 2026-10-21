package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// TestMCPHelperServer is not a real test: run by the tests below as a
// subprocess (with GO_WANT_MCP_HELPER=1), it is a stdio MCP server.
func TestMCPHelperServer(t *testing.T) {
	if os.Getenv("GO_WANT_MCP_HELPER") != "1" {
		t.Skip("only runs as a helper process")
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "helper", Version: "1.0.0"}, nil)
	ok := func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	}
	schema := map[string]any{"type": "object"}
	srv.AddTool(&mcp.Tool{
		Name: "get_status", Description: "Report the status.\nDetails follow.", InputSchema: schema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, ok)
	srv.AddTool(&mcp.Tool{Name: "list_things", InputSchema: schema}, ok)
	srv.AddTool(&mcp.Tool{Name: "create_thing", Description: "Create a thing.", InputSchema: schema}, ok)
	srv.AddTool(&mcp.Tool{Name: "delete_thing", InputSchema: schema}, ok)
	if err := srv.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestMCPServerCommands(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := map[string]string{"HANGAR_HOME": home}
	run := func(args ...string) result { return runCLI(t, env, append([]string{"mcp", "server"}, args...)...) }

	r := run("add", "github", "--command", "github-mcp-server", "--arg", "stdio",
		"--env", "GITHUB_PERSONAL_ACCESS_TOKEN=keychain:mcp-github-github_personal_access_token", "--env", "LOG_LEVEL=info",
		"--read-only", "get_*", "--timeout", "1m")
	if r.code != 0 || !strings.Contains(r.stdout, "Added MCP server github (stdio: github-mcp-server stdio)") ||
		!strings.Contains(r.stdout, "hangar mcp server login github --env VAR") {
		t.Fatalf("add github = %+v", r)
	}
	r = run("add", "docs", "--url", "https://mcp.example.com/mcp", "--header", "Authorization: env:DOCS_TOKEN", "--header", "X-Team=platform", "--targets", "*")
	if r.code != 0 || !strings.Contains(r.stdout, "Added MCP server docs (http: https://mcp.example.com/mcp)") {
		t.Fatalf("add docs = %+v", r)
	}

	r = run("list", "-o", "json")
	var views []struct {
		Name    string            `json:"name"`
		Env     map[string]string `json:"env"`
		Headers map[string]string `json:"headers"`
		Targets []string          `json:"targets"`
		Timeout string            `json:"timeout"`
		Status  map[string]any    `json:"status"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &views) != nil || len(views) != 2 {
		t.Fatalf("list = %+v", r)
	}
	if d, g := views[0], views[1]; d.Headers["Authorization"] != "env:DOCS_TOKEN" || d.Headers["X-Team"] != "(hidden)" || d.Targets[0] != "*" ||
		g.Env["LOG_LEVEL"] != "(hidden)" || g.Timeout != "1m0s" || g.Status["state"] != "idle" {
		t.Fatalf("views = %+v", views)
	}
	r = run("list")
	for _, want := range []string{"NAME", "github", "stdio", "github-mcp-server stdio", "labs", "keychain:mcp-github-github_personal_access_token", "docs", "http", "env:DOCS_TOKEN"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("list lacks %q:\n%s", want, r.stdout)
		}
	}
	if strings.Contains(r.stdout, "platform") || strings.Contains(r.stdout, "info") {
		t.Errorf("list must not show literal values:\n%s", r.stdout)
	}

	// Updates change only the flags given; KEY= removes a value.
	r = run("add", "github", "--disabled", "--env", "LOG_LEVEL=")
	if r.code != 0 || !strings.Contains(r.stdout, "Updated MCP server github") || !strings.Contains(r.stdout, "--disabled=false") {
		t.Fatalf("update = %+v", r)
	}
	cfg, _ := os.ReadFile(filepath.Join(home, "config.yaml"))
	if !strings.Contains(string(cfg), "disabled: true") || !strings.Contains(string(cfg), "command: github-mcp-server") ||
		strings.Contains(string(cfg), "LOG_LEVEL") || !strings.Contains(string(cfg), "get_*") {
		t.Fatalf("config after update:\n%s", cfg)
	}

	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"add", "both", "--command", "x", "--url", "https://x.example"}, errdefs.ExitUsage, "mutually exclusive"},
		{[]string{"add", "nothing"}, errdefs.ExitUsage, "needs --command"},
		{[]string{"add", "slow", "--command", "x", "--timeout", "11m"}, errdefs.ExitUsage, "mcp.servers.slow.timeout"},
		{[]string{"add", "shell", "--command", "npx -y server"}, errdefs.ExitUsage, "runs without a shell"},
		{[]string{"add", "leaky", "--command", "x", "--env", "TOKEN=ghp_abcdefghijklmnopqrstuvwxyz0123456789"}, errdefs.ExitUsage, "hangar mcp server login leaky --env TOKEN"},
		{[]string{"add", "pairs", "--command", "x", "--env", "NOVALUE"}, errdefs.ExitUsage, "is not KEY=VALUE"},
		{[]string{"add", "Bad_Name", "--command", "x"}, errdefs.ExitUsage, "mcp.servers.Bad_Name: name must be"},
		{[]string{"login", "github"}, errdefs.ExitUsage, "either --env or --header"},
		{[]string{"login", "github", "--env", "A", "--header", "B"}, errdefs.ExitUsage, "either --env or --header"},
		{[]string{"login", "github", "--env", "A", "--bearer"}, errdefs.ExitUsage, "--bearer goes with --header"},
		{[]string{"login", "github", "--header", "Authorization"}, errdefs.ExitUsage, "stdio server"},
		{[]string{"login", "docs", "--env", "TOKEN"}, errdefs.ExitUsage, "HTTP server"},
		{[]string{"login", "nope", "--env", "TOKEN"}, errdefs.ExitError, "not configured"},
		{[]string{"login", "github", "--env", "TOKEN"}, errdefs.ExitUsage, "hangar mcp server login github --env TOKEN"},
		{[]string{"tools", "nope"}, errdefs.ExitError, "not configured"},
		{[]string{"test", "nope"}, errdefs.ExitError, "not configured"},
	} {
		r := run(tc.args...)
		if r.code != tc.code || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("%v = exit %d, stderr %q; want exit %d and %q", tc.args, r.code, r.stderr, tc.code, tc.want)
		}
	}
	if cfg, _ := os.ReadFile(filepath.Join(home, "config.yaml")); strings.Contains(string(cfg), "ghp_") || strings.Contains(string(cfg), "leaky") {
		t.Fatalf("a rejected server must not be saved:\n%s", cfg)
	}

	if r := run("remove", "docs"); r.code != 0 || !strings.Contains(r.stdout, "Removed MCP server docs") {
		t.Fatalf("remove = %+v", r)
	}
	if r := run("rm", "docs"); r.code != errdefs.ExitError || !strings.Contains(r.stderr, "not configured") {
		t.Fatalf("remove twice = %+v", r)
	}
	if r := runCLI(t, nil, "mcp", "server", "test"); r.code != errdefs.ExitPrecondition || !strings.Contains(r.stderr, "no external MCP servers") {
		t.Fatalf("test without servers = %+v", r)
	}
	if r := runCLI(t, nil, "mcp", "server", "list"); r.code != 0 || !strings.Contains(r.stdout, "No external MCP servers") {
		t.Fatalf("empty list = %+v", r)
	}
}

func TestMCPServerTestAndTools(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"HANGAR_HOME": t.TempDir()}
	run := func(args ...string) result { return runCLI(t, env, append([]string{"mcp", "server"}, args...)...) }
	if r := run("add", "helper", "--command", exe, "--arg=-test.run=^TestMCPHelperServer$", "--env", "GO_WANT_MCP_HELPER=1",
		"--read-only", "list_*", "--deny", "delete_*", "--local"); r.code != 0 {
		t.Fatalf("add = %+v", r)
	}

	r := run("test", "helper")
	if r.code != 0 || !strings.Contains(r.stdout, "✓ helper: connected in") || !strings.Contains(r.stdout, "(helper 1.0.0)") ||
		!strings.Contains(r.stdout, "4 tools: 2 read-only, 1 need approval, 1 not allowed") {
		t.Fatalf("test = %+v", r)
	}
	r = run("test", "helper", "-o", "json")
	var results []struct {
		Server string `json:"server"`
		OK     bool   `json:"ok"`
		Status struct {
			Tools   int    `json:"tools"`
			Latency string `json:"latency"`
		} `json:"status"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &results) != nil || len(results) != 1 || !results[0].OK || results[0].Status.Tools != 4 || results[0].Status.Latency == "" {
		t.Fatalf("test -o json = %+v", r)
	}

	r = run("tools", "helper")
	for _, want := range []string{"TOOL", "get_status", "read-only", "Report the status.", "list_things", "create_thing", "approval", "delete_thing", "helper__<tool>"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("tools lacks %q:\n%s", want, r.stdout)
		}
	}
	if strings.Contains(r.stdout, "Details follow") {
		t.Errorf("tools shows one line per tool:\n%s", r.stdout)
	}
	var tools []map[string]any
	if r := run("tools", "helper", "-o", "json"); r.code != 0 || json.Unmarshal([]byte(r.stdout), &tools) != nil || len(tools) != 4 {
		t.Fatalf("tools -o json = %+v", r)
	}

	if r := run("add", "broken", "--command", "hangar-test-no-such-mcp-server"); r.code != 0 {
		t.Fatalf("add broken = %+v", r)
	}
	r = run("test")
	if r.code != errdefs.ExitError || !strings.Contains(r.stdout, "✓ helper") || !strings.Contains(r.stdout, "✗ broken") ||
		!strings.Contains(r.stdout, "absolute path") || !strings.Contains(r.stderr, "1 of 2 MCP servers failed") {
		t.Fatalf("test all = %+v", r)
	}
	if r := run("test", "broken"); r.code != errdefs.ExitError || !strings.Contains(r.stdout, "✗ broken") || strings.Contains(r.stderr, "Error") {
		t.Fatalf("test broken = %+v", r)
	}

	if r := run("add", "helper", "--disabled"); r.code != 0 {
		t.Fatalf("disable = %+v", r)
	}
	if r := run("tools", "helper"); r.code != errdefs.ExitPrecondition || !strings.Contains(r.stderr, "disabled") {
		t.Fatalf("tools of a disabled server = %+v", r)
	}
	if r := run("test", "helper"); r.code != 0 || !strings.Contains(r.stdout, "✓ helper (disabled)") {
		t.Fatalf("test of a disabled server = %+v", r)
	}
}
