package iac

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// nasty strings that HCL would otherwise interpret.
var nasty = []string{
	"",
	"plain",
	`C:\Users\a "quoted"`,
	"${HOME} and %{ if true }x%{ endif }",
	"$${already} %%{escaped}",
	"$$ trailing $",
	"%",
	"tab\tnew\nline\r\x01\x7f",
	"üñíçødé ✈",
}

func TestHCLString(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":         `""`,
		`a"b\c`:    `"a\"b\\c"`,
		"${x}":     `"$${x}"`,
		"%{x}":     `"%%{x}"`,
		"$${x}":    `"$$${x}"`,
		"$ %":      `"$ %"`,
		"a\nb\x01": `"a\nb\u0001"`,
	} {
		if got := hclString(in); got != want {
			t.Errorf("hclString(%q) = %s, want %s", in, got, want)
		}
	}
}

// tool returns an installed OpenTofu or Terraform, or skips the test.
func tool(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("runs OpenTofu/Terraform")
	}
	for _, name := range Tools {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skip("neither tofu nor terraform is installed")
	return ""
}

func run(t *testing.T, dir, bin string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CHECKPOINT_DISABLE=1", "TF_IN_AUTOMATION=1")
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			t.Fatalf("%s %s: %v\n%s%s", filepath.Base(bin), strings.Join(args, " "), err, out, ee.Stderr)
		}
		t.Fatalf("%s %s: %v", filepath.Base(bin), strings.Join(args, " "), err)
	}
	return out
}

// TestHCLStringRoundTrip has the real HCL parser read every literal back.
func TestHCLStringRoundTrip(t *testing.T) {
	t.Parallel()
	bin := tool(t)
	dir := t.TempDir()
	lits := make([]string, len(nasty))
	for i, s := range nasty {
		lits[i] = hclString(s)
	}
	cfg := "output \"values\" {\n  value = [\n    " + strings.Join(lits, ",\n    ") + ",\n  ]\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, dir, bin, "init", "-input=false", "-no-color")
	run(t, dir, bin, "apply", "-auto-approve", "-input=false", "-no-color")
	var got []string
	if err := json.Unmarshal(run(t, dir, bin, "output", "-json", "values"), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, nasty) {
		for i := range nasty {
			if i >= len(got) || got[i] != nasty[i] {
				t.Errorf("literal %s read back as %q, want %q", lits[i], got[min(i, len(got)-1)], nasty[i])
			}
		}
	}
}

func project() Project {
	return Project{
		Name: "infra", Lab: "dev", Domain: "hangar.localhost", HTTPSPort: 8443,
		Kubeconfig: `/Users/me/odd "dir" ${x}/kubeconfig`, Tool: "terraform",
	}
}

func TestScaffold(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "infra")
	written, err := Scaffold(dir, project(), false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".gitignore", "README.md", "main.tf", "providers.tf", "variables.tf", "versions.tf"}
	if !slices.Equal(written, want) {
		t.Fatalf("written = %v", written)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	quoted := `"/Users/me/odd \"dir\" $${x}/kubeconfig"`
	for file, wants := range map[string][]string{
		"versions.tf":  {`secret_suffix = "infra"`, `namespace     = "default"`, "config_path   = " + quoted},
		"variables.tf": {"default     = " + quoted, `default     = "dev"`, `default     = "hangar.localhost"`, "default     = 8443"},
		"main.tf":      {`"app.kubernetes.io/managed-by" = "terraform"`, "Deployed by terraform into lab ${var.lab}"},
		"README.md":    {"terraform apply", "https://infra.hangar.localhost:8443", "tfstate-default-infra"},
	} {
		got := read(file)
		for _, w := range wants {
			if !strings.Contains(got, w) {
				t.Errorf("%s lacks %s:\n%s", file, w, got)
			}
		}
	}

	// Existing files are kept unless forced.
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte("# mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Scaffold(dir, project(), false)
	if !errdefs.Is(err, errdefs.KindAlreadyExists) || !strings.Contains(err.Error(), ".gitignore, README.md, main.tf") {
		t.Fatalf("existing files = %v", err)
	}
	if read("main.tf") != "# mine\n" {
		t.Fatal("a refused scaffold must not write anything")
	}
	if _, err := Scaffold(dir, project(), true); err != nil || read("main.tf") == "# mine\n" {
		t.Fatalf("force = %v", err)
	}

	// On port 443 the URL has no port.
	p := project()
	p.HTTPSPort, p.Tool = 443, ""
	other := filepath.Join(t.TempDir(), "other")
	if _, err := Scaffold(other, p, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(other, "README.md"))
	if !strings.Contains(string(b), "https://infra.hangar.localhost.\n") || !strings.Contains(string(b), "tofu apply") {
		t.Errorf("README for port 443 and the default tool:\n%s", b)
	}
}

// TestScaffoldIsValidHCL checks the generated files parse and are formatted.
func TestScaffoldIsValidHCL(t *testing.T) {
	t.Parallel()
	bin := tool(t)
	dir := t.TempDir()
	if _, err := Scaffold(dir, project(), false); err != nil {
		t.Fatal(err)
	}
	run(t, dir, bin, "fmt", "-check", "-diff", "-no-color")
}

func TestScaffoldValidates(t *testing.T) {
	t.Parallel()
	p := Project{Name: "My_Infra", Lab: "dev", Domain: "bad domain", HTTPSPort: 0, Kubeconfig: "relative/kubeconfig", Tool: "pulumi"}
	_, err := Scaffold(t.TempDir(), p, false)
	if !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{`project name "My_Infra"`, `lab domain "bad domain"`, "port 0", "not an absolute path", `tool "pulumi"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q:\n%v", want, err)
		}
	}
}

func TestDetectTool(t *testing.T) {
	t.Parallel()
	have := func(names ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			if slices.Contains(names, n) {
				return "/bin/" + n, nil
			}
			return "", exec.ErrNotFound
		}
	}
	for _, tc := range []struct {
		installed []string
		want      string
	}{{nil, ""}, {[]string{"terraform"}, "terraform"}, {[]string{"terraform", "tofu"}, "tofu"}} {
		if got := DetectTool(have(tc.installed...)); got != tc.want {
			t.Errorf("DetectTool(%v) = %q, want %q", tc.installed, got, tc.want)
		}
	}
}
