package iac

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/execx"
)

// planJSON exercises every action, drift, outputs and secrets that must not
// leak into the summary.
const planJSON = `{
  "format_version": "1.2",
  "terraform_version": "1.5.7",
  "resource_drift": [
    {"address": "kubernetes_config_map_v1.settings", "mode": "managed", "type": "kubernetes_config_map_v1",
     "change": {"actions": ["update"], "before": {"data": {"message": "old"}, "id": "x"}, "after": {"data": {"message": "edited by hand"}, "id": "x"}}},
    {"address": "kubernetes_namespace_v1.gone", "mode": "managed", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["delete"], "before": {"id": "gone"}, "after": null}},
    {"address": "kubernetes_namespace_v1.labelled", "mode": "managed", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["update"], "before": {"id": "l", "labels": {}}, "after": {"id": "l", "labels": {"team": "a"}}}},
    {"address": "kubernetes_config_map_v1.noise", "mode": "managed", "type": "kubernetes_config_map_v1",
     "change": {"actions": ["update"], "before": {"binary_data": null, "metadata": [{"labels": null, "name": "n"}]},
       "after": {"binary_data": {}, "metadata": [{"labels": {}, "name": "n"}]}}}
  ],
  "relevant_attributes": [
    {"resource": "kubernetes_config_map_v1.settings", "attribute": ["data", "message"]},
    {"resource": "kubernetes_config_map_v1.noise", "attribute": []}
  ],
  "resource_changes": [
    {"address": "data.kubernetes_namespace_v1.default", "mode": "data", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["read"], "before": null, "after": {}}},
    {"address": "helm_release.podinfo", "mode": "managed", "type": "helm_release", "action_reason": "replace_because_cannot_update",
     "change": {"actions": ["delete", "create"],
       "before": {"chart": "podinfo", "name": "podinfo", "values": ["password: hunter2"]},
       "after": {"chart": "podinfo", "name": "podinfo2", "values": ["password: hunter2"], "metadata": null},
       "after_unknown": {"metadata": true, "values": [false]}}},
    {"address": "kubernetes_config_map_v1.settings", "mode": "managed", "type": "kubernetes_config_map_v1",
     "change": {"actions": ["update"], "before": {"data": {"message": "edited by hand"}, "id": "x"},
       "after": {"data": {"message": "s3cr3t-value"}, "id": "x"}, "after_unknown": {"data": {}}}},
    {"address": "kubernetes_namespace_v1.new", "mode": "managed", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["create"], "before": null, "after": {"id": null}, "after_unknown": {"id": true}}},
    {"address": "kubernetes_namespace_v1.old", "mode": "managed", "type": "kubernetes_namespace_v1", "action_reason": "delete_because_no_resource_config",
     "change": {"actions": ["delete"], "before": {"id": "old"}, "after": null}},
    {"address": "kubernetes_namespace_v1.same", "mode": "managed", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["no-op"], "before": {"id": "same"}, "after": {"id": "same"}}},
    {"address": "kubernetes_namespace_v1.renamed", "previous_address": "kubernetes_namespace_v1.before", "mode": "managed", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["no-op"], "before": {"id": "r"}, "after": {"id": "r"}}},
    {"address": "kubernetes_namespace_v1.adopted", "mode": "managed", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["no-op"], "before": {"id": "a"}, "after": {"id": "a"}, "importing": {"id": "adopted"}}},
    {"address": "kubernetes_namespace_v1.adopted2", "mode": "managed", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["update"], "before": {"id": "a2", "labels": null}, "after": {"id": "a2", "labels": {"x": "y"}}, "importing": {"id": "adopted2"}}},
    {"address": "kubernetes_namespace_v1.dropped", "mode": "managed", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["forget"], "before": {"id": "d"}, "after": null}},
    {"address": "kubernetes_namespace_v1.future", "mode": "managed", "type": "kubernetes_namespace_v1",
     "change": {"actions": ["create", "forget"], "before": null, "after": {}}}
  ],
  "output_changes": {
    "url": {"actions": ["update"], "before": "a", "after": "b"},
    "same": {"actions": ["no-op"], "before": "a", "after": "a"},
    "added": {"actions": ["create"], "before": null, "after": "x"}
  },
  "prior_state": {"values": {"root_module": {}}},
  "configuration": {"root_module": {}}
}`

