// Package config loads and validates hangar's global, user-level configuration
// (~/.config/hangar/config.yaml). Lab blueprints (hangar.yaml) live in package
// blueprint.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/githost"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/telemetry"
)

// DefaultUIAddress is where the dashboard listens ("HANG" on a phone keypad).
const DefaultUIAddress = "127.0.0.1:4264"

// Config is the global configuration.
type Config struct {
	Log     LogConfig               `json:"log"`
	UI      UIConfig                `json:"ui"`
	AI      AIConfig                `json:"ai,omitzero"`
	Targets map[string]TargetConfig `json:"targets,omitempty"`
	Notify  NotifyConfig            `json:"notify,omitzero"`
	MCP     MCPConfig               `json:"mcp,omitzero"`
	Git     GitConfig               `json:"git,omitzero"`
}

// GitConfig holds the GitHub hosts hangar reads repositories from: github.com
// and GitHub Enterprise Server.
type GitConfig struct {
	// Hosts maps a host name ("github.com", "github.example.com") to its
	// settings.
	Hosts map[string]GitHostConfig `json:"hosts,omitempty"`
}

// GitHostConfig configures one GitHub host.
type GitHostConfig struct {
	// TokenRef points at an access token: "keychain:<name>" or "env:<VAR>".
	// Without one, hangar uses the GitHub CLI's login for the host
	// (gh auth token), if there is one.
	TokenRef string `json:"tokenRef,omitempty"`
	// APIURL overrides the REST API base (https://api.github.com for
	// github.com, https://<host>/api/v3 for GitHub Enterprise Server).
	APIURL string `json:"apiURL,omitempty"`
}

// NotifyConfig sends problem notifications to chat tools and the desktop.
type NotifyConfig struct {
	Channels map[string]ChannelConfig `json:"channels,omitempty"`
}

// ChannelType selects how a notification is delivered.
type ChannelType string

// Notification channel types.
const (
	ChannelSlack      ChannelType = "slack"
	ChannelTeams      ChannelType = "teams"
	ChannelGoogleChat ChannelType = "googlechat"
	ChannelDiscord    ChannelType = "discord"
	ChannelWebhook    ChannelType = "webhook"
	ChannelDesktop    ChannelType = "desktop"
)

// ChannelTypes lists every channel type.
var ChannelTypes = []ChannelType{ChannelSlack, ChannelTeams, ChannelGoogleChat, ChannelDiscord, ChannelWebhook, ChannelDesktop}

// Notification events.
const (
	EventOpened    = "opened"    // a problem opened or came back
	EventEscalated = "escalated" // an open problem became more severe
	EventResolved  = "resolved"  // a problem's findings went away
	EventRCA       = "rca"       // an AI root-cause analysis finished
	EventApproval  = "approval"  // a fix waits for approval
)

// Events lists every notification event.
var Events = []string{EventOpened, EventEscalated, EventResolved, EventRCA, EventApproval}

// ChannelConfig is one notification destination.
type ChannelConfig struct {
	Type ChannelType `json:"type"`
	// URLRef points at the webhook URL ("keychain:<name>" or "env:<VAR>"):
	// a webhook URL is a credential, so it is never stored here.
	URLRef string `json:"urlRef,omitempty"`
	// Events selects what is sent (default: every event).
	Events []string `json:"events,omitempty"`
	// MinSeverity drops less severe problems: info, warning (default) or
	// critical.
	MinSeverity string `json:"minSeverity,omitempty"`
	// Targets limits the channel to some labs and clusters, by name
	// (default: all).
	Targets []string `json:"targets,omitempty"`
}

// LogConfig configures logging.
type LogConfig struct {
	Level  string `json:"level,omitempty"`
	Format string `json:"format,omitempty"`
}

// UIConfig configures the dashboard.
type UIConfig struct {
	// Address is the host:port to listen on. Only loopback addresses are allowed.
	Address string `json:"address,omitempty"`
	// OpenBrowser opens the dashboard when `hangar ui` starts (default true).
	OpenBrowser *bool `json:"openBrowser,omitempty"`
}

// AIConfig configures model providers.
type AIConfig struct {
	Default   string                    `json:"default,omitempty"`
	Providers map[string]ProviderConfig `json:"providers,omitempty"`
}

// ProviderType selects an LLM provider implementation.
type ProviderType string

