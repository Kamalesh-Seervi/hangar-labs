// Package mcphub connects hangar's AI agent to external MCP servers: the
// stdio commands and Streamable HTTP endpoints of the mcp.servers
// configuration.
//
// Sessions open on first use, which is also when secret references in
// their environment and headers are resolved. The hub caches each server's
// tool list (refreshed when the server reports a change, and on
// reconnect), reconnects broken sessions on the next use with a growing
// pause between failed attempts, and closes sessions that stayed idle for
// ten minutes. Stdio servers run directly, never through a shell, in a
// process group of their own that is killed when the session ends. Secret
// values never appear in errors, logs or tool output.
package mcphub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/retry"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/version"
)

// ToolInfo describes a tool of an external server.
type ToolInfo struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
	// ReadOnly tools run without approval: the server annotates them as
	// read-only, or the server's tools.readOnly patterns match them.
	ReadOnly bool `json:"readOnly"`
	// Destructive is the server's hint that a tool that is not read-only
	// may delete or overwrite things (MCP's default when unset).
	Destructive bool `json:"destructive"`
	// Allowed reports whether tools.allow and tools.deny let the agent use
	// the tool.
	Allowed bool `json:"allowed"`
}

// State is the connection state of a server.
type State string

// Connection states.
const (
	StateIdle      State = "idle"      // no session: not used yet, or closed after idling
	StateConnected State = "connected" // a session is open
	StateError     State = "error"     // the last attempt failed, or the session broke
)

// Status describes a server's connection.
type Status struct {
	Server    string `json:"server"`
	State     State  `json:"state"`
	LastError string `json:"lastError,omitempty"`
	// Tools counts the tools of the last listing; Allowed those the agent
	// may use, and ReadOnly the allowed ones that need no approval.
	Tools    int       `json:"tools"`
	Allowed  int       `json:"allowed"`
	ReadOnly int       `json:"readOnly"`
	LastUsed time.Time `json:"lastUsed,omitzero"`
	// Latency is how long the last connection took to open and list tools.
	Latency time.Duration `json:"latency,omitempty"`
	// ServerName and ServerVersion are what the server reported.
	ServerName    string `json:"serverName,omitempty"`
	ServerVersion string `json:"serverVersion,omitempty"`
}

// MarshalJSON renders Latency as text, such as "120ms".
func (s Status) MarshalJSON() ([]byte, error) {
	type plain Status
	var latency string
	if s.Latency > 0 {
		latency = s.Latency.Round(time.Millisecond).String()
	}
	return json.Marshal(struct {
		plain
		Latency string `json:"latency,omitempty"`
	}{plain(s), latency})
}

// Resolver returns the value of a secret reference ("keychain:<name>" or
// "env:<VAR>").
type Resolver func(ctx context.Context, ref string) (string, error)

// DefaultIdleTimeout is how long an unused session stays open.
const DefaultIdleTimeout = 10 * time.Minute

// Hub manages sessions with external MCP servers. It is safe for
// concurrent use; Close ends every session.
type Hub struct {
	resolve   Resolver
	log       *slog.Logger
	transport TransportFunc
	idle      time.Duration

	ctx    context.Context // canceled by Close: aborts connection attempts
	cancel context.CancelFunc

	mu      sync.Mutex // guards the fields below and the state of every server
	servers map[string]*server
	closed  bool
	janitor bool           // the idle-session janitor runs
	wg      sync.WaitGroup // session watchers and closers, connection attempts, the janitor
}

// server is a configured server. Its fields are guarded by Hub.mu; name
// and cfg never change.
type server struct {
	name string
	cfg  config.MCPServerConfig
	// retired servers were removed or reconfigured by Sync, or the hub
	// closed: they never connect again.
	retired    bool
	sess       *session
	connecting chan struct{} // closed when the running connection attempt ends
	failures   int           // consecutive failed attempts
	retryAt    time.Time     // no new attempt before then
	lastErr    error
	lastUsed   time.Time
	tools      []*mcp.Tool // from the last listing
	latency    time.Duration
	info       *mcp.Implementation
}