func TestParsePlan(t *testing.T) {
	t.Parallel()
	p, err := ParsePlan([]byte(planJSON), false)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Address: "helm_release.podinfo", Type: "helm_release", Action: ActionReplace, Reason: "replace because cannot update", Attributes: []string{"metadata", "name"}},
		{Address: "kubernetes_config_map_v1.settings", Type: "kubernetes_config_map_v1", Action: ActionUpdate, Attributes: []string{"data"}},
		{Address: "kubernetes_namespace_v1.new", Type: "kubernetes_namespace_v1", Action: ActionCreate},
		{Address: "kubernetes_namespace_v1.old", Type: "kubernetes_namespace_v1", Action: ActionDelete, Reason: "delete because no resource config"},
		{Address: "kubernetes_namespace_v1.renamed", PreviousAddress: "kubernetes_namespace_v1.before", Type: "kubernetes_namespace_v1", Action: ActionMove},
		{Address: "kubernetes_namespace_v1.adopted", Type: "kubernetes_namespace_v1", Action: ActionImport, Import: true},
		{Address: "kubernetes_namespace_v1.adopted2", Type: "kubernetes_namespace_v1", Action: ActionUpdate, Import: true, Attributes: []string{"labels"}},
		{Address: "kubernetes_namespace_v1.dropped", Type: "kubernetes_namespace_v1", Action: ActionForget},
		{Address: "kubernetes_namespace_v1.future", Type: "kubernetes_namespace_v1", Action: "create,forget"},
	}
	if len(p.Changes) != len(want) {
		t.Fatalf("changes = %+v", p.Changes)
	}
	for i := range want {
		if g, w := p.Changes[i], want[i]; g.Address != w.Address || g.PreviousAddress != w.PreviousAddress || g.Type != w.Type ||
			g.Action != w.Action || g.Reason != w.Reason || g.Import != w.Import || !slices.Equal(g.Attributes, w.Attributes) {
			t.Errorf("change %d = %+v\n want %+v", i, g, w)
		}
	}
	// Drift that does not affect the plan (labelled) and normalization noise are left out.
	if len(p.Drift) != 2 || p.Drift[0].Action != ActionUpdate || !slices.Equal(p.Drift[0].Attributes, []string{"data"}) ||
		p.Drift[1].Action != ActionDelete || p.Drift[1].Address != "kubernetes_namespace_v1.gone" {
		t.Errorf("drift = %+v", p.Drift)
	}
	if !slices.Equal(p.Outputs, []string{"added", "url"}) || p.Version != "1.5.7" || !p.HasChanges() {
		t.Errorf("outputs = %v, version = %q, changed = %v", p.Outputs, p.Version, p.HasChanges())
	}
	if got, want := p.Counts(), (Counts{Import: 2, Add: 2, Change: 3, Destroy: 2, Forget: 1}); got != want {
		t.Errorf("counts = %+v, want %+v", got, want)
	}
	if got := p.Changes[8].Action.Symbol(); got != "?" {
		t.Errorf("unknown action symbol = %q", got)
	}

	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"hunter2", "s3cr3t-value", "edited by hand", "adopted2\"}"} {
		if strings.Contains(string(out), secret) {
			t.Errorf("the summary leaks %q: %s", secret, out)
		}
	}
}

func TestParsePlanRefreshOnly(t *testing.T) {
	t.Parallel()
	p, err := ParsePlan([]byte(planJSON), true)
	if err != nil {
		t.Fatal(err)
	}
	var drifted []string
	for _, d := range p.Drift {
		drifted = append(drifted, d.Address+":"+strings.Join(d.Attributes, ","))
	}
	// All real drift, relevant or not, but still no normalization noise.
	if want := []string{"kubernetes_config_map_v1.settings:data", "kubernetes_namespace_v1.gone:", "kubernetes_namespace_v1.labelled:labels"}; !slices.Equal(drifted, want) {
		t.Errorf("drift = %v, want %v", drifted, want)
	}
	if !p.RefreshOnly || !p.HasChanges() {
		t.Errorf("a refresh-only plan with drift has changes: %+v", p)
	}
}

