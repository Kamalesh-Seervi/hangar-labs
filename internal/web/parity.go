package web

import "strings"

// CLIFeature is where a CLI command lives in the dashboard.
type CLIFeature struct {
	// Page is where the feature is: a page path whose only placeholder
	// may be {lab}, the lab the dashboard is working on.
	Page string
	// Routes are the requests behind the feature, as "METHOD /path" with
	// {placeholders} for the objects the command works on.
	Routes []string
	// Exempt says why the command has no page; such commands may still
	// run in the console.
	Exempt string
}

// LabScoped reports whether the feature's page belongs to one lab.
func (f CLIFeature) LabScoped() bool { return strings.Contains(f.Page, "{lab}") }

// PageFor is the feature's page for a lab; lab-scoped features fall back
// to the labs list when there is no lab.
func (f CLIFeature) PageFor(lab string) string {
	if !f.LabScoped() {
		return f.Page
	}
	if lab == "" {
		return "/labs"
	}
	return strings.ReplaceAll(f.Page, "{lab}", lab)
}

// CLIParity maps every runnable CLI command to its dashboard feature. The
// CLI's tests fail when a command is missing here, and this package's
// tests fail when a page or route here isn't served.
var CLIParity = map[string]CLIFeature{
	// Labs
	"init":         {Page: "/labs/new", Routes: []string{"POST /labs/new/preview", "POST /labs/new"}},
	"plan":         {Page: "/labs/{lab}", Routes: []string{"POST /labs/{lab}/plan"}},
	"up":           {Page: "/labs/{lab}", Routes: []string{"POST /labs/{lab}/up"}},
	"down":         {Page: "/labs/{lab}", Routes: []string{"POST /labs/{lab}/down"}},
	"resume":       {Page: "/labs/{lab}", Routes: []string{"POST /labs/{lab}/resume"}},
	"destroy":      {Page: "/labs/{lab}", Routes: []string{"GET /labs/{lab}/destroy", "POST /labs/{lab}/destroy"}},
	"status":       {Page: "/labs/{lab}", Routes: []string{"GET /api/v1/labs/{lab}"}},
	"ls":           {Page: "/labs", Routes: []string{"GET /api/v1/labs"}},
	"open":         {Page: "/labs/{lab}/endpoints"},
	"creds":        {Page: "/labs/{lab}/endpoints", Routes: []string{"GET /labs/{lab}/creds/{module}/{endpoint}"}},
	"profile list": {Page: "/labs/new"},
	"module list":  {Page: "/catalog"},
	"module info":  {Page: "/catalog", Routes: []string{"GET /catalog/{module}"}},

	// AIOps
	"problems":       {Page: "/problems", Routes: []string{"POST /problems/scan", "GET /api/v1/problems"}},
	"problems show":  {Page: "/problems", Routes: []string{"GET /problems/{problem}", "GET /problems/{problem}/postmortem"}},
	"problems close": {Page: "/problems", Routes: []string{"POST /problems/{problem}/close"}},
	"investigate":    {Page: "/problems", Routes: []string{"GET /problems/{problem}/investigate", "POST /problems/{problem}/investigate"}},
	"ask":            {Page: "/ask", Routes: []string{"POST /ask", "GET /ask/{conversation}", "GET /events/chat/{job}"}},
	"approvals":      {Page: "/approvals"},
	"approve":        {Page: "/approvals", Routes: []string{"POST /approvals/{approval}/approve"}},
	"deny":           {Page: "/approvals", Routes: []string{"POST /approvals/{approval}/deny"}},
	"audit":          {Page: "/audit"},

	// Platform
	"cloudrun list":   {Page: "/cloudrun"},
	"cloudrun url":    {Page: "/cloudrun"},
	"cloudrun deploy": {Page: "/cloudrun", Routes: []string{"GET /cloudrun/deploy", "POST /cloudrun/deploy"}},
	"cloudrun delete": {Page: "/cloudrun", Routes: []string{"POST /cloudrun/{namespace}/{service}/delete"}},
	"gcp env":         {Page: "/gcp"},
	"gcp forward":     {Page: "/gcp", Routes: []string{"POST /gcp/forward/start", "POST /gcp/forward/stop"}},
	"iac init":        {Page: "/iac", Routes: []string{"POST /iac/init"}},
	"iac plan":        {Page: "/iac", Routes: []string{"POST /iac/plan"}},

	// Integrations
	"ai list":           {Page: "/settings/ai"},
	"ai add":            {Page: "/settings/ai", Routes: []string{"GET /settings/ai/new", "GET /settings/ai/{provider}/edit", "POST /settings/ai"}},
	"ai login":          {Page: "/settings/ai", Routes: []string{"GET /settings/ai/{provider}/login", "POST /settings/ai/{provider}/login"}},
	"ai default":        {Page: "/settings/ai", Routes: []string{"POST /settings/ai/{provider}/default", "POST /settings/ai/{provider}/model"}},
	"ai models":         {Page: "/settings/ai", Routes: []string{"GET /settings/ai/{provider}/models"}},
	"ai test":           {Page: "/settings/ai", Routes: []string{"POST /settings/ai/{provider}/test"}},
	"ai remove":         {Page: "/settings/ai", Routes: []string{"POST /settings/ai/{provider}/remove"}},
	"notify list":       {Page: "/settings/notifications"},
	"notify add":        {Page: "/settings/notifications", Routes: []string{"GET /settings/notifications/new", "GET /settings/notifications/{channel}/edit", "POST /settings/notifications"}},
	"notify login":      {Page: "/settings/notifications", Routes: []string{"GET /settings/notifications/{channel}/login", "POST /settings/notifications/{channel}/login"}},
	"notify test":       {Page: "/settings/notifications", Routes: []string{"POST /settings/notifications/{channel}/test"}},
	"notify remove":     {Page: "/settings/notifications", Routes: []string{"POST /settings/notifications/{channel}/remove"}},
	"git list":          {Page: "/settings/git"},
	"git login":         {Page: "/settings/git", Routes: []string{"GET /settings/git/new", "POST /settings/git"}},
	"git test":          {Page: "/settings/git", Routes: []string{"POST /settings/git/{host}/test"}},
	"git remove":        {Page: "/settings/git", Routes: []string{"POST /settings/git/{host}/remove"}},
	"targets":           {Page: "/settings/clusters"},
	"attach":            {Page: "/settings/clusters", Routes: []string{"GET /settings/clusters/new", "POST /settings/clusters", "POST /settings/clusters/{target}/policy"}},
	"detach":            {Page: "/settings/clusters", Routes: []string{"POST /settings/clusters/{target}/detach"}},
	"mcp config":        {Page: "/mcp?tab=clients", Routes: []string{"POST /mcp/clients/{client}/write"}},
	"mcp server list":   {Page: "/mcp"},
	"mcp server add":    {Page: "/mcp", Routes: []string{"GET /mcp/servers/new", "GET /mcp/servers/{server}/edit", "POST /mcp/servers", "POST /mcp/servers/{server}/enable", "POST /mcp/servers/{server}/disable"}},
	"mcp server login":  {Page: "/mcp", Routes: []string{"GET /mcp/servers/{server}/login", "POST /mcp/servers/{server}/login"}},
	"mcp server test":   {Page: "/mcp", Routes: []string{"POST /mcp/servers/{server}/test"}},
	"mcp server tools":  {Page: "/mcp?tab=tools", Routes: []string{"GET /mcp/servers/{server}/tools"}},
	"mcp server remove": {Page: "/mcp", Routes: []string{"POST /mcp/servers/{server}/remove"}},

	// System
	"jobs list":        {Page: "/jobs"},
	"jobs logs":        {Page: "/jobs", Routes: []string{"GET /jobs/{job}", "GET /events/jobs/{job}", "GET /api/v1/jobs/{job}"}},
	"jobs cancel":      {Page: "/jobs", Routes: []string{"POST /jobs/{job}/cancel"}},
	"jobs prune":       {Page: "/jobs", Routes: []string{"POST /jobs/prune"}},
	"doctor":           {Page: "/doctor"},
	"trust":            {Page: "/certificates", Routes: []string{"POST /certificates/trust", "POST /certificates/untrust"}},
	"config view":      {Page: "/settings/config"},
	"config paths":     {Page: "/settings/config"},
	"config validate":  {Page: "/settings/config", Routes: []string{"POST /settings/config/validate"}},
	"daemon status":    {Page: "/server"},
	"daemon logs":      {Page: "/server", Routes: []string{"GET /server/logs"}},
	"daemon install":   {Page: "/server", Routes: []string{"POST /server/install"}},
	"daemon uninstall": {Page: "/server", Routes: []string{"POST /server/uninstall"}},
	"daemon start":     {Page: "/server", Routes: []string{"POST /server/start"}},
	"daemon stop":      {Page: "/server", Routes: []string{"POST /server/stop"}},
	"version":          {Page: "/about"},

	// No page of their own
	"ui":                    {Exempt: "starts this dashboard"},
	"daemon run":            {Exempt: "is the background service that serves this dashboard"},
	"mcp":                   {Exempt: "speaks MCP over stdio to an editor or agent; the MCP page writes their configs"},
	"help":                  {Exempt: "prints CLI help; the console completes every command and flag"},
	"completion bash":       {Exempt: "prints a shell completion script"},
	"completion fish":       {Exempt: "prints a shell completion script"},
	"completion powershell": {Exempt: "prints a shell completion script"},
	"completion zsh":        {Exempt: "prints a shell completion script"},
}
