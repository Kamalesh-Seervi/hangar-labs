package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

func (s *Server) mcpRoutes(get, post func(string, http.HandlerFunc), actions func(string, http.HandlerFunc, ...string)) {
	get("/mcp", s.mcpPage)
	get("/mcp/servers/new", s.mcpServerForm)
	post("/mcp/servers", s.saveMCPServer)
	get("/mcp/servers/{name}/edit", s.mcpServerForm)
	get("/mcp/servers/{name}/tools", s.mcpServerTools)
	get("/mcp/servers/{name}/login", s.mcpSecretModal)
	post("/mcp/servers/{name}/login", s.mcpServerLogin)
	post("/mcp/servers/{name}/test", s.testMCPServer)
	actions("/mcp/servers/{name}", s.mcpServerAction, "enable", "disable", "remove")
	post("/mcp/clients/{client}/write", s.writeMCPClient)
}

func mcpServerRow(v app.MCPServerView) views.MCPServerRow {
	row := views.MCPServerRow{
		Name: v.Name, Transport: v.Transport, Local: v.Local, Disabled: v.Disabled, Timeout: v.Timeout,
		State: string(v.Status.State), LastError: v.Status.LastError, Tools: v.Status.Tools, Allowed: v.Status.Allowed,
		ReadOnly: v.Status.ReadOnly, LastUsed: v.Status.LastUsed,
	}
	if v.Status.Latency > 0 {
		row.Latency = v.Status.Latency.Round(time.Millisecond).String()
	}
	row.ServerInfo = strings.TrimSpace(v.Status.ServerName + " " + v.Status.ServerVersion)
	if v.Transport == "http" {
		row.Endpoint = v.URL
	} else {
		row.Endpoint = strings.TrimSpace(v.Command + " " + strings.Join(v.Args, " "))
	}
	switch {
	case slices.Contains(v.Targets, "*"):
		row.Targets = "every lab and attached cluster"
	case len(v.Targets) == 0:
		row.Targets = "every lab"
	default:
		row.Targets = strings.Join(v.Targets, ", ")
	}
	for _, k := range sortedKeys(v.Env) {
		row.Secrets = append(row.Secrets, views.KV{Key: k, Value: v.Env[k]})
	}
	for _, k := range sortedKeys(v.Headers) {
		row.Secrets = append(row.Secrets, views.KV{Key: k, Value: v.Headers[k]})
	}
	return row
}

// mcpTargets lists the labs and attached clusters a client entry can serve.
func (s *Server) mcpTargets(ctx context.Context) []views.TargetOption {
	labList := s.labs(ctx)
	targets := s.app.Config().Targets
	out := make([]views.TargetOption, 0, len(labList)+len(targets))
	for i := range labList {
		l := &labList[i]
		out = append(out, views.TargetOption{ID: app.LabTargetPrefix + l.Name, Label: "lab " + l.Name, Lab: true})
	}
	for _, n := range sortedKeys(targets) {
		out = append(out, views.TargetOption{ID: app.ClusterTargetPrefix + n, Label: n + " (attached)"})
	}
	return out
}

// mcpClientConfig is the entry that makes a client run `hangar mcp` for
// serve (a target ID; "" serves the first lab).
func (s *Server) mcpClientConfig(client, serve string) (app.MCPClientConfig, error) {
	home, err := s.home()
	if err != nil {
		return app.MCPClientConfig{}, err
	}
	command, err := s.executable()
	if err != nil {
		command = "hangar"
	}
	args := []string{"mcp"}
	if name, ok := strings.CutPrefix(serve, app.ClusterTargetPrefix); ok {
		args = append(args, "--target", name)
	} else if name, ok := strings.CutPrefix(serve, app.LabTargetPrefix); ok {
		// Pin the lab: clients start the server in their own directory.
		args = append(args, "--lab", name)
	}
	env := map[string]string{}
	if h := s.getenv("HANGAR_HOME"); h != "" {
		env["HANGAR_HOME"] = h
	}
	return app.NewMCPClientConfig(client, "hangar", home, command, args, env)
}

func (s *Server) getenv(k string) string {
	if s.app.Getenv != nil {
		return s.app.Getenv(k)
	}
	return os.Getenv(k)
}

// mcpServe checks a requested target against the choices, defaulting to
// the current lab.
func (s *Server) mcpServe(r *http.Request, targets []views.TargetOption, want string) string {
	for _, t := range targets {
		if t.ID == want {
			return want
		}
	}
	if name, err := s.currentLab(r); err == nil {
		return app.LabTargetPrefix + name
	}
	return ""
}