// session is an open MCP session.
type session struct {
	cs        *mcp.ClientSession
	transport mcp.Transport
	scrub     scrubber
	ctx       context.Context // done once the session closes or ends
	cancel    context.CancelFunc
	closing   atomic.Bool // hangar closed the session (not the server)
	stale     atomic.Bool // the server reported a new tool list
	cleanOnce sync.Once

	// Set by dial, then guarded by Hub.mu.
	inflight int
	tools    []*mcp.Tool
	latency  time.Duration
	info     *mcp.Implementation
}

// Option configures a Hub.
type Option func(*Hub)

// WithTransport replaces how the hub reaches servers (tests use in-memory
// transports).
func WithTransport(f TransportFunc) Option { return func(h *Hub) { h.transport = f } }

// WithIdleTimeout changes how long an unused session stays open.
func WithIdleTimeout(d time.Duration) Option { return func(h *Hub) { h.idle = d } }

// New returns a hub without servers; Sync configures them. resolve looks
// up the secret references of server environments and headers.
func New(resolve Resolver, log *slog.Logger, opts ...Option) *Hub {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	h := &Hub{resolve: resolve, log: log, transport: DefaultTransport, idle: DefaultIdleTimeout, servers: map[string]*server{}}
	for _, o := range opts {
		o(h)
	}
	if h.idle <= 0 {
		h.idle = DefaultIdleTimeout
	}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	return h
}

// Sync makes servers (the mcp.servers configuration) the hub's servers.
// Sessions of servers that were removed, changed or disabled close in the
// background, failing the calls they were running.
func (h *Hub) Sync(servers map[string]config.MCPServerConfig) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	for name, s := range h.servers {
		if cfg, ok := servers[name]; ok && reflect.DeepEqual(cfg, s.cfg) {
			continue
		}
		delete(h.servers, name)
		h.retireLocked(s)
	}
	for name := range servers {
		if _, ok := h.servers[name]; !ok {
			h.servers[name] = &server{name: name, cfg: cloneConfig(servers[name])}
		}
	}
}

// retireLocked stops using s and closes its session in the background.
func (h *Hub) retireLocked(s *server) {
	s.retired = true
	if sess := s.sess; sess != nil {
		s.sess = nil
		h.wg.Go(sess.close)
	}
}

// Tools lists a server's tools, connecting first if needed. The list is
// cached per session and refreshed when the server reports a change.
func (h *Hub) Tools(ctx context.Context, name string) ([]ToolInfo, error) {
	s, err := h.enabled(name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.CallTimeout())
	defer cancel()
	sess, release, err := h.acquire(ctx, s)
	if err != nil {
		return nil, err
	}
	defer release()
	if sess.stale.Swap(false) {
		lctx, done := sess.bind(ctx)
		tools, err := listTools(lctx, sess.cs)
		done()
		if err != nil {
			sess.stale.Store(true)
			return nil, h.callError(ctx, s, sess, "listing tools", err)
		}
		h.mu.Lock()
		sess.tools = tools
		if s.sess == sess {
			s.tools = tools
		}
		h.mu.Unlock()
	}
	h.mu.Lock()
	tools := sess.tools
	h.mu.Unlock()
	return toolInfos(s.cfg.Tools, tools), nil
}

// Call runs a tool with arguments (a JSON object), connecting first if
// needed, within the server's timeout. isError reports a failure the tool
// itself returned, described by text; err reports that the call could not
// be made. Tools that tools.allow or tools.deny exclude are refused.
func (h *Hub) Call(ctx context.Context, name, tool string, args json.RawMessage) (text string, isError bool, err error) {
	s, err := h.enabled(name)
	if err != nil {
		return "", false, err
	}
	if !Allowed(s.cfg.Tools, tool) {
		return "", false, errdefs.WithHint(errdefs.Newf(errdefs.KindPermissionDenied, "tool %s of MCP server %s is not allowed", tool, name),
			"change mcp.servers."+name+".tools.allow or tools.deny")
	}
	args, err = argumentsObject(args)
	if err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.CallTimeout())
	defer cancel()
	sess, release, err := h.acquire(ctx, s)
	if err != nil {
		return "", false, err
	}
	defer release()
	cctx, done := sess.bind(ctx)
	defer done()
	res, err := sess.cs.CallTool(cctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return "", false, h.callError(ctx, s, sess, "calling "+tool, err)
	}
	return sess.scrub.String(resultText(res)), res.IsError, nil
}

