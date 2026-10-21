package iac

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
)

// Action is what a plan does to a resource.
type Action string

// Actions as OpenTofu and Terraform name them, plus import and move for
// resources that a plan only imports or renames.
const (
	ActionCreate  Action = "create"
	ActionUpdate  Action = "update"
	ActionDelete  Action = "delete"
	ActionReplace Action = "replace"
	ActionForget  Action = "forget"
	ActionImport  Action = "import"
	ActionMove    Action = "move"

	actionNoop Action = "no-op"
	actionRead Action = "read"
)

// Symbol returns the marker plans print for the action.
func (a Action) Symbol() string {
	switch a {
	case ActionCreate:
		return "+"
	case ActionUpdate:
		return "~"
	case ActionDelete:
		return "-"
	case ActionReplace:
		return "-/+"
	case ActionForget:
		return "."
	case ActionImport:
		return "<-"
	case ActionMove:
		return "->"
	default:
		return "?"
	}
}

func parseActions(actions []string) Action {
	switch strings.Join(actions, ",") {
	case "", "no-op":
		return actionNoop
	case "create":
		return ActionCreate
	case "read":
		return actionRead
	case "update":
		return ActionUpdate
	case "delete":
		return ActionDelete
	case "delete,create", "create,delete":
		return ActionReplace
	case "forget":
		return ActionForget
	default:
		// Keep combinations newer tools may add visible rather than hiding them.
		return Action(strings.Join(actions, ","))
	}
}

// Change is a resource that a plan changes, or one changed outside the tool.
// It names the attributes that change but never holds their values: plans
// keep even sensitive values in clear text.
type Change struct {
	Address string `json:"address"`
	// PreviousAddress is set when a moved block renames the resource.
	PreviousAddress string `json:"previousAddress,omitempty"`
	Type            string `json:"type"`
	Action          Action `json:"action"`
	// Reason explains a replacement or deletion, such as "replace because cannot update".
	Reason string `json:"reason,omitempty"`
	// Import is set when the plan imports the resource.
	Import bool `json:"import,omitempty"`
	// Attributes lists the top-level attributes that an update or a
	// replacement changes, including those known only after apply.
	Attributes []string `json:"attributes,omitempty"`
}

// Plan summarizes a saved plan.
type Plan struct {
	// Version is the version of the tool that made the plan.
	Version string `json:"version"`
	// Changes lists the managed resources the plan changes, in address order.
	Changes []Change `json:"changes"`
	// Drift lists resources changed outside the tool since the last apply.
	Drift []Change `json:"drift"`
	// Outputs names the root module outputs whose values change.
	Outputs []string `json:"outputs,omitempty"`
	// RefreshOnly is set for plans that only bring the state up to date.
	RefreshOnly bool `json:"refreshOnly,omitempty"`
}

// Counts are a plan's totals as OpenTofu and Terraform report them.
type Counts struct {
	Import  int `json:"import"`
	Add     int `json:"add"`
	Change  int `json:"change"`
	Destroy int `json:"destroy"`
	Forget  int `json:"forget"`
}

// Counts totals the changes; a replacement counts as an add and a destroy.
func (p *Plan) Counts() Counts {
	var n Counts
	for i := range p.Changes {
		c := &p.Changes[i]
		if c.Import {
			n.Import++
		}
		switch c.Action {
		case ActionCreate:
			n.Add++
		case ActionDelete:
			n.Destroy++
		case ActionReplace:
			n.Add++
			n.Destroy++
		case ActionForget:
			n.Forget++
		case ActionImport, ActionMove:
		default:
			n.Change++
		}
	}
	return n
}

// HasChanges reports whether applying the plan would change anything: a
// resource or an output, or for a refresh-only plan, the state.
func (p *Plan) HasChanges() bool {
	return len(p.Changes) > 0 || len(p.Outputs) > 0 || (p.RefreshOnly && len(p.Drift) > 0)
}