func TestParsePlanEmptyAndDrift(t *testing.T) {
	t.Parallel()
	in := []byte(`{"format_version": "1.2", "terraform_version": "1.9.0",
	  "resource_drift": [{"address": "a.b", "mode": "managed", "type": "a", "change": {"actions": ["update"], "before": {"x": 1}, "after": {"x": 2}}}],
	  "resource_changes": [
	    {"address": "a.b", "mode": "managed", "type": "a", "change": {"actions": ["no-op"]}},
	    {"address": "a.c", "mode": "managed", "type": "a", "change": {"actions": ["update"], "before": {"t": null}, "after": {"t": {}}}}
	  ],
	  "relevant_attributes": [{"resource": "a.b", "attribute": ["x"]}],
	  "output_changes": {"o": {"actions": ["no-op"]}}}`)
	p, err := ParsePlan(in, false)
	if err != nil {
		t.Fatal(err)
	}
	// A planned update that is only null versus empty still names the attribute.
	if len(p.Changes) != 1 || !slices.Equal(p.Changes[0].Attributes, []string{"t"}) || len(p.Drift) != 1 {
		t.Fatalf("plan = %+v", p)
	}

	p, err = ParsePlan([]byte(`{"format_version": "1.0", "resource_changes": [{"address": "a.b", "mode": "managed", "type": "a", "change": {"actions": ["no-op"]}}]}`), false)
	if err != nil || p.HasChanges() || p.Counts() != (Counts{}) {
		t.Fatalf("plan without changes = %+v, %v", p, err)
	}
	if b, _ := json.Marshal(p); !strings.Contains(string(b), `"changes":[]`) || !strings.Contains(string(b), `"drift":[]`) {
		t.Errorf("empty lists must encode as [] for scripts: %s", b)
	}

	for in, kind := range map[string]errdefs.Kind{
		`{"format_version": "2.0"}`: errdefs.KindFailedPrecondition,
		`{}`:                        errdefs.KindFailedPrecondition,
		`not json`:                  errdefs.KindUnknown,
	} {
		if _, err := ParsePlan([]byte(in), false); err == nil || errdefs.KindOf(err) != kind {
			t.Errorf("ParsePlan(%s) = %v, want kind %v", in, err, kind)
		}
	}
}

func TestChangedAttributes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		before, after, unknown string
		want, exact            []string
	}{
		{`{"a": 1, "b": [1]}`, `{"a": 1, "b": [2]}`, ``, []string{"b"}, []string{"b"}},
		{`{"a": 1, "gone": "x"}`, `{"a": 1, "new": "y"}`, `null`, []string{"gone", "new"}, []string{"gone", "new"}},
		{`{"a": 1, "b": null}`, `{"a": 1}`, `{}`, nil, nil},
		{`{"a": 1}`, `{"a": 1, "c": null}`, `{"c": {"nested": [false, true]}, "a": false}`, []string{"c"}, []string{"c"}},
		{`{"a": 1}`, `{"a": 1}`, `{"a": {"true": false}}`, nil, nil},
		{`null`, `{"a": 1}`, ``, []string{"a"}, []string{"a"}},
		{`"scalar"`, `{"a": 1}`, ``, nil, nil},
		// Null and empty collections are equal at any depth, unless exact.
		{`{"m": null, "l": [{"x": null, "y": 1}]}`, `{"m": {}, "l": [{"x": [], "y": 1}]}`, ``, nil, []string{"l", "m"}},
		{`{"m": {"k": null}}`, `{"m": {}}`, ``, nil, []string{"m"}},
		{`{"m": {"k": ""}}`, `{"m": {}}`, ``, []string{"m"}, []string{"m"}},
		{`{"l": [1, 2]}`, `{"l": [1]}`, ``, []string{"l"}, []string{"l"}},
		{`{"s": "1"}`, `{"s": 1}`, ``, []string{"s"}, []string{"s"}},
	} {
		for _, exact := range []bool{false, true} {
			want := tc.want
			if exact {
				want = tc.exact
			}
			got := changedAttributes(json.RawMessage(tc.before), json.RawMessage(tc.after), json.RawMessage(tc.unknown), exact)
			if !slices.Equal(got, want) {
				t.Errorf("changedAttributes(%s, %s, %s, exact=%v) = %v, want %v", tc.before, tc.after, tc.unknown, exact, got, want)
			}
		}
	}
}