// Test opens a new session with a server (a disabled one too), lists its
// tools and closes the session again. The status carries the latency and
// tool counts; a failure is also recorded as the server's last error,
// while a success lets the next use connect at once.
func (h *Hub) Test(ctx context.Context, name string) (Status, error) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return Status{Server: name, State: StateIdle}, errClosed()
	}
	s, ok := h.servers[name]
	if !ok {
		h.mu.Unlock()
		return Status{Server: name, State: StateIdle}, notConfigured(name)
	}
	h.wg.Add(1)
	h.mu.Unlock()
	defer h.wg.Done()

	ctx, cancel := context.WithTimeout(ctx, s.cfg.CallTimeout())
	defer cancel()
	sess, err := h.dial(ctx, s.name, s.cfg)
	h.mu.Lock()
	if err != nil {
		if !errdefs.IsCanceled(err) {
			s.lastErr = err
		}
	} else {
		s.tools, s.latency, s.info = sess.tools, sess.latency, sess.info
		s.lastErr, s.failures, s.retryAt = nil, 0, time.Time{}
	}
	st := s.statusLocked()
	h.mu.Unlock()
	if sess != nil {
		sess.close()
	}
	return st, err
}

// Status reports a server's connection state without connecting.
func (h *Hub) Status(name string) Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s, ok := h.servers[name]; ok {
		return s.statusLocked()
	}
	return Status{Server: name, State: StateIdle}
}

func (s *server) statusLocked() Status {
	st := Status{Server: s.name, State: StateIdle, LastUsed: s.lastUsed, Latency: s.latency, Tools: len(s.tools)}
	if s.info != nil {
		st.ServerName, st.ServerVersion = s.info.Name, s.info.Version
	}
	for _, t := range s.tools {
		if Allowed(s.cfg.Tools, t.Name) {
			st.Allowed++
			if readOnly(s.cfg.Tools, t) {
				st.ReadOnly++
			}
		}
	}
	switch {
	case s.sess != nil:
		st.State = StateConnected
	case s.lastErr != nil:
		st.State = StateError
	}
	if s.lastErr != nil {
		st.LastError = s.lastErr.Error()
	}
	return st
}

// Close ends every session and stops the stdio servers, waiting for them
// to exit (a few seconds at most). Later calls fail. It is idempotent.
func (h *Hub) Close() error {
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		h.cancel()
		for _, s := range h.servers {
			h.retireLocked(s)
		}
	}
	h.mu.Unlock()
	h.wg.Wait()
	return nil
}

func errClosed() error {
	return errdefs.New(errdefs.KindUnavailable, "the MCP client is closed (hangar is shutting down)")
}

func notConfigured(name string) error {
	return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "MCP server %q is not configured", name),
		"add it with 'hangar mcp server add'")
}

// enabled returns a configured, enabled server.
func (h *Hub) enabled(name string) (*server, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, errClosed()
	}
	s, ok := h.servers[name]
	switch {
	case !ok:
		return nil, notConfigured(name)
	case s.cfg.Disabled:
		return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "MCP server %s is disabled", name),
			"enable it with 'hangar mcp server add "+name+" --disabled=false'")
	}
	return s, nil
}

// usableLocked reports why s cannot get a session.
func (h *Hub) usableLocked(s *server) error {
	switch {
	case h.closed:
		return errClosed()
	case s.retired:
		return errdefs.WithHint(errdefs.Newf(errdefs.KindUnavailable, "MCP server %s was reconfigured or removed", s.name), "try again")
	}
	return nil
}

