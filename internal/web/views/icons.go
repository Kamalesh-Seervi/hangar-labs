package views

import (
	"context"
	"io"
	"strings"

	"github.com/a-h/templ"
)

// Icon renders a Lucide icon inline. Unknown names render nothing (tests
// check that every name used in the templates exists).
func Icon(name string, class ...string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		paths, ok := iconPaths[name]
		if !ok {
			return nil
		}
		cls := "icon"
		if len(class) > 0 {
			cls += " " + strings.Join(class, " ")
		}
		_, err := io.WriteString(w, `<svg class="`+templ.EscapeString(cls)+`" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">`+paths+`</svg>`)
		return err
	})
}

// HasIcon reports whether an icon exists.
func HasIcon(name string) bool {
	_, ok := iconPaths[name]
	return ok
}

// scriptIcons are cloned by app.js from <template id="icon-…"> elements:
// toasts, banners and command palette entries use only these.
var scriptIcons = []string{
	"activity", "arrow-right", "badge-check", "bell", "bot", "boxes", "circle-check", "circle-x", "cloud", "cloud-cog",
	"file-code", "file-text", "info", "key-round", "layout-dashboard", "list-checks", "monitor", "moon", "network",
	"package", "play", "plug", "plus", "refresh-cw", "rotate-ccw", "scroll-text", "search", "server", "settings",
	"shield-check", "sparkles", "square", "square-terminal", "stethoscope", "sun", "terminal", "triangle-alert", "trash",
	"wifi-off", "x", "zap", "rocket", "radar", "sliders-horizontal", "download", "database", "workflow", "git-branch",
}

// ScriptIcon reports whether app.js can render an icon.
func ScriptIcon(name string) bool {
	for _, n := range scriptIcons {
		if n == name {
			return true
		}
	}
	return false
}

// NavItem is one sidebar link.
type NavItem struct {
	ID, Label, Href, Icon string
	// Count names a live counter shown next to the label (see NavCounts).
	Count string
}

// NavGroup is a titled group of sidebar links.
type NavGroup struct {
	Title string
	Items []NavItem
}

// Nav is the dashboard's information architecture.
var Nav = []NavGroup{
	{Items: []NavItem{
		{ID: "overview", Label: "Overview", Href: "/", Icon: "layout-dashboard"},
		{ID: "labs", Label: "Labs", Href: "/labs", Icon: "boxes"},
	}},
	{Title: "AIOps", Items: []NavItem{
		{ID: "problems", Label: "Problems", Href: "/problems", Icon: "triangle-alert", Count: "problems"},
		{ID: "approvals", Label: "Approvals", Href: "/approvals", Icon: "shield-check", Count: "approvals"},
		{ID: "ask", Label: "Ask AI", Href: "/ask", Icon: "sparkles"},
		{ID: "audit", Label: "Audit log", Href: "/audit", Icon: "scroll-text"},
	}},
	{Title: "Platform", Items: []NavItem{
		{ID: "cloudrun", Label: "Cloud Run", Href: "/cloudrun", Icon: "cloud"},
		{ID: "gcp", Label: "GCP emulators", Href: "/gcp", Icon: "cloud-cog"},
		{ID: "iac", Label: "Infrastructure as code", Href: "/iac", Icon: "file-code"},
		{ID: "catalog", Label: "Catalog", Href: "/catalog", Icon: "package"},
	}},
	{Title: "Integrations", Items: []NavItem{
		{ID: "ai", Label: "AI providers", Href: "/settings/ai", Icon: "bot"},
		{ID: "notify", Label: "Notifications", Href: "/settings/notifications", Icon: "bell"},
		{ID: "clusters", Label: "Clusters", Href: "/settings/clusters", Icon: "network"},
		{ID: "git", Label: "Git", Href: "/settings/git", Icon: "git-branch"},
		{ID: "mcp", Label: "MCP", Href: "/mcp", Icon: "plug"},
	}},
	{Title: "System", Items: []NavItem{
		{ID: "jobs", Label: "Jobs", Href: "/jobs", Icon: "list-checks", Count: "jobs"},
		{ID: "console", Label: "Console", Href: "/console", Icon: "square-terminal"},
		{ID: "doctor", Label: "Doctor", Href: "/doctor", Icon: "stethoscope"},
		{ID: "certificates", Label: "Certificates", Href: "/certificates", Icon: "badge-check"},
		{ID: "server", Label: "Server", Href: "/server", Icon: "server"},
		{ID: "config", Label: "Configuration", Href: "/settings/config", Icon: "sliders-horizontal"},
	}},
}

func countFor(c NavCounts, name string) int {
	switch name {
	case "problems":
		return c.Problems
	case "approvals":
		return c.Approvals
	case "jobs":
		return c.Jobs
	case "critical":
		return c.Critical
	}
	return 0
}

func countClass(name string, c NavCounts) string {
	switch {
	case name == "problems" && c.Critical > 0:
		return "sb-count bad"
	case name == "problems":
		return "sb-count warn"
	case name == "approvals":
		return "sb-count ai"
	case name == "jobs":
		return "sb-count ok"
	}
	return "sb-count"
}

func countText(n int) string {
	if n <= 0 {
		return ""
	}
	return itoa(n)
}

// currentPage marks the navigation link to the page being shown.
func currentPage(active bool) templ.Attributes {
	if active {
		return templ.Attributes{"aria-current": "page"}
	}
	return nil
}