// Supported provider types.
const (
	ProviderOpenAICompatible ProviderType = "openai-compatible"
	ProviderAnthropic        ProviderType = "anthropic"
	ProviderGemini           ProviderType = "gemini"
	ProviderOllama           ProviderType = "ollama"
	ProviderCopilot          ProviderType = "copilot"
)

// ProviderTypes lists every supported provider type.
var ProviderTypes = []ProviderType{ProviderOpenAICompatible, ProviderAnthropic, ProviderGemini, ProviderOllama, ProviderCopilot}

// ProviderConfig configures one named model provider.
type ProviderConfig struct {
	Type    ProviderType `json:"type"`
	BaseURL string       `json:"baseURL,omitempty"`
	Model   string       `json:"model,omitempty"`
	// APIKeyRef points at a secret: "keychain:<name>" or "env:<VAR>". Keys are
	// never stored in this file.
	APIKeyRef string        `json:"apiKeyRef,omitempty"`
	Vertex    *VertexConfig `json:"vertex,omitempty"`
}

// VertexConfig selects Vertex AI (authenticated with gcloud ADC) instead of the Gemini API.
type VertexConfig struct {
	Project  string `json:"project"`
	Location string `json:"location"`
}

// DataPolicy controls which providers may see data from a target.
type DataPolicy string

// Data policies, from most to least restrictive.
const (
	DataPolicyLocalOnly     DataPolicy = "local-only"
	DataPolicyRedactedCloud DataPolicy = "redacted-cloud"
	DataPolicyCloud         DataPolicy = "cloud"
)

// TargetConfig describes an attached (read-only) cluster.
type TargetConfig struct {
	Context    string     `json:"context"`
	Kubeconfig string     `json:"kubeconfig,omitempty"`
	DataPolicy DataPolicy `json:"dataPolicy,omitempty"`
}

// MCPConfig lists external MCP servers whose tools hangar's AI agent may use.
type MCPConfig struct {
	Servers map[string]MCPServerConfig `json:"servers,omitempty"`
}

// MCPServerConfig is one external MCP server, reached over stdio (Command)
// or Streamable HTTP (URL): exactly one of the two is set.
type MCPServerConfig struct {
	// Command starts a stdio server. It runs directly, never through a shell.
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	// Env is added to hangar's environment for the command. Values are
	// literals or secret references ("keychain:<name>", "env:<VAR>").
	Env map[string]string `json:"env,omitempty"`
	// Dir is the command's working directory (an absolute path).
	Dir string `json:"dir,omitempty"`
	// URL is a Streamable HTTP endpoint.
	URL string `json:"url,omitempty"`
	// Headers are sent with every request to URL. Values are literals or
	// secret references.
	Headers  map[string]string `json:"headers,omitempty"`
	Disabled bool              `json:"disabled,omitempty"`
	// Targets are the labs and attached clusters that may use the server, by
	// name, or "*" for all. Empty means every lab and no attached cluster.
	Targets []string `json:"targets,omitempty"`
	// Local marks a stdio server that keeps data on this machine; only local
	// servers may be used with local-only targets.
	Local bool           `json:"local,omitempty"`
	Tools MCPToolsConfig `json:"tools,omitzero"`
	// Timeout bounds connecting and each tool call: a Go duration up to
	// 10m (default 30s).
	Timeout string `json:"timeout,omitempty"`
}

// MCPToolsConfig filters and classifies a server's tools with path.Match
// patterns on the server's tool names.
type MCPToolsConfig struct {
	// Allow lists the tools the agent may use (default: all).
	Allow []string `json:"allow,omitempty"`
	// Deny removes tools, even allowed ones.
	Deny []string `json:"deny,omitempty"`
	// ReadOnly marks tools as read-only, so they run without approval, in
	// addition to those the server annotates as read-only.
	ReadOnly []string `json:"readOnly,omitempty"`
}

// MCP transports.
const (
	MCPTransportStdio = "stdio"
	MCPTransportHTTP  = "http"
)

// Limits for external MCP servers.
const (
	DefaultMCPTimeout = 30 * time.Second
	MaxMCPTimeout     = 10 * time.Minute
)

// Transport reports how hangar reaches the server: "stdio" or "http".
func (s MCPServerConfig) Transport() string {
	if s.URL != "" {
		return MCPTransportHTTP
	}
	return MCPTransportStdio
}