func TestProjectTool(t *testing.T) {
	t.Parallel()
	for lock, want := range map[string]string{
		`provider "registry.opentofu.org/hashicorp/kubernetes" {`:   "tofu",
		`provider "registry.terraform.io/hashicorp/kubernetes" {`:   "terraform",
		"# This file is maintained automatically by \"tofu init\".": "",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".terraform.lock.hcl"), []byte(lock+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := ProjectTool(dir); got != want {
			t.Errorf("ProjectTool(%s) = %q, want %q", lock, got, want)
		}
	}
	if got := ProjectTool(t.TempDir()); got != "" {
		t.Errorf("without a lock file = %q", got)
	}
}

type funcRunner func(ctx context.Context, cmd execx.Cmd) (execx.Result, error)

func (f funcRunner) Run(ctx context.Context, cmd execx.Cmd) (execx.Result, error) { return f(ctx, cmd) }

func (funcRunner) LookPath(name string) (string, error) { return "/bin/" + name, nil }

// initialized returns a project directory.
func initialized(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte("# empty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunnerPlan(t *testing.T) {
	t.Parallel()
	dir := initialized(t)
	var planFile string
	var calls []string
	exec := funcRunner(func(_ context.Context, cmd execx.Cmd) (execx.Result, error) {
		calls = append(calls, cmd.Args[0])
		if cmd.Name != "tofu" || cmd.Dir != dir || cmd.GracePeriod <= 0 || !slices.Contains(cmd.Env, "TF_IN_AUTOMATION=1") {
			t.Errorf("cmd = %+v", cmd)
		}
		switch cmd.Args[0] {
		case "plan":
			for _, want := range []string{"-input=false", "-no-color", "-lock-timeout=5s", "-refresh-only"} {
				if !slices.Contains(cmd.Args, want) {
					t.Errorf("plan args %v lack %s", cmd.Args, want)
				}
			}
			for _, a := range cmd.Args {
				if f, ok := strings.CutPrefix(a, "-out="); ok {
					planFile = f
				}
			}
			fi, err := os.Stat(filepath.Dir(planFile))
			if err != nil || fi.Mode().Perm() != 0o700 {
				t.Errorf("the plan directory must be private: %v, %v", fi, err)
			}
			return execx.Result{}, os.WriteFile(planFile, []byte("binary plan"), 0o600)
		case "show":
			if !slices.Equal(cmd.Args, []string{"show", "-json", planFile}) {
				t.Errorf("show args = %v", cmd.Args)
			}
			return execx.Result{Stdout: []byte(planJSON)}, nil
		}
		return execx.Result{}, errors.New("unexpected command")
	})
	p, err := Runner{Exec: exec, Tool: "tofu", Dir: dir}.Plan(t.Context(), PlanOptions{RefreshOnly: true, LockTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !p.RefreshOnly || len(p.Changes) != 9 || !slices.Equal(calls, []string{"plan", "show"}) {
		t.Fatalf("plan = %+v, calls = %v", p, calls)
	}
	if _, err := os.Stat(filepath.Dir(planFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the saved plan must be removed: %v", err)
	}
}

func TestRunnerPlanErrors(t *testing.T) {
	t.Parallel()
	fail := func(stderr string) funcRunner {
		return func(_ context.Context, cmd execx.Cmd) (execx.Result, error) {
			res := execx.Result{Stderr: []byte(stderr), ExitCode: 1}
			return res, &execx.ExitError{Cmd: cmd, Result: res}
		}
	}
	dir := initialized(t)
	_, err := Runner{Exec: fail("\nError: Kubernetes cluster unreachable: dial tcp 127.0.0.1:6443: connect: connection refused\n"), Tool: "tofu", Dir: dir}.
		Plan(t.Context(), PlanOptions{})
	if err == nil || !strings.Contains(err.Error(), "tofu plan failed:\nError: Kubernetes cluster unreachable") ||
		!slices.ContainsFunc(errdefs.Hints(err), func(h string) bool { return strings.Contains(h, "hangar status") }) {
		t.Fatalf("unreachable cluster = %v, hints %v", err, errdefs.Hints(err))
	}
	long := strings.Repeat("noise\n", 100) + "Error: the real problem"
	if _, err := (Runner{Exec: fail(long), Tool: "tofu", Dir: dir}).Plan(t.Context(), PlanOptions{}); err == nil ||
		!strings.HasSuffix(err.Error(), "Error: the real problem") || strings.Count(err.Error(), "noise") > failureLines {
		t.Fatalf("long failure = %v", err)
	}
	notFound := funcRunner(func(context.Context, execx.Cmd) (execx.Result, error) {
		return execx.Result{}, errdefs.New(errdefs.KindNotFound, "terraform not found in PATH")
	})
	if _, err := (Runner{Exec: notFound, Tool: "terraform", Dir: dir}).Plan(t.Context(), PlanOptions{}); !errdefs.IsNotFound(err) ||
		!slices.ContainsFunc(errdefs.Hints(err), func(h string) bool { return strings.Contains(h, "hashicorp/tap/terraform") }) {
		t.Fatalf("missing tool = %v", err)
	}

	_, err = Runner{Exec: fail("\nError: Backend initialization required, please run \"tofu init\"\n"), Tool: "/opt/bin/tofu", Dir: dir}.
		Plan(t.Context(), PlanOptions{})
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || !slices.Contains(errdefs.Hints(err), "run '/opt/bin/tofu init' in "+dir) {
		t.Fatalf("uninitialized project = %v, hints %v", err, errdefs.Hints(err))
	}

	never := funcRunner(func(context.Context, execx.Cmd) (execx.Result, error) {
		t.Error("the tool must not run")
		return execx.Result{}, nil
	})
	empty := t.TempDir()
	for _, tc := range []struct {
		dir  string
		kind errdefs.Kind
		hint string
	}{
		{filepath.Join(empty, "missing"), errdefs.KindNotFound, ""},
		{empty, errdefs.KindInvalidArgument, "hangar iac plan infra"},
	} {
		_, err := Runner{Exec: never, Tool: "tofu", Dir: tc.dir}.Plan(t.Context(), PlanOptions{})
		hinted := slices.ContainsFunc(errdefs.Hints(err), func(h string) bool { return strings.Contains(h, tc.hint) })
		if errdefs.KindOf(err) != tc.kind || (tc.hint != "" && !hinted) {
			t.Errorf("Plan(%s) = %v (hints %v), want %v", tc.dir, err, errdefs.Hints(err), tc.kind)
		}
	}
}

// TestRunnerPlanReal plans with the installed tool, using only the built-in
// terraform_data resource so it needs no network.
func TestRunnerPlanReal(t *testing.T) {
	t.Parallel()
	bin := tool(t)
	dir := t.TempDir()
	write := func(value string) {
		cfg := `variable "v" {
  default = "` + value + `"
}

resource "terraform_data" "a" {
  input = var.v
}

output "o" {
  value = terraform_data.a.output
}
`
		if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	run(t, dir, bin, "init", "-input=false", "-no-color")
	r := Runner{Exec: execx.OS{}, Tool: bin, Dir: dir}

	p, err := r.Plan(t.Context(), PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Changes) != 1 || p.Changes[0].Address != "terraform_data.a" || p.Changes[0].Action != ActionCreate ||
		!slices.Equal(p.Outputs, []string{"o"}) || p.Counts().Add != 1 || p.Version == "" {
		t.Fatalf("first plan = %+v", p)
	}
	run(t, dir, bin, "apply", "-auto-approve", "-input=false", "-no-color")
	if p, err = r.Plan(t.Context(), PlanOptions{}); err != nil || p.HasChanges() {
		t.Fatalf("plan after apply = %+v, %v", p, err)
	}

	write("two")
	if p, err = r.Plan(t.Context(), PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(p.Changes) != 1 || p.Changes[0].Action != ActionUpdate || !slices.Contains(p.Changes[0].Attributes, "input") {
		t.Fatalf("plan after a config change = %+v", p)
	}
	if p, err = r.Plan(t.Context(), PlanOptions{RefreshOnly: true}); err != nil || p.HasChanges() || !p.RefreshOnly {
		t.Fatalf("refresh-only plan = %+v, %v", p, err)
	}
}