func (s *Server) mcpPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	v := views.MCPView{Tab: q.Get("tab")}
	serverList := s.app.MCPServers()
	for i := range serverList {
		sv := &serverList[i]
		v.Servers = append(v.Servers, mcpServerRow(*sv))
	}
	switch v.Tab {
	case "clients":
		v.Targets = s.mcpTargets(ctx)
		v.Serve = s.mcpServe(r, v.Targets, q.Get("serve"))
		v.Command, _ = s.executable()
		for _, id := range app.MCPClientNames {
			c, err := s.mcpClientConfig(id, v.Serve)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			cv := views.MCPClientView{ID: id, Title: c.Title, File: c.File, Snippet: c.Snippet()}
			if cv.Status, err = c.Status(); err != nil {
				cv.Error = err.Error()
			}
			v.Clients = append(v.Clients, cv)
		}
	case "tools":
		for _, t := range agent.NewRegistry(true).Tools() {
			v.Tools = append(v.Tools, views.MCPToolRow{Name: t.Name, Description: firstLine(t.Description), Write: t.Write})
		}
	case "activity":
		if _, as, err := s.app.AIOpsStores(ctx); err == nil {
			entries, _ := as.Audit(ctx, 2000)
			for i := range entries {
				e := &entries[i]
				if _, external := agent.ExternalToolServer(e.Tool); (e.Actor == "mcp" || external) && len(v.Activity) < 200 {
					v.Activity = append(v.Activity, views.AuditRow{At: e.At, Actor: e.Actor, Target: e.Target, Tool: e.Tool, Outcome: e.Outcome, Detail: e.Detail, Arguments: string(e.Arguments)})
				}
			}
		}
	default:
		v.Tab = "servers"
	}
	s.render(w, r, http.StatusOK, views.MCPPage(s.page(r, "MCP", "mcp"), v))
}