// CallTimeout is the server's timeout, or the default when unset.
func (s MCPServerConfig) CallTimeout() time.Duration {
	if d, err := time.ParseDuration(s.Timeout); err == nil && d > 0 {
		return min(d, MaxMCPTimeout)
	}
	return DefaultMCPTimeout
}

// IsSecretRef reports whether v is a secret reference ("keychain:..." or
// "env:...") rather than a literal value.
func IsSecretRef(v string) bool {
	return strings.HasPrefix(v, "keychain:") || strings.HasPrefix(v, "env:")
}

// Default returns the built-in configuration.
func Default() Config {
	return Config{
		Log: LogConfig{Level: "warn", Format: string(telemetry.LogFormatText)},
		UI:  UIConfig{Address: DefaultUIAddress},
	}
}

// ShouldOpenBrowser reports whether `hangar ui` should open a browser.
func (u UIConfig) ShouldOpenBrowser() bool { return u.OpenBrowser == nil || *u.OpenBrowser }

const configHint = "fix the file, or move it aside to fall back to defaults"

// Load reads path on top of the defaults, applies HANGAR_* environment
// overrides and validates the result. A missing file is fine unless mustExist
// is set (the user passed --config explicitly).
func Load(path string, mustExist bool, getenv func(string) string) (Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // reading the user's own config file
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		if mustExist {
			return Config{}, errdefs.Newf(errdefs.KindInvalidArgument, "config file %s does not exist", path)
		}
		data = nil
	default:
		return Config{}, fmt.Errorf("reading %s: %w", path, err)
	}
	cfg, err := Parse(data, getenv)
	if err != nil {
		return Config{}, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "%s: %w", path, err), configHint)
	}
	return cfg, nil
}

// Parse reads a configuration file's content on top of the defaults,
// applies HANGAR_* environment overrides and validates the result. Empty
// data yields the defaults.
func Parse(data []byte, getenv func(string) string) (Config, error) {
	cfg := Default()
	if err := yaml.UnmarshalStrict(data, &cfg); err != nil {
		return Config{}, errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("parsing: %w", err))
	}
	if getenv != nil {
		cfg.applyEnv(getenv)
	}
	cfg.normalize()
	if err := cfg.Validate(); err != nil {
		return Config{}, errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("invalid configuration:\n%w", err))
	}
	return cfg, nil
}

// fileHeader starts every configuration file hangar writes.
const fileHeader = "# hangar global configuration. Secrets are referenced, never stored here.\n"

// Marshal renders cfg as a configuration file.
func Marshal(cfg Config) ([]byte, error) {
	if err := cfg.Validate(); err != nil {
		return nil, errdefs.Wrap(errdefs.KindInvalidArgument, err)
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return append([]byte(fileHeader), out...), nil
}

// Save writes cfg to path atomically with owner-only permissions.
func Save(path string, cfg Config) error {
	out, err := Marshal(cfg)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, out, 0o600)
}

func (c *Config) applyEnv(getenv func(string) string) {
	set := func(env string, dst *string) {
		if v := strings.TrimSpace(getenv(env)); v != "" {
			*dst = v
		}
	}
	set("HANGAR_LOG_LEVEL", &c.Log.Level)
	set("HANGAR_LOG_FORMAT", &c.Log.Format)
	set("HANGAR_UI_ADDRESS", &c.UI.Address)
	set("HANGAR_AI_DEFAULT", &c.AI.Default)
}

func (c *Config) normalize() {
	for name, t := range c.Targets {
		if t.DataPolicy == "" {
			t.DataPolicy = DataPolicyLocalOnly
			c.Targets[name] = t
		}
	}
}

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidName reports whether s is a valid provider, target or lab name
// (a lowercase RFC 1123 label).
func ValidName(s string) bool { return nameRE.MatchString(s) }

