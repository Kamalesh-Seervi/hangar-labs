package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadMissingFileUsesDefaults(t *testing.T) {
	t.Parallel()
	cfg, err := Load(filepath.Join(t.TempDir(), "absent.yaml"), false, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UI.Address != DefaultUIAddress || cfg.Log.Level != "warn" || !cfg.UI.ShouldOpenBrowser() {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadMissingExplicitFileFails(t *testing.T) {
	t.Parallel()
	_, err := Load(filepath.Join(t.TempDir(), "absent.yaml"), true, envMap(nil))
	if !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("err = %v", err)
	}
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadParsesFileAndAppliesEnv(t *testing.T) {
	t.Parallel()
	p := writeFile(t, `
log: {level: debug}
ai:
  default: copilot-litellm
  providers:
    copilot-litellm: {type: openai-compatible, baseURL: "http://127.0.0.1:4000/v1", model: claude-copilot, apiKeyRef: "keychain:litellm"}
    vertex: {type: gemini, vertex: {project: p, location: us-central1}}
targets:
  work-ocp: {context: ocp-ro}
`)
	cfg, err := Load(p, true, envMap(map[string]string{"HANGAR_LOG_FORMAT": "json"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Log.Level != "debug" || cfg.Log.Format != "json" {
		t.Fatalf("log = %+v", cfg.Log)
	}
	if cfg.UI.Address != DefaultUIAddress {
		t.Fatalf("defaults must survive partial files: %+v", cfg.UI)
	}
	if got := cfg.Targets["work-ocp"].DataPolicy; got != DataPolicyLocalOnly {
		t.Fatalf("attached targets must default to local-only, got %q", got)
	}
	if cfg.AI.Providers["copilot-litellm"].Model != "claude-copilot" {
		t.Fatalf("providers = %+v", cfg.AI.Providers)
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	t.Parallel()
	p := writeFile(t, "log: {level: info, colour: true}\n")
	_, err := Load(p, true, envMap(nil))
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || !strings.Contains(err.Error(), "colour") {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateReportsAllProblems(t *testing.T) {
	t.Parallel()
	p := writeFile(t, `
log: {level: loud, format: xml}
ui: {address: "0.0.0.0:4264"}
ai:
  default: missing
  providers:
    Bad_Name: {type: magic, baseURL: "ftp://x", apiKeyRef: "plain-text-key"}
    openai: {type: openai-compatible, vertex: {project: p, location: l}}
targets:
  prod: {dataPolicy: everywhere}
notify:
  channels:
    Team: {type: pager, urlRef: "https://hooks.slack.com/x", events: [opened, exploded], minSeverity: loud}
    chat: {type: slack}
    laptop: {type: desktop}
`)
	_, err := Load(p, true, envMap(nil))
	if err == nil {
		t.Fatal("expected validation error")
	}
	for _, want := range []string{
		"log.level", "log.format", "ui.address", "not a loopback", "ai.default", "Bad_Name: name",
		"Bad_Name.type", "Bad_Name.baseURL", "Bad_Name.apiKeyRef", "openai.vertex: only valid",
		"targets.prod.context", "targets.prod.dataPolicy",
		"notify.channels.Team: name", "notify.channels.Team.type", "notify.channels.Team.urlRef", "notify.channels.Team.events: \"exploded\"",
		"notify.channels.Team.minSeverity", "notify.channels.chat.urlRef: required",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "sub", "config.yaml")
	in := Default()
	in.AI = AIConfig{Default: "local", Providers: map[string]ProviderConfig{"local": {Type: ProviderOllama, Model: "qwen3"}}}
	in.Targets = map[string]TargetConfig{"gke": {Context: "gke_proj_zone_c", DataPolicy: DataPolicyRedactedCloud}}
	in.Notify.Channels = map[string]ChannelConfig{"team": {Type: ChannelSlack, URLRef: "keychain:notify-team", Events: []string{EventOpened}}}
	if err := Save(p, in); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v, %v", st, err)
	}
	out, err := Load(p, true, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if out.AI.Providers["local"].Model != "qwen3" || out.Targets["gke"].DataPolicy != DataPolicyRedactedCloud ||
		out.Notify.Channels["team"].Events[0] != EventOpened {
		t.Fatalf("round trip mismatch: %+v", out)
	}
}

func TestValidateLoopbackAddress(t *testing.T) {
	t.Parallel()
	for addr, ok := range map[string]bool{
		"127.0.0.1:4264": true, "localhost:0": true, "[::1]:8080": true,
		"0.0.0.0:4264": false, "192.168.1.5:80": false, "127.0.0.1": false, "127.0.0.1:99999": false,
	} {
		if err := ValidateLoopbackAddress(addr); (err == nil) != ok {
			t.Errorf("ValidateLoopbackAddress(%q) err = %v, want ok=%v", addr, err, ok)
		}
	}
}

func TestResolvePaths(t *testing.T) {
	t.Parallel()
	p, err := ResolvePaths(envMap(map[string]string{"HOME": "/home/u", "XDG_STATE_HOME": "relative/ignored"}))
	if err != nil {
		t.Fatal(err)
	}
	if p.ConfigDir != "/home/u/.config/hangar" || p.StateDir != "/home/u/.local/state/hangar" || p.CacheDir != "/home/u/.cache/hangar" {
		t.Fatalf("paths = %+v", p)
	}
	if p.DBFile() != "/home/u/.local/state/hangar/hangar.db" || p.LabDir("dev") != "/home/u/.local/state/hangar/labs/dev" {
		t.Fatalf("derived paths wrong: %s %s", p.DBFile(), p.LabDir("dev"))
	}

	p, err = ResolvePaths(envMap(map[string]string{"HANGAR_HOME": "/opt/hangar", "HOME": "/home/u"}))
	if err != nil || p.ConfigDir != "/opt/hangar" || p.StateDir != "/opt/hangar/state" {
		t.Fatalf("HANGAR_HOME paths = %+v, %v", p, err)
	}
}

func TestPathsEnsure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := Paths{ConfigDir: filepath.Join(root, "c"), StateDir: filepath.Join(root, "s"), CacheDir: filepath.Join(root, "k")}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p.RunDir())
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("run dir = %v, %v", st, err)
	}
}

func TestMCPServersParseAndRoundTrip(t *testing.T) {
	t.Parallel()
	p := writeFile(t, `
targets:
  prod: {context: prod}
mcp:
  servers:
    github:
      command: npx
      args: [-y, "@modelcontextprotocol/server-github"]
      env: {GITHUB_PERSONAL_ACCESS_TOKEN: "keychain:mcp-github-github_personal_access_token", LOG_LEVEL: info}
      dir: /tmp
      targets: ["*"]
      local: true
      tools: {allow: ["get_*", "list_*", create_issue], deny: [delete_*], readOnly: ["search_*"]}
      timeout: 1m
    docs:
      url: https://mcp.example.com/mcp
      headers: {Authorization: "env:DOCS_TOKEN", X-Team: platform}
      disabled: true
`)
	cfg, err := Load(p, true, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	gh, docs := cfg.MCP.Servers["github"], cfg.MCP.Servers["docs"]
	if gh.Transport() != MCPTransportStdio || docs.Transport() != MCPTransportHTTP {
		t.Fatalf("transports = %s, %s", gh.Transport(), docs.Transport())
	}
	if gh.CallTimeout() != time.Minute || docs.CallTimeout() != DefaultMCPTimeout {
		t.Fatalf("timeouts = %s, %s", gh.CallTimeout(), docs.CallTimeout())
	}
	if !gh.Local || gh.Tools.ReadOnly[0] != "search_*" || !docs.Disabled || docs.Headers["X-Team"] != "platform" {
		t.Fatalf("servers = %+v", cfg.MCP.Servers)
	}

	out := filepath.Join(t.TempDir(), "config.yaml")
	if err := Save(out, cfg); err != nil {
		t.Fatal(err)
	}
	again, err := Load(out, true, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.MCP, cfg.MCP) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", again.MCP, cfg.MCP)
	}
	data, _ := os.ReadFile(out)
	if !strings.Contains(string(data), "readOnly:") || !strings.Contains(string(data), "keychain:mcp-github") {
		t.Fatalf("saved file:\n%s", data)
	}

	// No servers, no mcp section.
	if err := Save(out, Default()); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(out); strings.Contains(string(data), "mcp") {
		t.Fatalf("an empty mcp section must be omitted:\n%s", data)
	}
}

func TestMCPServersValidate(t *testing.T) {
	t.Parallel()
	p := writeFile(t, `
mcp:
  servers:
    Bad_Name: {command: srv}
    neither: {}
    both: {command: srv, url: "https://x.example"}
    shell: {command: "npx -y server"}
    abs-with-space: {command: "/opt/My Tools/server"}
    badurl: {url: "ftp://user:hunter2@x.example/mcp"}
    relurl: {url: "/mcp"}
    http-extras: {url: "https://x.example", args: [a], env: {A: b}, dir: /tmp, local: true}
    stdio-headers: {command: srv, headers: {A: b}, dir: relative/dir}
    env: {command: srv, env: {"A=B": x, GOOD: "keychain:", OTHER: "env:"}}
    headers: {url: "https://x.example", headers: {"Bad Header": x, Content-Type: x, X-Line: "a\nb", X-Ref: "keychain:"}}
    globs: {command: srv, tools: {allow: ["[", ""], deny: ["a\\"], readOnly: ["x[]"]}}
    targets: {command: srv, targets: ["*", lab-1, Not_Valid]}
    slow: {command: srv, timeout: 11m}
    zero: {command: srv, timeout: 0s}
    junk: {command: srv, timeout: soon}
`)
	_, err := Load(p, true, envMap(nil))
	if err == nil {
		t.Fatal("expected validation error")
	}
	for _, want := range []string{
		"mcp.servers.Bad_Name: name must be",
		"mcp.servers.neither: set command",
		"mcp.servers.both: command and url are mutually exclusive",
		`mcp.servers.shell.command: "npx -y server" runs without a shell`,
		"mcp.servers.badurl.url: must be an absolute http(s) URL",
		"mcp.servers.relurl.url: must be",
		"mcp.servers.http-extras.args: only valid with command",
		"mcp.servers.http-extras.env: only valid with command",
		"mcp.servers.http-extras.dir: only valid with command",
		"mcp.servers.http-extras.local: only stdio servers",
		"mcp.servers.stdio-headers.headers: only valid with url",
		`mcp.servers.stdio-headers.dir: "relative/dir" must be an absolute path`,
		`mcp.servers.env.env: "A=B" is not a valid variable name`,
		`mcp.servers.env.env.GOOD: "keychain:" must be keychain:<name>`,
		`mcp.servers.env.env.OTHER: "env:" must be`,
		`mcp.servers.headers.headers: "Bad Header" is not a valid header name`,
		"mcp.servers.headers.headers: Content-Type is set by hangar",
		"mcp.servers.headers.headers.X-Line: values must be a single line",
		`mcp.servers.headers.headers.X-Ref: "keychain:" must be`,
		`mcp.servers.globs.tools.allow: "[": syntax error in pattern`,
		"mcp.servers.globs.tools.allow: empty pattern",
		`mcp.servers.globs.tools.deny: "a\\": syntax error`,
		`mcp.servers.globs.tools.readOnly: "x[]": syntax error`,
		`mcp.servers.targets.targets: "Not_Valid" must be a lab`,
		`mcp.servers.slow.timeout: "11m" must be a duration up to 10m0s`,
		`mcp.servers.zero.timeout: "0s"`,
		`mcp.servers.junk.timeout: "soon"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"hunter2", "abs-with-space", "lab-1"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Errorf("unexpected %q in:\n%v", unwanted, err)
		}
	}
}

func TestIsSecretRef(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{"keychain:a": true, "env:A": true, "env:": true, "literal": false, "Bearer x": false, "": false} {
		if IsSecretRef(v) != want {
			t.Errorf("IsSecretRef(%q) = %v", v, !want)
		}
	}
}

func TestGitHosts(t *testing.T) {
	t.Parallel()
	p := writeFile(t, `
git:
  hosts:
    github.com: {tokenRef: "keychain:git-github.com"}
    github.example.com: {tokenRef: "env:GHE_TOKEN"}
    ghe.test:8443: {apiURL: "https://ghe.test:8443/api/v3"}
`)
	cfg, err := Load(p, true, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Git.Hosts) != 3 || cfg.Git.Hosts["github.example.com"].TokenRef != "env:GHE_TOKEN" {
		t.Fatalf("hosts = %+v", cfg.Git.Hosts)
	}
	out := filepath.Join(t.TempDir(), "config.yaml")
	if err := Save(out, cfg); err != nil {
		t.Fatal(err)
	}
	if again, err := Load(out, true, envMap(nil)); err != nil || !reflect.DeepEqual(again.Git, cfg.Git) {
		t.Fatalf("round trip = %+v, %v", again.Git, err)
	}

	bad := writeFile(t, `
git:
  hosts:
    GitHub.com: {}
    github.com/acme: {}
    literal.example: {tokenRef: "ghp_0123456789"}
    plain.example: {apiURL: "http://plain.example/api/v3"}
    relative.example: {apiURL: "/api/v3"}
`)
	_, err = Load(bad, true, envMap(nil))
	for _, want := range []string{
		"git.hosts.GitHub.com: must be a lowercase host name",
		"git.hosts.github.com/acme: must be a lowercase host name",
		`git.hosts.literal.example.tokenRef: "ghp_0123456789" must be keychain:<name> or env:<VAR>`,
		"git.hosts.plain.example.apiURL: \"http://plain.example/api/v3\" must use https",
		"git.hosts.relative.example.apiURL: \"/api/v3\" must be an absolute https URL",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("validation is missing %q in: %v", want, err)
		}
	}
}
