package web

import (
	"net/http"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// paletteItem is one command palette entry. app.js navigates to Href,
// posts to Post (with Values) or switches the theme.
type paletteItem struct {
	Group    string            `json:"group"`
	Title    string            `json:"title"`
	Keywords string            `json:"keywords,omitempty"`
	Icon     string            `json:"icon,omitempty"`
	Hint     string            `json:"hint,omitempty"`
	Href     string            `json:"href,omitempty"`
	Post     string            `json:"post,omitempty"`
	Values   map[string]string `json:"values,omitempty"`
	Theme    string            `json:"theme,omitempty"`
	// SearchOnly items appear only once the user types.
	SearchOnly bool `json:"searchOnly,omitempty"`
}

// paletteActions are the palette's fixed commands.
var paletteActions = []paletteItem{
	{Title: "Create a lab", Icon: "rocket", Href: "/labs/new", Keywords: "new init wizard blueprint up"},
	{Title: "Scan for problems now", Icon: "radar", Post: "/problems/scan", Keywords: "detect aiops"},
	{Title: "Ask the AI agent", Icon: "sparkles", Href: "/ask", Keywords: "chat question troubleshoot"},
	{Title: "Add an AI provider", Icon: "bot", Href: "/settings/ai", Keywords: "copilot claude gemini ollama openai model"},
	{Title: "Attach a cluster", Icon: "network", Href: "/settings/clusters", Keywords: "kubeconfig context openshift gke"},
	{Title: "Connect GitHub", Icon: "git-branch", Href: "/settings/git", Keywords: "github enterprise token gitops argo repositories pull request"},
	{Title: "Add an MCP server", Icon: "plug", Href: "/mcp", Keywords: "github grafana dynatrace tools"},
	{Title: "Use hangar from VS Code, Claude or Cursor", Icon: "plug", Href: "/mcp?tab=clients", Keywords: "mcp client config editor"},
	{Title: "Add a notification channel", Icon: "bell", Href: "/settings/notifications", Keywords: "slack teams chat webhook"},
	{Title: "Deploy to Cloud Run", Icon: "cloud", Href: "/cloudrun", Keywords: "knative service gcp"},
	{Title: "Forward the GCP emulators", Icon: "cloud-cog", Post: "/gcp/forward/start", Keywords: "pubsub firestore spanner bigtable"},
	{Title: "Plan infrastructure as code", Icon: "file-code", Href: "/iac", Keywords: "terraform tofu drift"},
	{Title: "Run the doctor", Icon: "stethoscope", Href: "/doctor", Keywords: "checks health requirements"},
	{Title: "Trust the lab certificate authority", Icon: "badge-check", Href: "/certificates", Keywords: "tls ca https"},
	{Title: "Edit config.yaml", Icon: "sliders-horizontal", Href: "/settings/config", Keywords: "settings configuration yaml"},
	{Title: "Open the console", Icon: "square-terminal", Href: "/console", Keywords: "cli terminal command run"},
	{Title: "Manage the background service", Icon: "server", Href: "/server", Keywords: "daemon launchd systemd"},
	{Title: "Prune jobs older than 30 days", Icon: "trash", Post: "/jobs/prune", Values: map[string]string{"olderThan": "720h"}, Keywords: "clean"},
}

// palette lists everything the command palette can jump to or run.
func (s *Server) palette(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var items []paletteItem
	add := func(it paletteItem) {
		if !views.ScriptIcon(it.Icon) {
			it.Icon = "arrow-right"
		}
		items = append(items, it)
	}
	for _, g := range views.Nav {
		for _, n := range g.Items {
			add(paletteItem{Group: "Go to", Title: n.Label, Icon: n.Icon, Href: n.Href, Keywords: g.Title})
		}
	}
	for i := range paletteActions {
		a := paletteActions[i] // a copy: the table is shared
		a.Group = "Actions"
		add(a)
	}
	labs := s.labs(ctx)
	for i := range labs {
		l := &labs[i]
		base := "/labs/" + l.Name
		add(paletteItem{Group: "Labs", Title: "Open lab " + l.Name, Icon: "boxes", Href: base, Hint: string(l.Status)})
		add(paletteItem{Group: "Labs", Title: "Work on " + l.Name, Icon: "arrow-right", Post: "/context", Values: map[string]string{"lab": l.Name, "next": "/"}, Keywords: "switch context"})
		switch l.Status {
		case lab.StatusStopped:
			add(paletteItem{Group: "Labs", Title: "Start " + l.Name, Icon: "play", Post: base + "/resume", Keywords: "resume"})
		case lab.StatusReady, lab.StatusDegraded:
			add(paletteItem{Group: "Labs", Title: "Stop " + l.Name, Icon: "square", Post: base + "/down", Keywords: "down pause"})
		default: // creating, failed or destroying: nothing to start or stop
		}
		add(paletteItem{Group: "Labs", Title: "Apply the blueprint of " + l.Name, Icon: "refresh-cw", Post: base + "/up", Keywords: "up reconcile"})
		add(paletteItem{Group: "Labs", Title: "Edit the blueprint of " + l.Name, Icon: "file-code", Href: base + "/blueprint", Keywords: "yaml hangar.yaml"})
		add(paletteItem{Group: "Labs", Title: "Endpoints of " + l.Name, Icon: "network", Href: base + "/endpoints", Keywords: "urls grafana argocd credentials"})
	}
	if rows, err := s.problemRows(ctx, aiops.ListOptions{Active: true, Limit: 25}); err == nil {
		for i := range rows {
			p := &rows[i]
			add(paletteItem{Group: "Problems", Title: p.Title, Icon: "triangle-alert", Href: "/problems/" + p.ID, Hint: p.Severity, Keywords: p.Target})
		}
	}
	jobList := s.jobRows(ctx, jobs.ListOptions{Status: jobs.StatusRunning, Limit: 10})
	for i := range jobList {
		j := &jobList[i]
		add(paletteItem{Group: "Running jobs", Title: j.Kind + " " + j.Lab, Icon: "activity", Href: "/jobs/" + j.ID, Hint: j.Status})
	}
	if cs, err := s.chatStore(ctx); err == nil {
		if convs, err := cs.List(ctx, 10); err == nil {
			for _, c := range convs {
				add(paletteItem{Group: "Conversations", Title: c.Title, Icon: "sparkles", Href: "/ask/" + c.ID, Keywords: c.Target})
			}
		}
	}
	cfg := s.app.Config()
	for _, name := range sortedKeys(cfg.AI.Providers) {
		add(paletteItem{Group: "AI", Title: "Use " + name + " as the default AI provider", Icon: "bot", Post: "/settings/ai/" + name + "/default", Hint: cfg.AI.Providers[name].Model})
	}
	// Every CLI command finds its page: typing "hangar down" or "ai add"
	// lands where the dashboard does the same thing.
	shorts := make(map[string]string, len(s.opts.Commands))
	for _, c := range s.opts.Commands {
		shorts[c.Path] = c.Short
	}
	current := s.currentLabName(r, labs)
	for _, path := range sortedKeys(CLIParity) {
		f := CLIParity[path]
		if f.Exempt != "" {
			continue
		}
		page := f.PageFor(current)
		add(paletteItem{Group: "CLI commands", Title: "hangar " + path, Icon: "square-terminal", Href: page, Hint: page, Keywords: shorts[path], SearchOnly: true})
	}
	for _, t := range []struct{ name, title, icon string }{{"dark", "Dark theme", "moon"}, {"light", "Light theme", "sun"}, {"system", "System theme", "monitor"}} {
		add(paletteItem{Group: "Theme", Title: t.title, Icon: t.icon, Theme: t.name, Keywords: "appearance color"})
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, r, items, nil)
}
