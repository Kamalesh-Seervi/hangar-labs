package app

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/mcphub"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/redact"
)

// External MCP servers: the hub that gives hangar's agent their tools, and
// the services the CLI and the dashboard manage them with.

// mcpHubs keeps each App's hub beside the App rather than in it, so that
// the feature stays in this file; Close removes the entry. An entry's
// fields are guarded by its App's mu.
var mcpHubs = struct {
	sync.Mutex
	byApp map[*App]*mcpHubEntry
}{byApp: map[*App]*mcpHubEntry{}}

type mcpHubEntry struct {
	hub     *mcphub.Hub
	synced  bool
	version uint64 // of the configuration the hub was synced with
}

// MCPHub returns the client for the external MCP servers of the
// configuration (mcp.servers), kept in step with it. After Close it
// returns a closed hub, whose methods fail.
func (a *App) MCPHub() *mcphub.Hub {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		h := a.newMCPHub()
		_ = h.Close()
		return h
	}
	version := a.cfg.Version()
	mcpHubs.Lock()
	e := mcpHubs.byApp[a]
	if e == nil {
		e = &mcpHubEntry{hub: a.newMCPHub()}
		mcpHubs.byApp[a] = e
	}
	mcpHubs.Unlock()
	if !e.synced || e.version != version {
		e.hub.Sync(a.Config().MCP.Servers)
		e.synced, e.version = true, version
	}
	return e.hub
}

func (a *App) newMCPHub() *mcphub.Hub {
	return mcphub.New(func(ctx context.Context, ref string) (string, error) { return a.Secrets().Resolve(ctx, ref) }, a.Log)
}

// closeMCPHub ends every session with an external MCP server and stops
// stdio servers; Close calls it.
func (a *App) closeMCPHub() error {
	mcpHubs.Lock()
	e := mcpHubs.byApp[a]
	delete(mcpHubs.byApp, a)
	mcpHubs.Unlock()
	if e == nil {
		return nil
	}
	return e.hub.Close()
}

// mcpPermitted reports whether a server's tools may be used for a target:
// it must be enabled and list the target's name or "*" in targets (no
// targets: labs only). Attached clusters with a local-only data policy only
// get local servers, which keep data on this machine.
func mcpPermitted(s config.MCPServerConfig, t *AITarget) bool {
	switch {
	case s.Disabled:
		return false
	case len(s.Targets) == 0:
		if !t.Lab {
			return false
		}
	case !slices.Contains(s.Targets, "*") && !slices.Contains(s.Targets, t.Name):
		return false
	}
	return t.Lab || t.Policy != config.DataPolicyLocalOnly || s.Local
}

// maxExternalTools caps the tools external servers add to one agent: model
// APIs limit the tools a request may declare (OpenAI's limit is 128).
const maxExternalTools = 96

// addMCPTools registers the tools of the external MCP servers permitted for
// t. A server that cannot be reached is skipped with a warning: an
// investigation never fails because of one.
func (a *App) addMCPTools(ctx context.Context, r *agent.Registry, t *AITarget) {
	servers := a.Config().MCP.Servers
	var names []string
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		if mcpPermitted(servers[name], t) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return
	}
	hub := a.MCPHub()
	lists := make([][]mcphub.ToolInfo, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			tools, err := hub.Tools(ctx, name)
			if err != nil {
				a.Log.Warn("skipping an external MCP server", "server", name, "target", t.ID, "err", err)
				return
			}
			lists[i] = tools
		})
	}
	wg.Wait()
	room := maxExternalTools
	for i, name := range names {
		usable := slices.DeleteFunc(lists[i], func(ti mcphub.ToolInfo) bool { return !ti.Allowed || (!ti.ReadOnly && !t.Lab) })
		if len(usable) > room {
			a.Log.Warn("an external MCP server offers more tools than the agent can take; narrow them with tools.allow",
				"server", name, "tools", len(usable), "used", room)
			// Read-only tools first: they are the ones an investigation needs.
			slices.SortStableFunc(usable, func(x, y mcphub.ToolInfo) int {
				switch {
				case x.ReadOnly == y.ReadOnly:
					return 0
				case x.ReadOnly:
					return -1
				}
				return 1
			})
			usable = usable[:room]
		}
		room -= len(r.AddExternalTools(hub, name, usable, servers[name].CallTimeout()))
	}
}