// acquire returns s's session, connecting first if needed. The caller
// counts as a user of the session until it calls release, so the session
// is not closed for idling meanwhile.
func (h *Hub) acquire(ctx context.Context, s *server) (sess *session, release func(), err error) {
	for {
		h.mu.Lock()
		if err := h.usableLocked(s); err != nil {
			h.mu.Unlock()
			return nil, nil, err
		}
		if sess := s.sess; sess != nil && sess.ctx.Err() == nil {
			sess.inflight++
			s.lastUsed = time.Now()
			h.mu.Unlock()
			return sess, func() { h.release(s, sess) }, nil
		}
		if wait := s.connecting; wait != nil {
			h.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, nil, waitError(ctx, s.name)
			}
		}
		if now := time.Now(); now.Before(s.retryAt) && s.lastErr != nil {
			wait := max(s.retryAt.Sub(now).Round(time.Second), time.Second)
			err := errdefs.WithHint(s.lastErr, fmt.Sprintf("hangar tries to connect again in %s; 'hangar mcp server test %s' tries now", wait, s.name))
			h.mu.Unlock()
			return nil, nil, err
		}
		wait := make(chan struct{})
		s.connecting = wait
		h.wg.Add(1)
		h.mu.Unlock()
		if err := h.connect(ctx, s, wait); err != nil {
			return nil, nil, err
		}
	}
}

func (h *Hub) release(s *server, sess *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sess.inflight--
	s.lastUsed = time.Now()
}

func waitError(ctx context.Context, name string) error {
	kind := errdefs.KindCanceled
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		kind = errdefs.KindDeadlineExceeded
	}
	return errdefs.Wrap(kind, fmt.Errorf("MCP server %s: waiting for the connection: %w", name, ctx.Err()))
}

// connectPolicy retries attempts that failed in a way that may pass (an
// HTTP server that is restarting); a missing command or a timeout fails at
// once.
var connectPolicy = retry.Policy{
	Initial: 250 * time.Millisecond, Max: 2 * time.Second, MaxAttempts: 3,
	Retryable: func(err error) bool { return errdefs.Is(err, errdefs.KindUnavailable) },
}

// Pauses between failed connection attempts: they double from minBackoff
// up to maxBackoff.
const (
	minBackoff = time.Second
	maxBackoff = time.Minute
)

func backoff(failures int) time.Duration {
	return min(minBackoff<<min(max(failures-1, 0), 6), maxBackoff)
}

// connect opens a session for s and installs it. acquire lets one attempt
// per server run at a time; wait is closed when it ends.
func (h *Hub) connect(ctx context.Context, s *server, wait chan struct{}) error {
	defer h.wg.Done()
	var sess *session
	err := retry.Do(ctx, connectPolicy, func(ctx context.Context) error {
		var err error
		sess, err = h.dial(ctx, s.name, s.cfg)
		if err != nil && h.ctx.Err() != nil {
			return retry.Permanent(err) // the hub is closing
		}
		return err
	})

	h.mu.Lock()
	s.connecting = nil
	close(wait)
	if err == nil {
		if err = h.usableLocked(s); err != nil {
			h.mu.Unlock()
			sess.close()
			return err
		}
		s.sess, s.tools, s.latency, s.info = sess, sess.tools, sess.latency, sess.info
		s.failures, s.retryAt, s.lastErr = 0, time.Time{}, nil
		s.lastUsed = time.Now()
		h.watchLocked(s, sess)
		h.startJanitorLocked()
		h.mu.Unlock()
		h.log.Info("connected to an MCP server", "server", s.name, "tools", len(sess.tools), "latency", sess.latency.Round(time.Millisecond))
		return nil
	}
	if !errdefs.IsCanceled(err) {
		s.failures++
		s.retryAt = time.Now().Add(backoff(s.failures))
		s.lastErr = err
	}
	h.mu.Unlock()
	h.log.Debug("connecting to an MCP server failed", "server", s.name, "err", err)
	return err
}