// jsonChange is a resource change in the JSON plan format.
type jsonChange struct {
	Address         string `json:"address"`
	PreviousAddress string `json:"previous_address"`
	Mode            string `json:"mode"`
	Type            string `json:"type"`
	ActionReason    string `json:"action_reason"`
	Change          struct {
		Actions      []string        `json:"actions"`
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
		AfterUnknown json.RawMessage `json:"after_unknown"`
		Importing    json.RawMessage `json:"importing"`
	} `json:"change"`
}

type jsonPlan struct {
	FormatVersion    string       `json:"format_version"`
	TerraformVersion string       `json:"terraform_version"`
	ResourceDrift    []jsonChange `json:"resource_drift"`
	ResourceChanges  []jsonChange `json:"resource_changes"`
	OutputChanges    map[string]struct {
		Actions []string `json:"actions"`
	} `json:"output_changes"`
	RelevantAttributes []struct {
		Resource  string            `json:"resource"`
		Attribute []json.RawMessage `json:"attribute"`
	} `json:"relevant_attributes"`
}

// ParsePlan reads the JSON form of a saved plan, as printed by
// 'tofu show -json PLANFILE' or 'terraform show -json PLANFILE'.
//
// Drift is reported as the tools report it: a refresh-only plan lists all of
// it, while a normal plan lists only the drift that affects the plan. Changes
// that only turn null into an empty collection, which providers commonly
// report after every apply, are not drift.
func ParsePlan(data []byte, refreshOnly bool) (*Plan, error) {
	var raw jsonPlan
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("reading the plan: %w", err)
	}
	if major, _, _ := strings.Cut(raw.FormatVersion, "."); major != "1" {
		return nil, errdefs.Newf(errdefs.KindFailedPrecondition, "unsupported plan format %q: hangar reads format 1.x", raw.FormatVersion)
	}
	p := &Plan{Version: raw.TerraformVersion, Changes: []Change{}, Drift: []Change{}, RefreshOnly: refreshOnly}
	for i := range raw.ResourceChanges {
		j := &raw.ResourceChanges[i]
		c, ok := j.summarize()
		if !ok {
			continue
		}
		if c.Attributes == nil && (c.Action == ActionUpdate || c.Action == ActionReplace) {
			// The tool plans a change even if it is only null versus empty: name it.
			c.Attributes = changedAttributes(j.Change.Before, j.Change.After, j.Change.AfterUnknown, true)
		}
		p.Changes = append(p.Changes, c)
	}
	relevant := raw.relevance()
	for i := range raw.ResourceDrift {
		c, ok := raw.ResourceDrift[i].summarize()
		if !ok {
			continue
		}
		if c.Action == ActionUpdate {
			if !refreshOnly {
				c.Attributes = relevant.filter(c.Address, c.Attributes)
			}
			if len(c.Attributes) == 0 {
				continue
			}
		}
		p.Drift = append(p.Drift, c)
	}
	for name, out := range raw.OutputChanges {
		if parseActions(out.Actions) != actionNoop {
			p.Outputs = append(p.Outputs, name)
		}
	}
	slices.Sort(p.Outputs)
	return p, nil
}

func (j *jsonChange) summarize() (Change, bool) {
	if j.Mode == "data" {
		return Change{}, false
	}
	prev := j.PreviousAddress
	if prev == j.Address {
		prev = ""
	}
	importing := len(j.Change.Importing) > 0 && !bytes.Equal(j.Change.Importing, []byte("null"))
	action := parseActions(j.Change.Actions)
	switch {
	case action == actionNoop && importing:
		action = ActionImport
	case action == actionNoop && prev != "":
		action = ActionMove
	case action == actionNoop, action == actionRead:
		return Change{}, false
	}
	c := Change{
		Address: j.Address, PreviousAddress: prev, Type: j.Type, Action: action,
		Reason: strings.ReplaceAll(j.ActionReason, "_", " "), Import: importing,
	}
	if action == ActionUpdate || action == ActionReplace {
		c.Attributes = changedAttributes(j.Change.Before, j.Change.After, j.Change.AfterUnknown, false)
	}
	return c, true
}

