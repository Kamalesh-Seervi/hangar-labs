// Package agent is hangar's AI troubleshooter: a tool registry shared by
// the agent loop and the MCP server, Kubernetes and observability tools,
// approval-gated changes for labs, and an investigation loop that produces
// a root-cause report whose claims cite the tool calls behind them.
//
// Safety is layered: attached clusters get no write tools (and a read-only
// HTTP transport underneath), Secret values are never read, all tool output
// is redacted and framed as untrusted data, write tools only propose changes
// that a human approves, and every call is audited.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/redact"
)

// Tool is a capability offered to models.
type Tool struct {
	Name        string
	Description string
	// Parameters is a JSON Schema of type object.
	Parameters map[string]any
	// Write tools change the cluster. They are registered only for labs and
	// never run directly: Plan describes the change for a human to approve,
	// and Apply runs it after approval.
	Write bool
	Run   func(ctx context.Context, env *Env, args json.RawMessage) (string, error)
	Plan  func(ctx context.Context, env *Env, args json.RawMessage) (*Proposal, error)
	Apply func(ctx context.Context, env *Env, args json.RawMessage) (string, error)
	// Timeout overrides the registry's timeout for this tool (tools of
	// external MCP servers use their server's).
	Timeout time.Duration
}

// Proposal describes a change awaiting approval.
type Proposal struct {
	Summary  string `json:"summary"`
	Diff     string `json:"diff"`
	Rollback string `json:"rollback"`
}

// Env is the target tools operate on.
type Env struct {
	Target string
	// Lab targets allow write tools; attached clusters are read-only.
	Lab     bool
	Clients *kube.Clients
	// Redactor scrubs all tool output; with Pseudonymize it also hides
	// emails and IPs (redacted-cloud data policy).
	Redactor *redact.Redactor
	// Approvals records proposed changes; nil disables write tools.
	Approvals Approver
	// Audit records every call; nil disables auditing.
	Audit Auditor
	// Actor names who is calling, for the audit log ("agent:<id>", "mcp").
	Actor string
	// Git reaches the GitHub hosts of GitOps repositories; nil leaves the
	// Git tools without GitHub.
	Git GitHosting

	mu       sync.Mutex
	snap     *aiops.Snapshot
	snapAt   time.Time
	problems []aiops.Problem
	offset   *time.Duration
}

// Now is the cluster's current time. Object, event and metric timestamps
// come from the cluster's clock, which can drift from this machine's (a
// container engine VM after the laptop sleeps), so windows and ages are
// computed on the cluster's clock.
func (e *Env) Now(ctx context.Context) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.offset == nil {
		var d time.Duration
		if e.Clients != nil {
			d = time.Until(e.Clients.ServerTime(ctx))
			if d > -2*time.Second && d < 2*time.Second {
				d = 0
			}
		}
		e.offset = &d
	}
	return time.Now().Add(*e.offset)
}

// Approver files proposals.
type Approver interface {
	Propose(ctx context.Context, target, tool string, args json.RawMessage, p Proposal) (id string, err error)
}

// Auditor records tool calls.
type Auditor interface {
	Record(ctx context.Context, actor, target, tool string, args json.RawMessage, outcome, detail string)
}

const snapshotTTL = 15 * time.Second

// Snapshot returns a recent cluster snapshot, shared by the tools of one
// investigation.
func (e *Env) Snapshot(ctx context.Context) (*aiops.Snapshot, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.snap != nil && time.Since(e.snapAt) < snapshotTTL {
		return e.snap, nil
	}
	e.mu.Unlock()
	now := e.Now(ctx)
	e.mu.Lock()
	c := &aiops.Collector{Target: e.Target, Kube: e.Clients.Kube, Dynamic: e.Clients.Dynamic, Now: func() time.Time { return now }}
	s, err := c.Collect(ctx)
	if err != nil {
		return nil, err
	}
	e.snap, e.snapAt = s, time.Now()
	return s, nil
}

// SetProblems gives tools the target's current problems.
func (e *Env) SetProblems(ps []aiops.Problem) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.problems = ps
}

func (e *Env) currentProblems() []aiops.Problem {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.problems
}

// Registry is the set of tools for one target.
type Registry struct {
	tools map[string]*Tool
	order []string
	// writes is set for labs, which get change tools.
	writes bool
	// MaxOutput caps a tool's output in characters.
	MaxOutput int
	// Timeout bounds one tool call.
	Timeout time.Duration
}

// Limits for tool calls.
const (
	DefaultMaxOutput   = 12000
	DefaultToolTimeout = 30 * time.Second
)

// NewRegistry returns the tools for a target: read tools always, write
// tools only for labs.
func NewRegistry(lab bool) *Registry {
	r := &Registry{tools: map[string]*Tool{}, writes: lab, MaxOutput: DefaultMaxOutput, Timeout: DefaultToolTimeout}
	for _, t := range readTools() {
		r.add(t)
	}
	r.add(gitopsChangesTool())
	if lab {
		for _, t := range writeTools() {
			r.add(t)
		}
		r.add(proposePullRequestTool())
	}
	return r
}

func (r *Registry) add(t *Tool) {
	r.tools[t.Name] = t
	r.order = append(r.order, t.Name)
}

// Tools lists the registered tools in registration order.
func (r *Registry) Tools() []*Tool {
	out := make([]*Tool, 0, len(r.order))
	for _, n := range r.order {
		out = append(out, r.tools[n])
	}
	return out
}