// dial opens and initializes a session and lists the server's tools.
func (h *Hub) dial(ctx context.Context, name string, cfg config.MCPServerConfig) (*session, error) {
	start := time.Now()
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(h.ctx, cancel) //nolint:contextcheck // Close aborts the attempt: h.ctx is the hub's lifetime
	defer stop()

	ep, scrub, err := h.endpoint(dctx, name, cfg)
	if err != nil {
		return nil, err
	}
	t, err := h.transport(dctx, ep)
	if err != nil {
		return nil, h.connectError(ctx, name, cfg, scrub, nil, err)
	}
	sess := &session{transport: t, scrub: scrub}
	sess.ctx, sess.cancel = context.WithCancel(context.Background())
	client := mcp.NewClient(&mcp.Implementation{Name: "hangar", Title: "hangar AIOps agent", Version: version.Get().Version}, &mcp.ClientOptions{
		Logger: h.log.With("mcp_server", name),
		// No roots, sampling or elicitation: servers get no access to this
		// machine's files or to hangar's models.
		Capabilities:           &mcp.ClientCapabilities{},
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { sess.stale.Store(true) },
	})
	tracker := &connTracker{Transport: t}
	cs, err := client.Connect(dctx, tracker, nil)
	if err != nil {
		// The SDK does not close the connection on every failure path.
		if tracker.conn != nil {
			_ = tracker.conn.Close()
		}
		sess.cancel()
		sess.cleanup()
		return nil, h.connectError(ctx, name, cfg, scrub, t, err)
	}
	sess.cs = cs
	tools, err := listTools(dctx, cs)
	if err != nil {
		sess.close()
		return nil, h.connectError(ctx, name, cfg, scrub, t, fmt.Errorf("listing tools: %w", err))
	}
	sess.tools, sess.latency = tools, time.Since(start)
	if r := cs.InitializeResult(); r != nil {
		sess.info = r.ServerInfo
	}
	return sess, nil
}

// connTracker remembers the connection its transport opened, so that a
// failed handshake can close it.
type connTracker struct {
	mcp.Transport
	conn mcp.Connection
}

func (t *connTracker) Connect(ctx context.Context) (mcp.Connection, error) {
	c, err := t.Transport.Connect(ctx)
	t.conn = c
	return c, err
}

// endpoint resolves the secret references of a server's environment and
// headers. Errors name the reference, never a value.
func (h *Hub) endpoint(ctx context.Context, name string, cfg config.MCPServerConfig) (Endpoint, scrubber, error) {
	ep := Endpoint{Server: name, Config: cfg}
	var secrets []string
	resolve := func(kind, key, v string) (string, error) {
		if !config.IsSecretRef(v) {
			return v, nil
		}
		val, err := h.resolveRef(ctx, v)
		if err != nil {
			k := errdefs.KindOf(err)
			if k == errdefs.KindUnknown {
				k = errdefs.KindFailedPrecondition
			}
			hint := "store it with 'hangar mcp server login " + name + " --" + kind + " " + key + "'"
			if scheme, ref, _ := config.ParseSecretRef(v); scheme == "env" {
				hint = "set " + ref + " in hangar's environment"
			}
			return "", errdefs.WithHint(errdefs.Newf(k, "MCP server %s: %s %s: cannot resolve %s: %s", name, kind, key, v, err.Error()), hint)
		}
		secrets = append(secrets, val)
		return val, nil
	}
	if len(cfg.Env) > 0 {
		ep.Env = make(map[string]string, len(cfg.Env))
		for k, v := range cfg.Env {
			r, err := resolve("env", k, v)
			if err != nil {
				return Endpoint{}, scrubber{}, err
			}
			ep.Env[k] = r
		}
	}
	if len(cfg.Headers) > 0 {
		ep.Headers = make(map[string]string, len(cfg.Headers))
		for k, v := range cfg.Headers {
			r, err := resolve("header", k, v)
			if err != nil {
				return Endpoint{}, scrubber{}, err
			}
			if sensitiveHeader(k) {
				secrets = append(secrets, r)
			}
			ep.Headers[k] = r
		}
	}
	return ep, newScrubber(secrets), nil
}

func (h *Hub) resolveRef(ctx context.Context, ref string) (string, error) {
	if h.resolve == nil {
		return "", errdefs.New(errdefs.KindFailedPrecondition, "secret references are not available")
	}
	return h.resolve(ctx, ref)
}