// relevance maps resource addresses to the top-level attributes that affect
// a plan; the empty name stands for the whole resource.
type relevance map[string]map[string]bool

func (j *jsonPlan) relevance() relevance {
	r := make(relevance, len(j.RelevantAttributes))
	for _, ra := range j.RelevantAttributes {
		set := r[ra.Resource]
		if set == nil {
			set = map[string]bool{}
			r[ra.Resource] = set
		}
		var name string
		if len(ra.Attribute) == 0 || json.Unmarshal(ra.Attribute[0], &name) != nil {
			name = ""
		}
		set[name] = true
	}
	return r
}

// filter keeps the attributes of a drifted resource that affect the plan.
func (r relevance) filter(address string, attrs []string) []string {
	set := r[address]
	if set[""] {
		return attrs
	}
	return slices.DeleteFunc(attrs, func(a string) bool { return !set[a] })
}

// changedAttributes returns the top-level attributes whose values differ
// between before and after, or that are unknown until apply. Unless exact,
// null and empty collections are equal.
func changedAttributes(before, after, unknown json.RawMessage, exact bool) []string {
	var b, a, u map[string]json.RawMessage
	if json.Unmarshal(before, &b) != nil || json.Unmarshal(after, &a) != nil {
		return nil
	}
	_ = json.Unmarshal(unknown, &u) // absent or malformed: nothing is unknown
	names := make(map[string]struct{}, len(a)+len(b))
	for _, m := range []map[string]json.RawMessage{b, a, u} {
		for k := range m {
			names[k] = struct{}{}
		}
	}
	var changed []string
	for k := range names {
		if hasTrue(u[k]) || !sameValue(b[k], a[k], exact) {
			changed = append(changed, k)
		}
	}
	slices.Sort(changed)
	return changed
}

func sameValue(x, y json.RawMessage, exact bool) bool {
	x, y = orNull(x), orNull(y)
	if bytes.Equal(x, y) {
		return true
	}
	if exact {
		return false
	}
	var vx, vy any
	if json.Unmarshal(x, &vx) != nil || json.Unmarshal(y, &vy) != nil {
		return false
	}
	return equivalent(vx, vy)
}

// equivalent compares decoded JSON values, treating null, {} and [] as equal
// at any depth.
func equivalent(x, y any) bool {
	if isEmpty(x) && isEmpty(y) {
		return true
	}
	switch x := x.(type) {
	case map[string]any:
		y, ok := y.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range x {
			if !equivalent(v, y[k]) {
				return false
			}
		}
		for k, v := range y {
			if _, seen := x[k]; !seen && !isEmpty(v) {
				return false
			}
		}
		return true
	case []any:
		y, ok := y.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !equivalent(x[i], y[i]) {
				return false
			}
		}
		return true
	default:
		return x == y
	}
}

func isEmpty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(v) == 0
	case []any:
		return len(v) == 0
	}
	return false
}

func orNull(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

// hasTrue reports whether an after_unknown value marks anything as unknown.
func hasTrue(raw json.RawMessage) bool {
	if !bytes.Contains(raw, []byte("true")) {
		return false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	return anyTrue(v)
}

func anyTrue(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case []any:
		return slices.ContainsFunc(v, anyTrue)
	case map[string]any:
		for e := range maps.Values(v) {
			if anyTrue(e) {
				return true
			}
		}
	}
	return false
}

// ProjectTool returns the tool that initialized dir, judged by the provider
// registry recorded in its dependency lock file, or "" if it cannot tell.
func ProjectTool(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, ".terraform.lock.hcl"))
	if err != nil {
		return ""
	}
	switch {
	case bytes.Contains(b, []byte(`"registry.opentofu.org/`)):
		return "tofu"
	case bytes.Contains(b, []byte(`"registry.terraform.io/`)):
		return "terraform"
	}
	return ""
}

// InstallHint tells how to install tool.
func InstallHint(tool string) string {
	if tool == "terraform" {
		return "install it with 'brew install hashicorp/tap/terraform'"
	}
	return "install it with 'brew install opentofu'"
}

