// Package views renders hangar's web UI with templ components.
package views

//go:generate go tool templ generate -path .

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// Page carries what every page needs: the shell around the content.
type Page struct {
	Title   string
	Active  string // navigation item ID
	Version string
	// Asset maps a static file name to its content-hashed URL.
	Asset  func(string) string
	Crumbs []Crumb
	Counts NavCounts
	Ctx    ContextView
	Server ServerBadge
	// Banners are shown above the content (config errors and the like).
	Banners []Banner
	// Wide lets the content use the full width (console, editors).
	Wide bool
	// Path is the current request URI, to come back after switching labs.
	Path string
}

// Crumb is one breadcrumb.
type Crumb struct{ Label, Href string }

// NavCounts are the live numbers in the sidebar and top bar.
type NavCounts struct {
	Problems  int // active problems
	Critical  int // active critical problems
	Approvals int // pending approvals
	Jobs      int // running jobs
}

// ContextView is the lab (or attached cluster) the dashboard works on.
type ContextView struct {
	Current string // lab name; empty when there is none
	Status  string
	Labs    []ContextOption
	Targets []ContextOption
}

// ContextOption is one entry of the context switcher.
type ContextOption struct {
	Name   string
	Status string
}

// ServerBadge describes the running server in the sidebar footer.
type ServerBadge struct {
	Mode string // terminal or service
	PID  int
}

// Banner is a notice above the content.
type Banner struct {
	Level, Title, Text string
}

// htmxConfig keeps htmx compatible with the strict Content Security Policy:
// no eval, no inline scripts, no injected indicator styles.
const htmxConfig = `{"includeIndicatorStyles":false,"allowEval":false,"allowScriptTags":false,"historyCacheSize":0}`

// Level maps a status word to a color level: ok, warn, bad, info, ai or ""
// (neutral).
func Level(s string) string {
	switch strings.ToLower(s) {
	case "ready", "installed", "succeeded", "ok", "running", "resolved", "applied", "approved", "forwarding", "connected",
		"healthy", "synced", "pass", "trusted", "active", "done", "sent", "high", "yes", "enabled", "read-only":
		return "ok"
	case "failed", "degraded", "fail", "interrupted", "critical", "error", "denied", "missing", "unavailable", "low", "no":
		return "bad"
	case "creating", "pending", "skipped", "warn", "warning", "destroying", "stopped", "canceled", "expired", "starting",
		"partial", "medium", "idle", "not installed", "disabled", "approval":
		return "warn"
	case "open", "info", "upgrade", "install":
		return "info"
	case "analyzing", "rca-ready", "ai":
		return "ai"
	case "closed", "unknown", "", "-", "–", "keep", "unchanged":
		return ""
	default:
		return "info"
	}
}

func lampClass(s string) string { return joinClass("lamp", Level(s)) }

func badgeClass(s string) string { return joinClass("badge", Level(s)) }

func joinClass(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

func itoa(n int) string { return strconv.Itoa(n) }

func i64(n int64) string { return strconv.FormatInt(n, 10) }

func joinOr(list []string, def string) string {
	if len(list) == 0 {
		return def
	}
	return strings.Join(list, ", ")
}

// ShortID abbreviates a ULID to its last eight characters.
func ShortID(id string) string {
	if len(id) > 8 {
		return id[len(id)-8:]
	}
	return id
}

// iso formats a time for <time datetime>; app.js renders it relatively.
func iso(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// Ago is a relative time, the server-side fallback for <time data-rel>.
func Ago(t time.Time) string {
	if t.IsZero() {
		return "–"
	}
	d := time.Since(t)
	future := d < 0
	if future {
		d = -d
	}
	var v string
	switch {
	case d < time.Minute:
		v = strconv.Itoa(int(d.Seconds())) + "s"
	case d < time.Hour:
		v = strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		v = strconv.Itoa(int(d.Hours())) + "h"
	default:
		v = strconv.Itoa(int(d.Hours()/24)) + "d"
	}
	if future {
		return "in " + v
	}
	return v + " ago"
}

// Bytes formats a byte count with binary units.
func Bytes(n int64) string {
	const unit = 1024
	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return strconv.FormatFloat(float64(n)/float64(div), 'f', 1, 64) + " " + "KMGTPE"[exp:exp+1] + "iB"
}

// CPU formats millicores as cores.
func CPU(milli int64) string {
	return strconv.FormatFloat(float64(milli)/1000, 'f', 1, 64)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func pct(n int) string { return strconv.Itoa(n) + "%" }

// jsonVals renders hx-vals.
func jsonVals(kv ...string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	b, _ := json.Marshal(m)
	return string(b)
}