// changeRegistry returns the tools an approved change is applied with. The
// server of an external tool must be reachable and still permitted for
// the target; otherwise the change stays pending.
func (a *App) changeRegistry(ctx context.Context, t *AITarget, tool string) (*agent.Registry, error) {
	r := agent.NewRegistry(true)
	server, external := agent.ExternalToolServer(tool)
	if !external {
		return r, nil
	}
	servers := a.Config().MCP.Servers
	var candidates []string
	if s, ok := servers[server]; ok {
		if !mcpPermitted(s, t) {
			return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "MCP server %s may not be used for %s (it is disabled, or its targets changed)", server, t.ID),
				"enable it or add the target to mcp.servers."+server+".targets, or deny the change")
		}
		candidates = []string{server}
	} else {
		// The name was shortened into the server's: look at every server.
		for _, name := range slices.Sorted(maps.Keys(servers)) {
			if mcpPermitted(servers[name], t) {
				candidates = append(candidates, name)
			}
		}
	}
	hub := a.MCPHub()
	for _, name := range candidates {
		tools, err := hub.Tools(ctx, name)
		if err != nil {
			return nil, errdefs.WithHint(err, "the change stays pending: approve it again once the server is reachable")
		}
		if slices.Contains(r.AddExternalTools(hub, name, tools, servers[name].CallTimeout()), tool) {
			return r, nil
		}
	}
	return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "no external MCP server offers %s any more, or its tools.allow and tools.deny exclude it", tool),
		"deny the change, or check the server with 'hangar mcp server tools'")
}