// bind derives a context for one request that is canceled when the
// session closes, so closing never waits for requests in flight.
func (s *session) bind(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	return ctx, func() { stop(); cancel() }
}

// close ends the session and waits for its transport to shut down.
func (s *session) close() {
	s.closing.Store(true)
	s.cancel()
	_ = s.cs.Close()
	s.cleanup()
}

// cleanup releases what the transport holds beyond the connection: a stdio
// server's process group, an HTTP client's idle connections.
func (s *session) cleanup() {
	s.cleanOnce.Do(func() {
		if c, ok := s.transport.(cleaner); ok {
			c.cleanup()
		}
	})
}

// watchLocked waits in the background for the session to end. When the
// server ended it (it exited, or the connection broke), the next use
// connects again.
func (h *Hub) watchLocked(s *server, sess *session) {
	h.wg.Go(func() {
		err := sess.cs.Wait()
		sess.cancel()
		// Close also when the server ended the session: it releases what
		// the SDK holds for the session (its notification listener).
		_ = sess.cs.Close()
		sess.cleanup()
		var ended error
		h.mu.Lock()
		if s.sess == sess {
			s.sess = nil
			if !sess.closing.Load() {
				ended = sess.endedError(s.name, err)
				s.lastErr = ended
			}
		}
		h.mu.Unlock()
		if ended != nil {
			h.log.Warn("an MCP server ended its session", "server", s.name, "err", ended)
		}
	})
}

func (s *session) endedError(name string, err error) error {
	msg := "MCP server " + name + " closed the connection"
	if err != nil {
		msg += ": " + s.scrub.Error(err.Error())
	}
	if tail := stderrTail(s.transport); tail != "" {
		msg += "\nserver output:\n" + s.scrub.Error(tail)
	}
	return errdefs.WithHint(errdefs.New(errdefs.KindUnavailable, msg), "hangar starts a new session on next use")
}

// startJanitorLocked starts closing idle sessions, once.
func (h *Hub) startJanitorLocked() {
	if h.janitor {
		return
	}
	h.janitor = true
	tick := min(max(h.idle/4, 10*time.Millisecond), time.Minute)
	h.wg.Go(func() {
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-h.ctx.Done():
				return
			case now := <-t.C:
				h.closeIdle(now)
			}
		}
	})
}

func (h *Hub) closeIdle(now time.Time) {
	var idle []*session
	h.mu.Lock()
	for _, s := range h.servers {
		if sess := s.sess; sess != nil && sess.inflight == 0 && now.Sub(s.lastUsed) >= h.idle {
			s.sess = nil
			idle = append(idle, sess)
			h.log.Debug("closing an idle MCP session", "server", s.name)
		}
	}
	h.mu.Unlock()
	for _, sess := range idle {
		sess.close()
	}
}

// callError classifies a failed request; ctx is the request's context.
func (h *Hub) callError(ctx context.Context, s *server, sess *session, what string, err error) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return errdefs.WithHint(errdefs.Newf(errdefs.KindDeadlineExceeded, "MCP server %s: %s timed out after %s", s.name, what, s.cfg.CallTimeout()),
			"raise mcp.servers."+s.name+".timeout if it needs longer")
	case sess.closing.Load():
		return errdefs.Newf(errdefs.KindUnavailable, "MCP server %s: %s: the session was closed (the server was reconfigured, or hangar is shutting down)", s.name, what)
	case sess.ctx.Err() != nil || errors.Is(err, mcp.ErrConnectionClosed):
		return sess.endedError(s.name, nil)
	case ctx.Err() != nil:
		return errdefs.Wrap(errdefs.KindCanceled, fmt.Errorf("MCP server %s: %s: %w", s.name, what, ctx.Err()))
	}
	kind := errdefs.KindUnavailable
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case jsonrpc.CodeInvalidParams:
			kind = errdefs.KindInvalidArgument
		case jsonrpc.CodeMethodNotFound:
			kind = errdefs.KindNotImplemented
		default:
			kind = errdefs.KindUnknown
		}
	}
	return errdefs.Newf(kind, "MCP server %s: %s: %s", s.name, what, sess.scrub.Error(err.Error()))
}