// Specs describes the tools for a model.
func (r *Registry) Specs() []llm.Tool {
	out := make([]llm.Tool, 0, len(r.order))
	for _, t := range r.Tools() {
		desc := t.Description
		if t.Write {
			desc += " This proposes the change for human approval; it is not applied until a person approves it."
		}
		out = append(out, llm.Tool{Name: t.Name, Description: desc, Parameters: t.Parameters})
	}
	return out
}

// Call runs a tool by name. Read tools run directly; write tools file a
// proposal. Output is redacted and truncated; errors come back as text a
// model can act on, plus isError.
func (r *Registry) Call(ctx context.Context, env *Env, name string, args json.RawMessage) (output string, isError bool) {
	t, ok := r.tools[name]
	if !ok {
		return fmt.Sprintf("unknown tool %q; available tools: %s", name, strings.Join(r.order, ", ")), true
	}
	args = llm.ArgumentsObject(args)
	if err := checkRequired(t.Parameters, args); err != nil {
		r.audit(ctx, env, name, args, "error", err.Error())
		return err.Error(), true
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout(t))
	defer cancel()

	if t.Write {
		if !env.Lab || env.Approvals == nil {
			r.audit(ctx, env, name, args, "denied", "write tools are not available for this target")
			return "changes are not allowed on this target: it is read-only", true
		}
		p, err := t.Plan(ctx, env, args)
		if err != nil {
			r.audit(ctx, env, name, args, "error", err.Error())
			return r.finish(env, "cannot plan the change: "+err.Error()), true
		}
		id, err := env.Approvals.Propose(ctx, env.Target, name, args, *p)
		if err != nil {
			r.audit(ctx, env, name, args, "error", err.Error())
			return "cannot record the proposal: " + err.Error(), true
		}
		r.audit(ctx, env, name, args, "pending", "approval "+id)
		msg := fmt.Sprintf("Proposed change %s is awaiting human approval; it has NOT been applied. Summary: %s\nDiff:\n%s\nRollback: %s",
			id, p.Summary, p.Diff, p.Rollback)
		return r.finish(env, msg), false
	}

	out, err := t.Run(ctx, env, args)
	if err != nil {
		r.audit(ctx, env, name, args, "error", err.Error())
		msg := err.Error()
		if hints := errdefs.Hints(err); len(hints) > 0 {
			msg += " (hint: " + strings.Join(hints, "; ") + ")"
		}
		return r.finish(env, msg), true
	}
	r.audit(ctx, env, name, args, "ok", fmt.Sprintf("%d characters", len(out)))
	return r.finish(env, out), false
}

// ApplyApproved runs an approved write tool.
func (r *Registry) ApplyApproved(ctx context.Context, env *Env, name string, args json.RawMessage) (string, error) {
	t, ok := r.tools[name]
	if !ok || !t.Write {
		return "", errdefs.Newf(errdefs.KindInvalidArgument, "%q is not a change tool", name)
	}
	if !env.Lab {
		return "", errdefs.New(errdefs.KindPermissionDenied, "changes are only applied to labs")
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout(t))
	defer cancel()
	out, err := t.Apply(ctx, env, args)
	outcome, detail := "ok", out
	if err != nil {
		outcome, detail = "error", err.Error()
	}
	r.audit(ctx, env, name, args, outcome, detail)
	return out, err
}

func (r *Registry) timeout(t *Tool) time.Duration {
	if t.Timeout > 0 {
		return t.Timeout
	}
	return r.Timeout
}

func (r *Registry) finish(env *Env, s string) string {
	if env.Redactor != nil {
		s = env.Redactor.Redact(s)
	} else {
		s = redact.String(s)
	}
	if r.MaxOutput > 0 && len(s) > r.MaxOutput {
		s = s[:r.MaxOutput] + fmt.Sprintf("\n[truncated: %d more characters; narrow the query]", len(s)-r.MaxOutput)
	}
	return s
}

func (r *Registry) audit(ctx context.Context, env *Env, tool string, args json.RawMessage, outcome, detail string) {
	if env.Audit == nil {
		return
	}
	actor := env.Actor
	if actor == "" {
		actor = "agent"
	}
	env.Audit.Record(context.WithoutCancel(ctx), actor, env.Target, tool, json.RawMessage(redact.String(string(args))), outcome, truncateString(detail, 500))
}

// checkRequired validates the arguments' shape: a JSON object with every
// required property. Tools validate values themselves.
func checkRequired(schema map[string]any, args json.RawMessage) error {
	var obj map[string]any
	if err := json.Unmarshal(args, &obj); err != nil {
		return fmt.Errorf("arguments must be a JSON object: %w", err)
	}
	req, _ := schema["required"].([]string)
	var missing []string
	for _, k := range req {
		if v, ok := obj[k]; !ok || v == nil || v == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required arguments: %s", strings.Join(missing, ", "))
	}
	return nil
}

// decode unmarshals tool arguments into v.
func decode(args json.RawMessage, v any) error {
	if err := json.Unmarshal(args, v); err != nil {
		return errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("invalid arguments: %w", err))
	}
	return nil
}

// object builds a JSON Schema object.
func object(required []string, props map[string]any) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func truncateString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// sortedKeys returns map keys in order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