// Runner runs OpenTofu or Terraform in a project directory.
type Runner struct {
	Exec execx.Runner
	// Tool is the binary: "tofu" or "terraform".
	Tool string
	Dir  string
}

// PlanOptions configure Runner.Plan.
type PlanOptions struct {
	// RefreshOnly plans only to bring the state up to date with drift.
	RefreshOnly bool
	// LockTimeout is how long to wait for the state lock (default 30s).
	LockTimeout time.Duration
}

const (
	defaultLockTimeout = 30 * time.Second
	// gracePeriod is how long an interrupted tool gets to release its state lock.
	gracePeriod = 30 * time.Second
	// failureLines bounds the tool output quoted in errors.
	failureLines = 40
)

// automationEnv turns off interactive hints and update checks.
var automationEnv = []string{"TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1"}

// Plan plans the project and summarizes the result. Nothing is applied. The
// saved plan, which can hold secrets, is written to a private temporary
// directory that is removed before Plan returns.
func (r Runner) Plan(ctx context.Context, opts PlanOptions) (*Plan, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "hangar-plan-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	file := filepath.Join(tmp, "tfplan")
	args := []string{"plan", "-input=false", "-no-color", "-lock-timeout=" + cmp.Or(opts.LockTimeout, defaultLockTimeout).String(), "-out=" + file}
	if opts.RefreshOnly {
		args = append(args, "-refresh-only")
	}
	if _, err := r.run(ctx, args...); err != nil {
		return nil, err
	}
	res, err := r.run(ctx, "show", "-json", file)
	if err != nil {
		return nil, err
	}
	defer clear(res.Stdout)
	if len(res.Stdout) >= execx.MaxOutput {
		return nil, errdefs.Newf(errdefs.KindFailedPrecondition, "the plan is larger than %d MiB", execx.MaxOutput>>20)
	}
	return ParsePlan(res.Stdout, opts.RefreshOnly)
}

// check verifies that Dir holds a configuration, so a wrong directory gets a
// clear message instead of an empty plan.
func (r Runner) check() error {
	entries, err := os.ReadDir(r.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return errdefs.Newf(errdefs.KindNotFound, "directory %s does not exist", r.Dir)
	}
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(entries, isConfigFile) {
		return errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "%s has no OpenTofu or Terraform files", r.Dir),
			"pass the project directory, for example 'hangar iac plan infra'")
	}
	return nil
}

func isConfigFile(e fs.DirEntry) bool {
	if e.IsDir() {
		return false
	}
	name := strings.TrimSuffix(e.Name(), ".json")
	return strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tofu")
}

func (r Runner) run(ctx context.Context, args ...string) (execx.Result, error) {
	res, err := r.Exec.Run(ctx, execx.Cmd{Name: r.Tool, Args: args, Dir: r.Dir, Env: automationEnv, GracePeriod: gracePeriod})
	var ee *execx.ExitError
	switch {
	case err == nil:
		return res, nil
	case errdefs.IsNotFound(err):
		return res, errdefs.WithHint(err, InstallHint(r.Tool))
	case !errors.As(err, &ee):
		return res, err
	}
	out := bytes.TrimSpace(ee.Result.Stderr)
	if len(out) == 0 {
		out = bytes.TrimSpace(ee.Result.Stdout)
	}
	msg := fmt.Sprintf("%s %s failed:\n%s", r.Tool, args[0], lastLines(string(out), failureLines))
	switch {
	case bytes.Contains(out, []byte(filepath.Base(r.Tool)+" init")):
		// Only the tool knows whether init is needed: projects that use
		// built-in providers alone have nothing to initialize.
		return res, errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, msg), fmt.Sprintf("run '%s init' in %s", r.Tool, r.Dir))
	case bytes.Contains(out, []byte("connection refused")):
		return res, errdefs.WithHint(errors.New(msg), "is the lab running? Check with 'hangar status'")
	}
	return res, errors.New(msg)
}

// lastLines returns the last n lines of s.
func lastLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return "…\n" + strings.Join(lines[len(lines)-n:], "\n")
}