// MCPServerView describes an external MCP server for the CLI and the
// dashboard. It holds no secret values: env and header values appear as
// their secret references, and literal values as HiddenValue.
type MCPServerView struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport"` // "stdio" or "http"
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Dir       string            `json:"dir,omitempty"`
	URL       string            `json:"url,omitempty"` // without credentials or query
	Env       map[string]string `json:"env,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	// Targets lists the labs and attached clusters that may use the server
	// ("*": all); empty means every lab and no attached cluster.
	Targets  []string              `json:"targets,omitempty"`
	Local    bool                  `json:"local"`
	Disabled bool                  `json:"disabled"`
	Timeout  string                `json:"timeout"`
	Tools    config.MCPToolsConfig `json:"tools,omitzero"`
	// Status is the connection state in this process.
	Status mcphub.Status `json:"status"`
}

// HiddenValue stands for a literal env or header value in MCPServerView.
// SetMCPServer keeps the current value of a key given as HiddenValue, so a
// form can show a view and save it back.
const HiddenValue = "(hidden)"

// MCPServers lists the configured external MCP servers, by name.
func (a *App) MCPServers() []MCPServerView {
	servers := a.Config().MCP.Servers
	hub := a.MCPHub()
	out := make([]MCPServerView, 0, len(servers))
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		s := servers[name]
		v := MCPServerView{
			Name: name, Transport: s.Transport(), Command: s.Command, Dir: s.Dir,
			Env: hideValues(s.Env), Headers: hideValues(s.Headers), Targets: slices.Clone(s.Targets),
			Local: s.Local, Disabled: s.Disabled, Timeout: s.CallTimeout().String(), Tools: s.Tools, Status: hub.Status(name),
		}
		for _, arg := range s.Args {
			v.Args = append(v.Args, redact.String(arg))
		}
		if s.URL != "" {
			v.URL = mcphub.DisplayURL(s.URL)
		}
		out = append(out, v)
	}
	return out
}

func hideValues(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if config.IsSecretRef(v) {
			out[k] = v
		} else {
			out[k] = HiddenValue
		}
	}
	return out
}

func mcpNotConfigured(name string) error {
	return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "MCP server %q is not configured", name), "list them with 'hangar mcp server list'")
}

// SetMCPServer adds or replaces an external MCP server in the configuration,
// which is validated, backed up and saved; sessions with the old settings
// close. Env and header values given as HiddenValue keep their current
// value. New literal values that look like credentials are refused: store
// those with MCPServerLogin.
func (a *App) SetMCPServer(name string, s config.MCPServerConfig) error {
	_, err := a.cfg.Update(func(c *config.Config) error {
		old := c.MCP.Servers[name]
		var err error
		if s.Env, err = mergeValues(name, "env", s.Env, old.Env); err != nil {
			return err
		}
		if s.Headers, err = mergeValues(name, "header", s.Headers, old.Headers); err != nil {
			return err
		}
		if c.MCP.Servers == nil {
			c.MCP.Servers = map[string]config.MCPServerConfig{}
		}
		c.MCP.Servers[name] = s
		return nil
	})
	return err
}

// mergeValues resolves HiddenValue placeholders against the current values
// and checks new literal values.
func mergeValues(name, kind string, values, current map[string]string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(values))
	for k, v := range values {
		switch {
		case v == HiddenValue:
			cur, ok := current[k]
			if !ok {
				return nil, errdefs.Newf(errdefs.KindInvalidArgument, "mcp.servers.%s: %s %s has no value to keep", name, kind, k)
			}
			v = cur
		case v != current[k] && !config.IsSecretRef(v) && redact.String(v) != v:
			return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument,
				"mcp.servers.%s: the value of %s %s looks like a credential; hangar never stores credentials in its configuration", name, kind, k),
				"store it in the keychain with 'hangar mcp server login "+name+" --"+kind+" "+k+"', or reference an environment variable as env:VAR")
		}
		out[k] = v
	}
	return out, nil
}

// MCPSecretPrefix starts the names of the keychain entries hangar keeps
// for a server.
func MCPSecretPrefix(server string) string { return "mcp-" + server + "-" }

// MCPSecretEntry is the keychain entry MCPServerLogin stores a server's
// secret for key in: mcp-<server>-<key in lowercase>.
func MCPSecretEntry(server, key string) string {
	return MCPSecretPrefix(server) + strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') || r == '_' || r == '-' || r == '.' {
			return r
		}
		return '-'
	}, key)
}

// RemoveMCPServer removes an external MCP server from the configuration,
// and the keychain entries hangar stored for it (mcp-<name>-*) that no
// other server references.
func (a *App) RemoveMCPServer(ctx context.Context, name string) error {
	var entries []string
	if _, err := a.cfg.Update(func(c *config.Config) error {
		s, ok := c.MCP.Servers[name]
		if !ok {
			return mcpNotConfigured(name)
		}
		delete(c.MCP.Servers, name)
		inUse := map[string]bool{}
		for other := range c.MCP.Servers {
			for _, v := range mcpValues(c.MCP.Servers[other]) {
				inUse[v] = true
			}
		}
		for _, v := range mcpValues(s) {
			entry, ok := strings.CutPrefix(v, "keychain:")
			if ok && strings.HasPrefix(entry, MCPSecretPrefix(name)) && !inUse[v] && !slices.Contains(entries, entry) {
				entries = append(entries, entry)
			}
		}
		if len(c.MCP.Servers) == 0 {
			c.MCP.Servers = nil
		}
		return nil
	}); err != nil {
		return err
	}
	slices.Sort(entries)
	for _, entry := range entries {
		if err := a.Secrets().Delete(ctx, entry); err != nil {
			a.Log.Warn("could not remove a keychain entry", "entry", entry, "err", err)
		}
	}
	return nil
}

// mcpValues lists a server's env and header values.
func mcpValues(s config.MCPServerConfig) []string {
	return slices.Concat(slices.Collect(maps.Values(s.Env)), slices.Collect(maps.Values(s.Headers)))
}

// Kinds of MCPServerLogin secrets.
const (
	MCPSecretEnv    = "env"    // an environment variable of a stdio server
	MCPSecretHeader = "header" // a header sent to an HTTP server
)

// MCPServerLogin stores a server's secret in the OS keychain (as
// MCPSecretEntry(name, key)) and sets the server's environment variable
// (kind "env", stdio servers) or header (kind "header", HTTP servers) key
// to a reference to it. A header's secret is its whole value, such as
// "Bearer TOKEN".
func (a *App) MCPServerLogin(ctx context.Context, name, kind, key, secret string) error {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return errdefs.New(errdefs.KindInvalidArgument, "the secret is empty")
	}
	key = strings.TrimSpace(key)
	cfg := a.Config()
	s, ok := cfg.MCP.Servers[name]
	if !ok {
		return mcpNotConfigured(name)
	}
	switch kind {
	case MCPSecretEnv:
		if s.Command == "" {
			return errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "MCP server %s is an HTTP server: it takes credentials in headers", name),
				"use --header, e.g. --header Authorization")
		}
	case MCPSecretHeader:
		if s.URL == "" {
			return errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "MCP server %s is a stdio server: it takes credentials in environment variables", name),
				"use --env with the variable the server reads")
		}
	default:
		return errdefs.Newf(errdefs.KindInvalidArgument, "kind %q must be %s or %s", kind, MCPSecretEnv, MCPSecretHeader)
	}
	entry := MCPSecretEntry(name, key)
	set := func(s config.MCPServerConfig) config.MCPServerConfig {
		ref := "keychain:" + entry
		if kind == MCPSecretEnv {
			s.Env = maps.Clone(s.Env)
			if s.Env == nil {
				s.Env = map[string]string{}
			}
			s.Env[key] = ref
			return s
		}
		s.Headers = maps.Clone(s.Headers)
		if s.Headers == nil {
			s.Headers = map[string]string{}
		}
		for k := range s.Headers {
			if strings.EqualFold(k, key) {
				delete(s.Headers, k)
			}
		}
		s.Headers[key] = ref
		return s
	}
	// Check the key before storing anything, so a bad key leaves no
	// keychain entry behind.
	check := cfg
	check.MCP.Servers = maps.Clone(cfg.MCP.Servers)
	check.MCP.Servers[name] = set(s)
	if err := check.Validate(); err != nil {
		return errdefs.Wrap(errdefs.KindInvalidArgument, err)
	}
	if err := a.Secrets().Set(ctx, entry, secret); err != nil {
		return err
	}
	_, err := a.cfg.Update(func(c *config.Config) error {
		s, ok := c.MCP.Servers[name]
		if !ok {
			return mcpNotConfigured(name)
		}
		c.MCP.Servers[name] = set(s)
		return nil
	})
	return err
}

// TestMCPServer connects to an external MCP server (a disabled one too),
// lists its tools and disconnects; the status reports the latency and tool
// counts.
func (a *App) TestMCPServer(ctx context.Context, name string) (mcphub.Status, error) {
	if _, ok := a.Config().MCP.Servers[name]; !ok {
		return mcphub.Status{Server: name, State: mcphub.StateIdle}, mcpNotConfigured(name)
	}
	return a.MCPHub().Test(ctx, name)
}

// MCPServerTools lists the tools of an enabled external MCP server, with
// whether the agent may use each and whether it needs approval.
func (a *App) MCPServerTools(ctx context.Context, name string) ([]mcphub.ToolInfo, error) {
	if _, ok := a.Config().MCP.Servers[name]; !ok {
		return nil, mcpNotConfigured(name)
	}
	return a.MCPHub().Tools(ctx, name)
}
