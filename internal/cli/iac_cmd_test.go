package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/iac"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/store"
)

// seedLabs stores lab records in a fresh HANGAR_HOME and returns its env.
func seedLabs(t *testing.T, recs ...lab.Record) map[string]string {
	t.Helper()
	env := map[string]string{"HANGAR_HOME": t.TempDir()}
	paths, err := config.ResolvePaths(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if err := paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), paths.DBFile(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for i := range recs {
		if err := lab.NewStore(db).Put(context.Background(), recs[i]); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func TestIaCInit(t *testing.T) {
	t.Parallel()
	env := seedLabs(t,
		lab.Record{Name: "dev", Spec: blueprint.New("dev"), Kubeconfig: "/state/labs/dev/kubeconfig", HTTPSPort: 8443, Status: lab.StatusReady},
		lab.Record{Name: "fresh", Spec: blueprint.New("fresh"), Status: lab.StatusCreating},
	)
	dir := filepath.Join(t.TempDir(), "platform")
	r := runCLI(t, env, "--lab", "dev", "iac", "init", dir, "--tool", "terraform")
	if r.code != 0 || !strings.Contains(r.stdout, "Wrote "+dir+" for lab dev") || !strings.Contains(r.stdout, "terraform init && terraform apply") {
		t.Fatalf("iac init = %+v", r)
	}
	vars, err := os.ReadFile(filepath.Join(dir, "variables.tf"))
	if err != nil || !strings.Contains(string(vars), `"/state/labs/dev/kubeconfig"`) || !strings.Contains(string(vars), `default     = "platform"`) {
		t.Fatalf("variables.tf = %s, %v", vars, err)
	}
	if r := runCLI(t, env, "--lab", "dev", "iac", "init", dir); r.code == 0 || !strings.Contains(r.stderr, "--force") {
		t.Fatalf("existing project = %+v", r)
	}

	bad := filepath.Join(t.TempDir(), "My_Infra")
	if r := runCLI(t, env, "--lab", "dev", "iac", "init", bad); r.code != 2 || !strings.Contains(r.stderr, "--name") {
		t.Fatalf("derived invalid name = %+v", r)
	}
	if r := runCLI(t, env, "--lab", "dev", "iac", "init", bad, "--name", "infra"); r.code != 0 {
		t.Fatalf("explicit name = %+v", r)
	}
	if r := runCLI(t, env, "--lab", "dev", "iac", "init", t.TempDir(), "--tool", "pulumi"); r.code != 2 {
		t.Fatalf("unknown tool = %+v", r)
	}
	if r := runCLI(t, env, "--lab", "fresh", "iac", "init", t.TempDir()); r.code == 0 || !strings.Contains(r.stderr, "hangar up") {
		t.Fatalf("lab without a cluster = %+v", r)
	}
	if r := runCLI(t, env, "--lab", "nope", "iac", "init", t.TempDir()); r.code == 0 {
		t.Fatalf("unknown lab = %+v", r)
	}
}

func TestIaCPlan(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HANGAR_HOME": t.TempDir()}
	empty := t.TempDir()
	if r := runCLI(t, env, "iac", "plan", empty, "--tool", "tofu"); r.code != 2 || !strings.Contains(r.stderr, "no OpenTofu or Terraform files") {
		t.Fatalf("empty directory = %+v", r)
	}
	if r := runCLI(t, env, "iac", "plan", empty, "--tool", "pulumi"); r.code != 2 {
		t.Fatalf("unknown tool = %+v", r)
	}

	if testing.Short() {
		t.Skip("runs OpenTofu/Terraform")
	}
	bin := iac.DetectTool(exec.LookPath)
	if bin == "" {
		t.Skip("neither tofu nor terraform is installed")
	}
	dir := t.TempDir()
	cfg := "resource \"terraform_data\" \"a\" {\n  input = \"one\"\n}\n\noutput \"o\" {\n  value = terraform_data.a.output\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	tf := func(args ...string) {
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CHECKPOINT_DISABLE=1", "TF_IN_AUTOMATION=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", bin, args, err, out)
		}
	}
	tf("init", "-input=false", "-no-color")

	r := runCLI(t, env, "iac", "plan", dir, "--exit-code")
	if r.code != 4 || !strings.Contains(r.stdout, "Plan: 1 to add, 0 to change, 0 to destroy") ||
		!strings.Contains(r.stdout, "terraform_data.a") || !strings.Contains(r.stdout, "Outputs that change: o") {
		t.Fatalf("plan with changes = %+v", r)
	}
	r = runCLI(t, env, "-o", "json", "iac", "plan", dir)
	var view struct {
		Changed bool
		Summary iac.Counts
		Changes []iac.Change
	}
	if err := json.Unmarshal([]byte(r.stdout), &view); r.code != 0 || err != nil || !view.Changed || view.Summary.Add != 1 ||
		len(view.Changes) != 1 || view.Changes[0].Action != iac.ActionCreate {
		t.Fatalf("json plan = %+v (%v)", r, err)
	}

	tf("apply", "-auto-approve", "-input=false", "-no-color")
	if r := runCLI(t, env, "iac", "plan", dir, "--exit-code"); r.code != 0 || !strings.Contains(r.stdout, "No changes") {
		t.Fatalf("plan without changes = %+v", r)
	}
	if r := runCLI(t, env, "iac", "plan", dir, "--refresh-only"); r.code != 0 || !strings.Contains(r.stdout, "No drift") {
		t.Fatalf("refresh-only plan = %+v", r)
	}
}