func (s *Server) writeMCPClient(w http.ResponseWriter, r *http.Request) {
	client := r.PathValue("client")
	serve := s.mcpServe(r, s.mcpTargets(r.Context()), r.PostFormValue("serve"))
	c, err := s.mcpClientConfig(client, serve)
	if err == nil {
		err = c.Write()
	}
	s.audit(r.Context(), serve, "mcp.client.write", map[string]any{"client": client, "file": c.File}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Configured " + c.Title, Message: "Restart it (or reload its MCP servers) to use hangar. The old file is kept as .bak."}, "refresh")
}

// mcpPresets prefill the form for well-known servers. Tokens are never
// part of a preset: they are set with "Set a secret" after saving, as each
// preset's note says.
var mcpPresets = map[string]views.MCPServerForm{
	"github": {
		Name: "github", Transport: "http", URL: "https://api.githubcopilot.com/mcp/",
		ReadOnly: "get_*, list_*, search_*",
		Note:     "GitHub's remote MCP server. After saving, use Set a secret: the Authorization header, as a Bearer token, with a GitHub personal access token.",
	},
	"grafana": {
		Name: "grafana", Transport: "stdio", Command: "uvx", Args: "mcp-grafana", Env: "GRAFANA_URL=http://localhost:3000",
		ReadOnly: "get_*, list_*, query_*, search_*, find_*", Local: true,
		Note: "Grafana's MCP server, run with uv (uvx). Point GRAFANA_URL at your Grafana; after saving, use Set a secret for the GRAFANA_SERVICE_ACCOUNT_TOKEN variable with a service account token.",
	},
	"dynatrace": {
		Name: "dynatrace", Transport: "http", URL: "https://YOUR-TENANT.apps.dynatrace.com/platform-reserved/mcp-gateway/v0.1/servers/dynatrace-mcp/mcp",
		ReadOnly: "get_*, list_*, find_*",
		Note:     "Dynatrace's remote MCP server. Replace YOUR-TENANT; after saving, use Set a secret: the Authorization header, as a Bearer token, with a platform token that has the mcp-gateway:servers:invoke and mcp-gateway:servers:read scopes plus those of the data you query.",
	},
	"kubernetes": {
		Name: "kubernetes", Transport: "stdio", Command: "npx", Args: "-y\nkubernetes-mcp-server@latest\n--read-only", Local: true,
		Note: "The Kubernetes MCP server, read-only, with your current kubeconfig context. Needs Node.js (npx).",
	},
}

func (s *Server) mcpTargetNames(ctx context.Context) []string {
	var out []string
	labList := s.labs(ctx)
	for i := range labList {
		l := &labList[i]
		out = append(out, l.Name)
	}
	return append(out, sortedKeys(s.app.Config().Targets)...)
}

// mcpServerForm renders the add/edit form, also when switching transport.
func (s *Server) mcpServerForm(w http.ResponseWriter, r *http.Request) {
	f := views.MCPServerForm{Transport: "stdio"}
	switch name := r.PathValue("name"); {
	case name != "":
		sc, ok := s.app.Config().MCP.Servers[name]
		if !ok {
			s.fail(w, r, errdefs.Newf(errdefs.KindNotFound, "MCP server %q is not configured", name))
			return
		}
		f = mcpFormFrom(name, sc)
		serverList := s.app.MCPServers()
		for i := range serverList {
			v := &serverList[i]
			if v.Name == name { // show hidden values as such, never the literals
				f.Env, f.Headers = joinPairs(v.Env), joinPairs(v.Headers)
			}
		}
	case r.FormValue("preset") != "":
		f = mcpPresets[r.FormValue("preset")]
	case r.FormValue("transport") != "":
		f = readMCPForm(r)
	}
	if f.Transport == "" {
		f.Transport = "stdio"
	}
	f.AllTargets = s.mcpTargetNames(r.Context())
	s.render(w, r, http.StatusOK, views.MCPServerFormModal(f))
}

func mcpFormFrom(name string, sc config.MCPServerConfig) views.MCPServerForm {
	return views.MCPServerForm{
		Edit: true, Name: name, Transport: sc.Transport(), Command: sc.Command, Args: strings.Join(sc.Args, "\n"), Dir: sc.Dir,
		URL: sc.URL, Timeout: sc.Timeout, Targets: sc.Targets, Local: sc.Local, Disabled: sc.Disabled,
		Allow: strings.Join(sc.Tools.Allow, ", "), Deny: strings.Join(sc.Tools.Deny, ", "), ReadOnly: strings.Join(sc.Tools.ReadOnly, ", "),
	}
}

func readMCPForm(r *http.Request) views.MCPServerForm {
	_ = r.ParseForm()
	return views.MCPServerForm{
		Edit: r.FormValue("edit") == "true", Name: strings.TrimSpace(r.FormValue("name")), Transport: r.FormValue("transport"),
		Command: strings.TrimSpace(r.FormValue("command")), Args: r.FormValue("args"), Dir: strings.TrimSpace(r.FormValue("dir")),
		URL: strings.TrimSpace(r.FormValue("url")), Env: r.FormValue("env"), Headers: r.FormValue("headers"),
		Timeout: strings.TrimSpace(r.FormValue("timeout")), Allow: r.FormValue("allow"), Deny: r.FormValue("deny"), ReadOnly: r.FormValue("readOnly"),
		Targets: r.Form["targets"], Local: r.FormValue("local") == "true", Disabled: r.FormValue("disabled") == "true",
	}
}

func joinPairs(m map[string]string) string {
	lines := make([]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		lines = append(lines, k+"="+m[k])
	}
	return strings.Join(lines, "\n")
}

// parsePairs reads NAME=value lines.
func parsePairs(text, what string) (map[string]string, error) {
	out := map[string]string{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if k = strings.TrimSpace(k); !ok || k == "" {
			return nil, errdefs.Newf(errdefs.KindInvalidArgument, "%s line %q must be NAME=value", what, line)
		}
		out[k] = strings.TrimSpace(v)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// parseList reads comma- or newline-separated items.
func parseList(text string) []string {
	var out []string
	for item := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func mcpConfigFromForm(f views.MCPServerForm) (config.MCPServerConfig, error) {
	sc := config.MCPServerConfig{
		Timeout: f.Timeout, Targets: f.Targets, Disabled: f.Disabled,
		Tools: config.MCPToolsConfig{Allow: parseList(f.Allow), Deny: parseList(f.Deny), ReadOnly: parseList(f.ReadOnly)},
	}
	var err error
	if f.Transport == "http" {
		sc.URL = f.URL
		sc.Headers, err = parsePairs(f.Headers, "header")
		return sc, err
	}
	sc.Command, sc.Dir, sc.Local = f.Command, f.Dir, f.Local
	for line := range strings.SplitSeq(f.Args, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			sc.Args = append(sc.Args, line)
		}
	}
	sc.Env, err = parsePairs(f.Env, "environment")
	return sc, err
}

func (s *Server) saveMCPServer(w http.ResponseWriter, r *http.Request) {
	f := readMCPForm(r)
	sc, err := mcpConfigFromForm(f)
	if err == nil && !config.ValidName(f.Name) {
		err = errdefs.Newf(errdefs.KindInvalidArgument, "invalid name %q: use lowercase letters, digits and dashes", f.Name)
	}
	if _, exists := s.app.Config().MCP.Servers[f.Name]; err == nil && exists && !f.Edit {
		err = errdefs.WithHint(errdefs.Newf(errdefs.KindAlreadyExists, "an MCP server named %q exists", f.Name), "choose another name, or edit it")
	}
	if err == nil {
		err = s.app.SetMCPServer(f.Name, sc)
	}
	s.audit(r.Context(), "", "mcp.server.save", map[string]any{"server": f.Name, "transport": f.Transport}, err)
	if err != nil {
		f.Error, f.Hints = err.Error(), errdefs.Hints(err)
		f.AllTargets = s.mcpTargetNames(r.Context())
		s.render(w, r, http.StatusOK, views.MCPServerFormModal(f))
		return
	}
	setToast(w, toast{Level: "ok", Title: "Saved MCP server " + f.Name, Message: "Test it to list its tools; set tokens with Set a secret."})
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) mcpServerAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.PathValue("name")
	var err error
	t := toast{}
	switch action := r.PathValue("action"); action {
	case "enable", "disable":
		sc, ok := s.app.Config().MCP.Servers[name]
		if !ok {
			err = errdefs.Newf(errdefs.KindNotFound, "MCP server %q is not configured", name)
			break
		}
		sc.Disabled = action == "disable"
		// Hidden values stay as they are: SetMCPServer receives the stored ones.
		err, t.Title = s.app.SetMCPServer(name, sc), name+" "+action+"d"
	case "remove":
		err, t.Title = s.app.RemoveMCPServer(ctx, name), "Removed "+name
	default:
		http.NotFound(w, r)
		return
	}
	s.audit(ctx, "", "mcp.server."+r.PathValue("action"), map[string]any{"server": name}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, t, "refresh")
}

func (s *Server) testMCPServer(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), testTimeout)
	defer cancel()
	st, err := s.app.TestMCPServer(ctx, r.PathValue("name"))
	if err != nil {
		s.render(w, r, http.StatusOK, views.CheckResult(false, err.Error(), errdefs.Hints(err)))
		return
	}
	msg := fmt.Sprintf("%d tools, %d allowed, %d read-only", st.Tools, st.Allowed, st.ReadOnly)
	if st.Latency > 0 {
		msg = "connected in " + st.Latency.Round(time.Millisecond).String() + ": " + msg
	}
	s.render(w, r, http.StatusOK, views.CheckResult(true, msg, nil))
}