// Validate reports every problem at once, so users can fix them in one pass.
func (c Config) Validate() error {
	var errs []error
	addf := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if _, err := telemetry.ParseLevel(c.Log.Level); err != nil {
		addf("log.level: %w", err)
	}
	if _, err := telemetry.ParseLogFormat(c.Log.Format); err != nil {
		addf("log.format: %w", err)
	}
	if err := ValidateLoopbackAddress(c.UI.Address); err != nil {
		addf("ui.address: %w", err)
	}
	for _, name := range sortedKeys(c.AI.Providers) {
		p := c.AI.Providers[name]
		field := "ai.providers." + name
		if !ValidName(name) {
			addf("%s: name must be a lowercase RFC 1123 label", field)
		}
		if !slices.Contains(ProviderTypes, p.Type) {
			addf("%s.type: %q is not one of %v", field, p.Type, ProviderTypes)
		}
		if p.BaseURL != "" {
			if u, err := url.Parse(p.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				addf("%s.baseURL: %q must be an absolute http(s) URL", field, p.BaseURL)
			}
		}
		if _, _, err := ParseSecretRef(p.APIKeyRef); err != nil {
			addf("%s.apiKeyRef: %w", field, err)
		}
		if p.Vertex != nil && (p.Vertex.Project == "" || p.Vertex.Location == "") {
			addf("%s.vertex: project and location are required", field)
		}
		if p.Vertex != nil && p.Type != ProviderGemini {
			addf("%s.vertex: only valid for type %q", field, ProviderGemini)
		}
	}
	if c.AI.Default != "" {
		if _, ok := c.AI.Providers[c.AI.Default]; !ok {
			addf("ai.default: provider %q is not defined under ai.providers", c.AI.Default)
		}
	}
	for _, name := range sortedKeys(c.Targets) {
		t := c.Targets[name]
		field := "targets." + name
		if !ValidName(name) {
			addf("%s: name must be a lowercase RFC 1123 label", field)
		}
		if t.Context == "" {
			addf("%s.context: required", field)
		}
		switch t.DataPolicy {
		case DataPolicyLocalOnly, DataPolicyRedactedCloud, DataPolicyCloud, "":
		default:
			addf("%s.dataPolicy: %q must be local-only, redacted-cloud or cloud", field, t.DataPolicy)
		}
	}
	for _, name := range sortedKeys(c.Notify.Channels) {
		ch := c.Notify.Channels[name]
		field := "notify.channels." + name
		if !ValidName(name) {
			addf("%s: name must be a lowercase RFC 1123 label", field)
		}
		if !slices.Contains(ChannelTypes, ch.Type) {
			addf("%s.type: %q is not one of %v", field, ch.Type, ChannelTypes)
		}
		if _, _, err := ParseSecretRef(ch.URLRef); err != nil {
			addf("%s.urlRef: %w", field, err)
		}
		if ch.URLRef == "" && ch.Type != ChannelDesktop && slices.Contains(ChannelTypes, ch.Type) {
			addf("%s.urlRef: required for %s channels", field, ch.Type)
		}
		for _, e := range ch.Events {
			if !slices.Contains(Events, e) {
				addf("%s.events: %q is not one of %v", field, e, Events)
			}
		}
		switch ch.MinSeverity {
		case "", "info", "warning", "critical":
		default:
			addf("%s.minSeverity: %q must be info, warning or critical", field, ch.MinSeverity)
		}
	}
	for _, name := range sortedKeys(c.MCP.Servers) {
		validateMCPServer("mcp.servers."+name, name, c.MCP.Servers[name], addf)
	}
	for _, host := range sortedKeys(c.Git.Hosts) {
		h := c.Git.Hosts[host]
		field := "git.hosts." + host
		if !githost.ValidHost(host) {
			addf("%s: must be a lowercase host name such as github.com or github.example.com", field)
		}
		if _, _, err := ParseSecretRef(h.TokenRef); err != nil {
			addf("%s.tokenRef: %w", field, err)
		}
		if h.APIURL != "" {
			u, err := url.Parse(h.APIURL)
			switch {
			case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
				addf("%s.apiURL: %q must be an absolute https URL", field, h.APIURL)
			case u.Scheme == "http" && !isLoopbackHost(u.Hostname()):
				addf("%s.apiURL: %q must use https (plain http is only accepted on loopback)", field, h.APIURL)
			}
		}
	}
	return errors.Join(errs...)
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// reservedHeaders are set by the MCP transport itself.
var reservedHeaders = []string{"accept", "connection", "content-length", "content-type", "host", "last-event-id", "mcp-protocol-version", "mcp-session-id", "transfer-encoding"}

func validateMCPServer(field, name string, s MCPServerConfig, addf func(string, ...any)) {
	if !ValidName(name) {
		addf("%s: name must be a lowercase RFC 1123 label", field)
	}
	switch {
	case s.Command == "" && s.URL == "":
		addf("%s: set command (a stdio server) or url (a Streamable HTTP server)", field)
	case s.Command != "" && s.URL != "":
		addf("%s: command and url are mutually exclusive", field)
	}
	if s.Command != "" && strings.ContainsAny(s.Command, " \t\r\n") && !filepath.IsAbs(s.Command) {
		addf("%s.command: %q runs without a shell: put its arguments in args", field, s.Command)
	}
	if s.URL != "" {
		// The URL is not echoed: it may carry credentials.
		if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			addf("%s.url: must be an absolute http(s) URL", field)
		}
	}
	if s.Command == "" {
		if len(s.Args) > 0 {
			addf("%s.args: only valid with command", field)
		}
		if len(s.Env) > 0 {
			addf("%s.env: only valid with command", field)
		}
		if s.Dir != "" {
			addf("%s.dir: only valid with command", field)
		}
		if s.Local {
			addf("%s.local: only stdio servers (command) can be local", field)
		}
	}
	if s.URL == "" && len(s.Headers) > 0 {
		addf("%s.headers: only valid with url", field)
	}
	if s.Dir != "" && !filepath.IsAbs(s.Dir) {
		addf("%s.dir: %q must be an absolute path", field, s.Dir)
	}
	checkValue := func(f, v string) {
		if !IsSecretRef(v) {
			return
		}
		if _, _, err := ParseSecretRef(v); err != nil {
			addf("%s: %w", f, err)
		}
	}
	for _, k := range sortedKeys(s.Env) {
		if k == "" || strings.ContainsAny(k, "=\x00") {
			addf("%s.env: %q is not a valid variable name", field, k)
		}
		if strings.ContainsRune(s.Env[k], 0) {
			addf("%s.env.%s: values cannot contain NUL", field, k)
		}
		checkValue(field+".env."+k, s.Env[k])
	}
	for _, k := range sortedKeys(s.Headers) {
		switch {
		case !validHeaderName(k):
			addf("%s.headers: %q is not a valid header name", field, k)
		case slices.Contains(reservedHeaders, strings.ToLower(k)):
			addf("%s.headers: %s is set by hangar", field, k)
		}
		if strings.ContainsAny(s.Headers[k], "\r\n\x00") {
			addf("%s.headers.%s: values must be a single line", field, k)
		}
		checkValue(field+".headers."+k, s.Headers[k])
	}
	for _, list := range []struct {
		name  string
		globs []string
	}{{"allow", s.Tools.Allow}, {"deny", s.Tools.Deny}, {"readOnly", s.Tools.ReadOnly}} {
		for _, g := range list.globs {
			if g == "" {
				addf("%s.tools.%s: empty pattern", field, list.name)
			} else if _, err := path.Match(g, ""); err != nil {
				addf("%s.tools.%s: %q: %w", field, list.name, g, err)
			}
		}
	}
	for _, t := range s.Targets {
		if t != "*" && !ValidName(t) {
			addf("%s.targets: %q must be a lab or attached cluster name, or \"*\"", field, t)
		}
	}
	if s.Timeout != "" {
		if d, err := time.ParseDuration(s.Timeout); err != nil || d <= 0 || d > MaxMCPTimeout {
			addf("%s.timeout: %q must be a duration up to %s, such as 30s", field, s.Timeout, MaxMCPTimeout)
		}
	}
}

// validHeaderName reports whether s is an HTTP header field name (an
// RFC 9110 token).
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r >= 0x7f || strings.ContainsRune(`"(),/:;<=>?@[\]{}`, r) {
			return false
		}
	}
	return true
}

// ValidateLoopbackAddress accepts host:port where host is a loopback address.
func ValidateLoopbackAddress(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q: %w", addr, err)
	}
	if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
		return fmt.Errorf("%q: invalid port", addr)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%q is not a loopback address; remote access is not supported yet", host)
	}
	return nil
}

// ParseSecretRef splits "keychain:<name>" or "env:<VAR>". An empty ref is valid
// and means "no secret".
func ParseSecretRef(ref string) (scheme, name string, err error) {
	if ref == "" {
		return "", "", nil
	}
	scheme, name, ok := strings.Cut(ref, ":")
	if !ok || name == "" || (scheme != "keychain" && scheme != "env") {
		return "", "", fmt.Errorf("%q must be keychain:<name> or env:<VAR>", ref)
	}
	return scheme, name, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
