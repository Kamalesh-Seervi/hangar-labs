package mcphub

import (
	"context"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// Endpoint is how to reach a server, with secret references resolved.
type Endpoint struct {
	Server string
	Config config.MCPServerConfig
	// Env and Headers hold Config.Env and Config.Headers with secret
	// references replaced by their values.
	Env     map[string]string
	Headers map[string]string
}

// TransportFunc returns the transport for one session with a server.
type TransportFunc func(ctx context.Context, ep Endpoint) (mcp.Transport, error)

// Process and connection shutdown.
const (
	// terminateAfter is how long a stdio server may take to exit after its
	// input closes, and then after SIGTERM, before it is killed.
	terminateAfter = 2 * time.Second
	// waitDelay bounds waiting for output pipes that helpers of an exited
	// server keep open.
	waitDelay = time.Second
	// stderrTailBytes is how much of a stdio server's error output is kept
	// for error messages.
	stderrTailBytes = 4 << 10
)

// DefaultTransport starts a stdio server's command, or speaks Streamable
// HTTP to a server's URL.
func DefaultTransport(_ context.Context, ep Endpoint) (mcp.Transport, error) {
	if ep.Config.URL != "" {
		return newHTTPTransport(ep)
	}
	return newStdioTransport(ep), nil
}

// cleaner is a transport holding resources beyond its connection.
type cleaner interface{ cleanup() }

// stderrTail returns the end of a stdio server's error output.
func stderrTail(t mcp.Transport) string {
	if s, ok := t.(*stdioTransport); ok {
		return s.stderr.String()
	}
	return ""
}

// stdioTransport runs a server's command directly, never through a shell,
// in a process group of its own: helpers it starts (npx starts node, for
// one) are killed with it, and a Ctrl-C in hangar's terminal reaches
// hangar, which then closes the session properly.
type stdioTransport struct {
	mcp.CommandTransport
	stderr *tailBuffer
}

func newStdioTransport(ep Endpoint) *stdioTransport {
	cfg := ep.Config
	cmd := exec.Command(cfg.Command, cfg.Args...) //nolint:gosec,noctx // the user's configured server, run without a shell; it outlives the connect context
	cmd.Dir = cfg.Dir
	cmd.Env = os.Environ()
	for _, k := range slices.Sorted(maps.Keys(ep.Env)) {
		cmd.Env = append(cmd.Env, k+"="+ep.Env[k])
	}
	stderr := &tailBuffer{max: stderrTailBytes}
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	setProcessGroup(cmd)
	return &stdioTransport{CommandTransport: mcp.CommandTransport{Command: cmd, TerminateDuration: terminateAfter}, stderr: stderr}
}

// cleanup kills what is left of the server's process group once the
// server itself has exited.
func (t *stdioTransport) cleanup() { killProcessGroup(t.Command) }

// httpTransport speaks Streamable HTTP with the server's headers.
type httpTransport struct {
	mcp.StreamableClientTransport
	base *http.Transport
}

func newHTTPTransport(ep Endpoint) (*httpTransport, error) {
	u, err := url.Parse(ep.Config.URL)
	if err != nil || u.Host == "" {
		return nil, errdefs.Newf(errdefs.KindInvalidArgument, "mcp.servers.%s.url is not a valid URL", ep.Server)
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if ok {
		base = base.Clone()
	} else {
		base = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	rt := &headerRoundTripper{base: base, origin: origin(u), headers: http.Header{}}
	for k, v := range ep.Headers {
		rt.headers.Set(k, v)
	}
	return &httpTransport{
		StreamableClientTransport: mcp.StreamableClientTransport{Endpoint: ep.Config.URL, HTTPClient: &http.Client{Transport: rt}},
		base:                      base,
	}, nil
}

func (t *httpTransport) cleanup() { t.base.CloseIdleConnections() }

// headerRoundTripper adds the server's headers to requests for the
// server's origin only, so that a redirect elsewhere never carries its
// credentials.
type headerRoundTripper struct {
	base    http.RoundTripper
	origin  string
	headers http.Header
}

func (t *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if len(t.headers) > 0 && origin(req.URL) == t.origin {
		req = req.Clone(req.Context())
		for k, vs := range t.headers {
			req.Header[k] = slices.Clone(vs)
		}
	}
	return t.base.RoundTrip(req)
}

// origin is a URL's scheme, host and port, with the scheme's default port
// made explicit.
func origin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	return scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// DisplayURL shows where a server is without the credentials or query
// parameters (which may carry credentials) of its URL.
func DisplayURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "its url"
	}
	out := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
	if u.RawQuery != "" {
		out += "?…"
	}
	return out
}

// tailBuffer keeps the last bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

// String returns the last lines written, without a partial first line.
func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := string(b.buf)
	if len(b.buf) >= b.max {
		if _, rest, ok := strings.Cut(s, "\n"); ok {
			s = rest
		}
	}
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > 10 {
		lines = lines[len(lines)-10:]
	}
	for i, l := range lines {
		lines[i] = "  " + strings.TrimRight(l, "\r")
	}
	if len(lines) == 1 && strings.TrimSpace(lines[0]) == "" {
		return ""
	}
	return strings.ToValidUTF8(strings.Join(lines, "\n"), "?")
}
