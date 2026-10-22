package blueprint

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

const fullExample = `
apiVersion: hangar/v1alpha1
kind: Lab
metadata:
  name: work-like
  description: Mirrors the platform at work
spec:
  provider: kind
  kubernetesVersion: v1.35.2
  nodes: {controlPlanes: 1, workers: 2}
  domain: Hangar.Localhost.
  ports: {http: 8080, https: 8443}
  profiles: [gitops, observability, ocp-like]
  modules:
    istio: {enabled: true}
    argocd:
      version: 9.4.1
      values:
        server: {replicas: 2}
    chaos-mesh: {enabled: false}
  budget: {cpus: 8, memory: 16Gi}
`

func TestParseFullExample(t *testing.T) {
	t.Parallel()
	lab, err := Parse([]byte(fullExample))
	if err != nil {
		t.Fatal(err)
	}
	s := lab.Spec
	if lab.Metadata.Name != "work-like" || s.Nodes.Workers != 2 || s.Ports.HTTPS != 8443 || len(s.Profiles) != 3 {
		t.Fatalf("lab = %+v", lab)
	}
	if s.Domain != "hangar.localhost" {
		t.Fatalf("domain must be normalized, got %q", s.Domain)
	}
	if on, set := lab.ModuleEnabled("istio"); !on || !set {
		t.Fatal("istio should be explicitly enabled")
	}
	if on, set := lab.ModuleEnabled("chaos-mesh"); on || !set {
		t.Fatal("chaos-mesh should be explicitly disabled")
	}
	if _, set := lab.ModuleEnabled("argocd"); set {
		t.Fatal("argocd has no enable override")
	}
	if got := s.Modules["argocd"].Values["server"].(map[string]any)["replicas"]; got != float64(2) {
		t.Fatalf("values = %#v", s.Modules["argocd"].Values)
	}
	if lab.BudgetMemoryBytes() != 16<<30 || lab.ClusterName() != "hangar-work-like" {
		t.Fatalf("budget = %d, cluster = %s", lab.BudgetMemoryBytes(), lab.ClusterName())
	}
}

func TestParseMinimalAppliesDefaults(t *testing.T) {
	t.Parallel()
	lab, err := Parse([]byte("apiVersion: hangar/v1alpha1\nkind: Lab\nmetadata: {name: dev}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := Spec{Provider: ProviderKind, Nodes: Nodes{ControlPlanes: 1}, Domain: DefaultDomain}
	if !reflect.DeepEqual(lab.Spec, want) {
		t.Fatalf("spec = %+v, want %+v", lab.Spec, want)
	}
}

func TestParseRejectsBadInput(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"empty":           "  \n",
		"unknown field":   "apiVersion: hangar/v1alpha1\nkind: Lab\nmetadata: {name: dev}\nspec: {workerz: 2}\n",
		"duplicate field": "apiVersion: hangar/v1alpha1\nkind: Lab\nmetadata: {name: dev}\nmetadata: {name: x}\n",
		"not yaml":        "{{{",
		"wrong type":      "apiVersion: hangar/v1alpha1\nkind: Lab\nmetadata: {name: dev}\nspec: {nodes: {workers: many}}\n",
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := Parse([]byte(in)); !errdefs.Is(err, errdefs.KindInvalidArgument) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	if _, err := Parse(bytes.Repeat([]byte("#"), MaxBlueprintSize+1)); err == nil {
		t.Fatal("oversized input must be rejected")
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	t.Parallel()
	in := `
apiVersion: hangar/v2
kind: Cluster
metadata: {name: Bad_Name}
spec:
  provider: minikube
  kubernetesVersion: latest
  nodes: {controlPlanes: 2, workers: 11}
  domain: example.com
  ports: {http: 70000, https: 70000}
  profiles: [gitops, gitops, "Not Valid"]
  modules:
    argocd: {enabled: false, version: "1.0"}
  budget: {cpus: -1, memory: lots}
`
	_, err := Parse([]byte(in))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{
		"apiVersion", "kind:", "metadata.name", "spec.provider", "spec.kubernetesVersion",
		"spec.nodes.controlPlanes", "spec.nodes.workers", "spec.domain", "spec.ports.http", "spec.ports.https",
		"spec.ports: http and https", "duplicate profile", "spec.profiles[2]", "spec.modules.argocd", "spec.budget.cpus", "spec.budget.memory",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestCRCConstraints(t *testing.T) {
	t.Parallel()
	lab := New("ocp")
	lab.Spec.Provider = ProviderCRC
	if err := lab.Validate(); err == nil || !strings.Contains(err.Error(), "single-node") {
		t.Fatalf("crc with workers must fail: %v", err)
	}
	lab.Spec.Nodes.Workers = 0
	if err := lab.Validate(); err != nil {
		t.Fatalf("single-node crc must pass: %v", err)
	}
}

func TestNameLimits(t *testing.T) {
	t.Parallel()
	for name, ok := range map[string]bool{
		"dev": true, "a": true, "a-b-c": true, strings.Repeat("a", 40): true,
		strings.Repeat("a", 41): false, "-dev": false, "dev-": false, "Dev": false, "d.e.v": false,
	} {
		lab := New(name)
		if err := lab.Validate(); (err == nil) != ok {
			t.Errorf("name %q: err = %v, want ok = %v", name, err, ok)
		}
	}
}

func TestWriteLoadRoundTrip(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), DefaultFile)
	lab := New("dev", "gitops", "observability")
	on := true
	lab.Spec.Modules = map[string]ModuleConfig{"istio": {Enabled: &on}}
	if err := Write(path, lab, false); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(data), "# yaml-language-server: $schema="+SchemaURL) {
		t.Fatalf("missing schema modeline:\n%s", data)
	}
	if strings.Contains(string(data), "description") || strings.Contains(string(data), "budget") {
		t.Fatalf("empty optional fields must be omitted:\n%s", data)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, lab) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, lab)
	}
	if err := Write(path, lab, false); !errdefs.Is(err, errdefs.KindAlreadyExists) {
		t.Fatalf("overwrite without force: %v", err)
	}
	if err := Write(path, lab, true); err != nil {
		t.Fatalf("overwrite with force: %v", err)
	}
}