func (s *Server) mcpServerTools(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ctx, cancel := context.WithTimeout(r.Context(), testTimeout)
	defer cancel()
	v := views.MCPToolsView{Server: name}
	tools, err := s.app.MCPServerTools(ctx, name)
	if err != nil {
		v.Error, v.Hints = err.Error(), errdefs.Hints(err)
	}
	for _, t := range tools {
		v.Tools = append(v.Tools, views.MCPExternalTool{
			Name: t.Name, AgentName: agent.ExternalToolName(name, t.Name), Title: t.Title, Description: t.Description,
			ReadOnly: t.ReadOnly, Destructive: t.Destructive, Allowed: t.Allowed,
		})
	}
	s.render(w, r, http.StatusOK, views.MCPToolsDrawer(v))
}

func (s *Server) mcpSecretModal(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	sc, ok := s.app.Config().MCP.Servers[name]
	if !ok {
		s.fail(w, r, errdefs.Newf(errdefs.KindNotFound, "MCP server %q is not configured", name))
		return
	}
	f := views.MCPSecretForm{Server: name, Kind: app.MCPSecretEnv, Key: r.URL.Query().Get("key")}
	if sc.URL != "" {
		f.Kind, f.HTTP = app.MCPSecretHeader, true
	}
	s.render(w, r, http.StatusOK, views.MCPSecretModal(f))
}

func (s *Server) mcpServerLogin(w http.ResponseWriter, r *http.Request) {
	name, kind, key := r.PathValue("name"), r.PostFormValue("kind"), r.PostFormValue("key")
	err := s.app.MCPServerLogin(r.Context(), name, kind, key, r.PostFormValue("secret"))
	s.audit(r.Context(), "", "mcp.server.login", map[string]any{"server": name, kind: key}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Stored " + key + " for " + name, Message: "It is in the OS keychain; the configuration references it."}, "refresh")
}