func TestZeroWorkersRoundTrip(t *testing.T) {
	t.Parallel()
	lab := New("single")
	lab.Spec.Nodes.Workers = 0
	data, err := Marshal(lab)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(data)
	if err != nil || got.Spec.Nodes.Workers != 0 {
		t.Fatalf("workers = %d, err = %v", got.Spec.Nodes.Workers, err)
	}
}

func TestLoadMissingFileHints(t *testing.T) {
	t.Parallel()
	_, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if !errdefs.IsNotFound(err) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("err = %v", err)
	}
}

func TestJSONSchema(t *testing.T) {
	t.Parallel()
	data, err := JSONSchema()
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		ID         string                     `json:"$id"`
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	if s.ID != SchemaURL || len(s.Required) != 3 || s.Properties["spec"] == nil {
		t.Fatalf("schema = %s", data)
	}
	for _, want := range []string{`"maxLength": 40`, `"enum": [`, `"uniqueItems": true`, `"additionalProperties": false`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("schema lacks %s", want)
		}
	}
}

func TestSchemaFileIsUpToDate(t *testing.T) {
	t.Parallel()
	want, err := JSONSchema()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join("..", "..", "schema", "v1alpha1", "lab.json"))
	if err != nil {
		t.Fatalf("%v (run 'go generate ./...')", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("schema/v1alpha1/lab.json is stale: run 'go generate ./...'")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(fullExample))
	f.Add([]byte("apiVersion: hangar/v1alpha1\nkind: Lab\nmetadata: {name: dev}\n"))
	f.Add([]byte("spec: {modules: {a: {values: {b: [1, {c: d}]}}}}"))
	f.Fuzz(func(t *testing.T, data []byte) {
		lab, err := Parse(data)
		if err != nil {
			return
		}
		// Anything accepted must survive a marshal/parse round trip unchanged.
		out, err := Marshal(lab)
		if err != nil {
			t.Fatalf("marshal accepted blueprint: %v", err)
		}
		again, err := Parse(out)
		if err != nil {
			t.Fatalf("re-parse: %v\n%s", err, out)
		}
		if !reflect.DeepEqual(normalize(t, lab), normalize(t, again)) {
			t.Fatalf("round trip changed the blueprint:\n%+v\n%+v", lab, again)
		}
	})
}

// normalize compares through JSON so numeric types inside free-form values match.
func normalize(t *testing.T, lab Lab) map[string]any {
	t.Helper()
	b, err := json.Marshal(lab)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestGitSource(t *testing.T) {
	t.Parallel()
	ok, err := Parse([]byte(`apiVersion: hangar/v1alpha1
kind: Lab
metadata: {name: dev}
spec:
  profiles: [gitops]
  git:
    provider: github
    url: https://github.example.com
    repos: [platform/deploy, "https://github.example.com/platform/apps.git"]
`))
	if err != nil {
		t.Fatal(err)
	}
	repos, err := ok.Spec.Git.RepoRefs()
	if err != nil || !ok.Spec.Git.GitHub() || ok.Spec.Git.Web() != "https://github.example.com" || len(repos) != 2 || repos[1].CloneURL() != "https://github.example.com/platform/apps.git" {
		t.Fatalf("git = %+v, %v, %v", ok.Spec.Git, repos, err)
	}
	if out, err := Marshal(ok); err != nil || !strings.Contains(string(out), "provider: github") {
		t.Fatalf("marshal = %s, %v", out, err)
	}
	if def := New("x"); def.Spec.Git.GitHub() || def.Spec.Git.Web() != "https://github.com" {
		t.Fatalf("default git = %+v", def.Spec.Git)
	}

	for spec, want := range map[string]string{
		"{provider: gitlab}":                                  `spec.git.provider: "gitlab" must be gitea or github`,
		"{repos: [a/b]}":                                      "spec.git: url and repos are only used with provider github",
		"{provider: gitea, url: https://github.com}":          "spec.git: url and repos are only used with provider github",
		"{provider: github, url: http://github.com}":          "spec.git.url:",
		"{provider: github, url: https://x.io/ghe}":           "has a path",
		"{provider: github, repos: [justname]}":               "spec.git.repos[0]:",
		"{provider: github, repos: [a/b, A/B]}":               "spec.git.repos[1]: duplicate repository A/B",
		"{provider: github, repos: [https://gitlab.com/a/b]}": "is not on https://github.com",
	} {
		_, err := Parse([]byte("apiVersion: hangar/v1alpha1\nkind: Lab\nmetadata: {name: dev}\nspec:\n  git: " + spec + "\n"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("git %s = %v; want %q", spec, err, want)
		}
	}
}
