package module

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func moduleYAML(name, deps string, extra string) string {
	return `apiVersion: hangar/v1alpha1
kind: Module
metadata: {name: ` + name + `, title: ` + name + `, description: test module, category: test}
spec:
  namespace: ` + name + `
  dependsOn: [` + deps + `]
  resources: {cpu: 100m, memory: 128Mi}
` + extra
}

const helmSpec = `  helm: {repo: "https://charts.example.com", chart: demo, version: 1.0.0, values: values.yaml}
`

func testCatalog() fstest.MapFS {
	return fstest.MapFS{
		"modules/gateway/module.yaml":      {Data: []byte(moduleYAML("gateway", "", helmSpec+"  endpoints:\n  - {name: ui, title: Gateway, host: gw, service: gw, port: 80}\n"))},
		"modules/gateway/values.yaml":      {Data: []byte("domain: {{ .Domain }}\nui: {{ url \"gw\" }}\nnested: {a: 1, b: [x]}\n")},
		"modules/cert-manager/module.yaml": {Data: []byte(moduleYAML("cert-manager", "", "  manifests:\n  - {file: issuer.yaml}\n"))},
		"modules/cert-manager/issuer.yaml": {Data: []byte("apiVersion: v1\nkind: Secret\nmetadata: {name: hangar-ca, namespace: {{ .Namespace }}}\ndata:\n  tls.crt: {{ b64enc .CA.CertPEM }}\n")},
		"modules/argocd/module.yaml":       {Data: []byte(moduleYAML("argocd", "gateway, cert-manager", helmSpec))},
		"modules/argocd/values.yaml":       {Data: []byte("server: {url: {{ url \"argocd\" }}}\n{{- if has \"prometheus\" }}\nmetrics: {enabled: true}\n{{- end }}\n")},
		"modules/rollouts/module.yaml":     {Data: []byte(moduleYAML("rollouts", "argocd", helmSpec))},
		"modules/rollouts/values.yaml":     {Data: []byte("{}\n")},
		"modules/prometheus/module.yaml":   {Data: []byte(moduleYAML("prometheus", "", helmSpec+"  providers: [kind]\n"))},
		"modules/prometheus/values.yaml":   {Data: []byte("{}\n")},
		"profiles/base.yaml":               {Data: []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: base, title: Base, description: always}\nspec: {modules: [gateway, cert-manager]}\n")},
		"profiles/gitops.yaml":             {Data: []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: gitops, title: GitOps, description: gitops}\nspec: {modules: [rollouts]}\n")},
		"profiles/observability.yaml":      {Data: []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: observability, title: Obs, description: obs}\nspec: {modules: [prometheus]}\n")},
	}
}

func mustLoad(t *testing.T, fsys fstest.MapFS) *Catalog {
	t.Helper()
	c, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoadCatalog(t *testing.T) {
	t.Parallel()
	c := mustLoad(t, testCatalog())
	if len(c.Modules()) != 5 || len(c.Profiles()) != 3 || c.Profiles()[0].Metadata.Name != BaseProfile {
		t.Fatalf("modules = %d, profiles = %d", len(c.Modules()), len(c.Profiles()))
	}
	if got := c.ProfilesOf("gateway"); !slices.Equal(got, []string{"base"}) {
		t.Fatalf("ProfilesOf = %v", got)
	}
	m, err := c.Module("argocd")
	if err != nil || m.Dir != "modules/argocd" || m.Version() != "1.0.0" || m.Timeout() != DefaultTimeout || m.ReleaseName() != "argocd" {
		t.Fatalf("argocd = %+v, %v", m, err)
	}
	_, err = c.Module("argo-cd")
	if !errdefs.IsNotFound(err) || !strings.Contains(strings.Join(errdefs.Hints(err), " "), `"argocd"`) {
		t.Fatalf("suggestion missing: %v %v", err, errdefs.Hints(err))
	}
}

func TestLoadRejectsBrokenCatalogs(t *testing.T) {
	t.Parallel()
	cases := map[string]func(fstest.MapFS){
		"unknown dependency": func(f fstest.MapFS) {
			f["modules/argocd/module.yaml"] = &fstest.MapFile{Data: []byte(moduleYAML("argocd", "gateway, vault", helmSpec))}
		},
		"cycle": func(f fstest.MapFS) {
			f["modules/gateway/module.yaml"] = &fstest.MapFile{Data: []byte(moduleYAML("gateway", "rollouts", helmSpec))}
		},
		"missing values file": func(f fstest.MapFS) { delete(f, "modules/argocd/values.yaml") },
		"no base profile":     func(f fstest.MapFS) { delete(f, "profiles/base.yaml") },
		"profile lists ghost": func(f fstest.MapFS) {
			f["profiles/gitops.yaml"].Data = []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: gitops, title: G, description: g}\nspec: {modules: [ghost]}\n")
		},
		"dir name mismatch": func(f fstest.MapFS) { f["modules/other/module.yaml"] = f["modules/argocd/module.yaml"] },
		"unknown field": func(f fstest.MapFS) {
			f["modules/argocd/module.yaml"].Data = append(f["modules/argocd/module.yaml"].Data, []byte("  colour: blue\n")...)
		},
		"unpinned remote": func(f fstest.MapFS) {
			f["modules/cert-manager/module.yaml"].Data = []byte(moduleYAML("cert-manager", "", "  manifests:\n  - {url: https://example.com/x.yaml}\n"))
		},
		"escaping file ref": func(f fstest.MapFS) {
			f["modules/cert-manager/module.yaml"].Data = []byte(moduleYAML("cert-manager", "", "  manifests:\n  - {file: ../argocd/values.yaml}\n"))
		},
		"unpinned helm chart": func(f fstest.MapFS) {
			f["modules/rollouts/module.yaml"].Data = []byte(moduleYAML("rollouts", "argocd", "  helm: {repo: \"https://c.example\", chart: x}\n"))
		},
		"http chart repo": func(f fstest.MapFS) {
			f["modules/rollouts/module.yaml"].Data = []byte(moduleYAML("rollouts", "argocd", "  helm: {repo: \"http://c.example\", chart: x, version: 1.0.0}\n"))
		},
		"bad endpoint host": func(f fstest.MapFS) {
			f["modules/rollouts/module.yaml"].Data = []byte(moduleYAML("rollouts", "argocd", helmSpec+"  endpoints:\n  - {name: ui, title: UI, host: a.b, service: s, port: 80}\n"))
		},
		"bad endpoint when": func(f fstest.MapFS) {
			f["modules/rollouts/module.yaml"].Data = []byte(moduleYAML("rollouts", "argocd", helmSpec+"  endpoints:\n  - {name: ui, title: UI, host: ui, service: s, port: 80, when: \"ui enabled\"}\n"))
		},
		"endpoint when without helm": func(f fstest.MapFS) {
			f["modules/cert-manager/module.yaml"].Data = []byte(moduleYAML("cert-manager", "", "  manifests:\n  - {file: issuer.yaml}\n  endpoints:\n  - {name: ui, title: UI, host: ui, service: s, port: 80, when: ui.enabled}\n"))
		},
		"no installer": func(f fstest.MapFS) {
			f["modules/rollouts/module.yaml"].Data = []byte(moduleYAML("rollouts", "argocd", ""))
		},
		"bad resource quantity": func(f fstest.MapFS) {
			f["modules/rollouts/module.yaml"].Data = []byte(strings.Replace(moduleYAML("rollouts", "argocd", helmSpec), "100m", "lots", 1))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fsys := testCatalog()
			for k, v := range fsys { // copy file data so cases do not share state
				d := *v
				d.Data = slices.Clone(v.Data)
				fsys[k] = &d
			}
			mutate(fsys)
			if _, err := Load(fsys); err == nil {
				t.Fatal("expected an invalid catalog")
			}
		})
	}
}

func TestEndpointEnabled(t *testing.T) {
	t.Parallel()
	ep := &Endpoint{When: "alertmanager.enabled"}
	off := map[string]any{"alertmanager": map[string]any{"enabled": false}}
	for _, tc := range []struct {
		name   string
		values map[string]any
		want   bool
	}{
		{"no values", nil, true},
		{"not set", map[string]any{"alertmanager": map[string]any{"replicas": 2}}, true},
		{"turned off", off, false},
		{"turned on", map[string]any{"alertmanager": map[string]any{"enabled": true}}, true},
		{"not a map", map[string]any{"alertmanager": "off"}, true},
		// Helm treats the string "false" as true, and so does hangar.
		{"string", map[string]any{"alertmanager": map[string]any{"enabled": "false"}}, true},
	} {
		if got := ep.Enabled(tc.values); got != tc.want {
			t.Errorf("%s: Enabled(%v) = %v, want %v", tc.name, tc.values, got, tc.want)
		}
	}
	if !(&Endpoint{}).Enabled(off) {
		t.Error("an endpoint without when must always be enabled")
	}
}

func lab(profiles []string, modules map[string]blueprint.ModuleConfig) *blueprint.Lab {
	l := blueprint.New("dev", profiles...)
	l.Spec.Modules = modules
	return &l
}

func ptr[T any](v T) *T { return &v }

func TestResolve(t *testing.T) {
	t.Parallel()
	c := mustLoad(t, testCatalog())

	sel, err := c.Resolve(lab([]string{"gitops"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := sel.Names(); !slices.Equal(got, []string{"cert-manager", "gateway", "argocd", "rollouts"}) {
		t.Fatalf("order = %v", got)
	}
	if len(sel.Levels) != 3 || len(sel.Levels[0]) != 2 {
		t.Fatalf("levels = %v", sel.Levels)
	}
	if sel.Reasons["argocd"] != "required by rollouts" || sel.Reasons["gateway"] != "base platform" || sel.Reasons["rollouts"] != "profile gitops" {
		t.Fatalf("reasons = %v", sel.Reasons)
	}
	if cpu, mem := sel.Requests(); cpu != 400 || mem != 4*128<<20 {
		t.Fatalf("requests = %d, %d", cpu, mem)
	}

	sel, err = c.Resolve(lab(nil, map[string]blueprint.ModuleConfig{
		"prometheus": {Enabled: ptr(true)},
		"rollouts":   {Values: map[string]any{"x": 1}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !sel.Has("prometheus") || sel.Has("rollouts") || len(sel.Warnings) != 1 {
		t.Fatalf("names = %v warnings = %v", sel.Names(), sel.Warnings)
	}

	if _, err := c.Resolve(lab([]string{"gitops"}, map[string]blueprint.ModuleConfig{"gateway": {Enabled: ptr(false)}})); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("disabling a required dependency: %v", err)
	}
	if _, err := c.Resolve(lab([]string{"gitopz"}, nil)); !errdefs.IsNotFound(err) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("unknown profile: %v", err)
	}
	if _, err := c.Resolve(lab(nil, map[string]blueprint.ModuleConfig{"nope": {}})); !errdefs.IsNotFound(err) {
		t.Fatalf("unknown module override: %v", err)
	}

	crc := lab([]string{"observability"}, nil)
	crc.Spec.Provider = blueprint.ProviderCRC
	if _, err := c.Resolve(crc); err == nil || !strings.Contains(err.Error(), "prometheus") {
		t.Fatalf("provider support: %v", err)
	}
}

func TestValuesRenderingAndOverrides(t *testing.T) {
	t.Parallel()
	c := mustLoad(t, testCatalog())
	rc := RenderContext{Lab: "dev", Domain: "hangar.localhost", Ports: Ports{HTTP: 8080, HTTPS: 8443}, Modules: map[string]bool{"prometheus": true}}
	gw, _ := c.Module("gateway")
	vals, err := c.Values(gw, rc, map[string]any{"nested": map[string]any{"b": []any{"y"}, "c": true}})
	if err != nil {
		t.Fatal(err)
	}
	nested := vals["nested"].(map[string]any)
	if vals["domain"] != "hangar.localhost" || vals["ui"] != "https://gw.hangar.localhost:8443" ||
		nested["a"] != float64(1) || nested["c"] != true || !slices.Equal(nested["b"].([]any), []any{"y"}) {
		t.Fatalf("values = %#v", vals)
	}
	argo, _ := c.Module("argocd")
	vals, err = c.Values(argo, rc, nil)
	if err != nil || vals["metrics"] == nil {
		t.Fatalf("conditional values = %#v, %v", vals, err)
	}
	rc.Ports.HTTPS = 443
	if rc.URL("argocd") != "https://argocd.hangar.localhost" {
		t.Fatal(rc.URL("argocd"))
	}

	cm, _ := c.Module("cert-manager")
	out, err := c.RenderManifestFile(cm, "issuer.yaml", RenderContext{CA: CA{CertPEM: "PEM"}})
	if err != nil || !strings.Contains(string(out), "namespace: cert-manager") || !strings.Contains(string(out), "UEVN") {
		t.Fatalf("manifest = %s, %v", out, err)
	}
	if _, err := (RenderContext{}).Render("bad", []byte("{{ .Nope }}")); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("unknown field must fail: %v", err)
	}
	out, err = (RenderContext{}).Render("loop", []byte(`{{ range $e := list (dict "n" "a" "p" 1) (dict "n" "b" "p" 2) }}{{ $e.n }}={{ $e.p }};{{ end }}`))
	if err != nil || string(out) != "a=1;b=2;" {
		t.Fatalf("list/dict = %q, %v", out, err)
	}
	for _, bad := range []string{`{{ dict "odd" }}`, `{{ dict 1 2 }}`} {
		if _, err := (RenderContext{}).Render("bad", []byte(bad)); err == nil {
			t.Errorf("%s must fail", bad)
		}
	}
}

func TestDeepMergeDoesNotMutate(t *testing.T) {
	t.Parallel()
	base := map[string]any{"a": map[string]any{"x": 1}, "list": []any{1}}
	overlay := map[string]any{"a": map[string]any{"y": 2}, "list": []any{2}}
	out := DeepMerge(base, overlay)
	if len(base["a"].(map[string]any)) != 1 || len(overlay["a"].(map[string]any)) != 1 {
		t.Fatal("inputs were modified")
	}
	if a := out["a"].(map[string]any); a["x"] != 1 || a["y"] != 2 {
		t.Fatalf("merged = %v", out)
	}
}

func TestFetcher(t *testing.T) {
	t.Parallel()
	body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n"
	sum := sha256.Sum256([]byte(body))
	want := hex.EncodeToString(sum[:])
	var hits, failures atomic.Int32
	failures.Store(1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if failures.Add(-1) >= 0 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/missing.yaml" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	f := &Fetcher{Client: &http.Client{Timeout: 5 * time.Second}, CacheDir: t.TempDir()}

	data, err := f.Fetch(t.Context(), srv.URL+"/install.yaml", want)
	if err != nil || string(data) != body {
		t.Fatalf("fetch = %q, %v", data, err)
	}
	before := hits.Load()
	if data, err := f.Fetch(t.Context(), srv.URL+"/install.yaml", want); err != nil || string(data) != body || hits.Load() != before {
		t.Fatal("second fetch must be served from the cache")
	}
	if _, err := f.Fetch(t.Context(), srv.URL+"/install.yaml", strings.Repeat("0", 64)); !errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("checksum mismatch err = %v", err)
	}
	if _, err := f.Fetch(t.Context(), srv.URL+"/missing.yaml", strings.Repeat("1", 64)); !errdefs.IsNotFound(err) {
		t.Fatalf("404 err = %v", err)
	}
}

func TestLevenshteinSuggest(t *testing.T) {
	t.Parallel()
	if levenshtein("kitten", "sitting") != 3 || levenshtein("", "abc") != 3 {
		t.Fatal("levenshtein")
	}
	if suggest("observabilty", []string{"gitops", "observability"}) != "observability" || suggest("zzz", []string{"gitops"}) != "" {
		t.Fatal("suggest")
	}
}

func TestDerivedSecrets(t *testing.T) {
	t.Parallel()
	rc := RenderContext{Seed: bytes.Repeat([]byte{7}, 32)}
	other := RenderContext{Seed: bytes.Repeat([]byte{8}, 32)}
	must := func(s string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	pw := must(rc.Password("grafana"))
	if len(pw) != 24 || pw != must(rc.Password("grafana")) || pw == must(rc.Password("argocd")) || pw == must(other.Password("grafana")) {
		t.Errorf("passwords must be stable, 24 characters and differ per name and lab: %q", pw)
	}
	key := must(rc.Key("openbao-seal"))
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != 32 {
		t.Fatalf("key %q is not 32 base64-encoded bytes: %v", key, err)
	}
	if key != must(rc.Key("openbao-seal")) || key == must(rc.Key("other")) || key == must(other.Key("openbao-seal")) {
		t.Error("keys must be stable and differ per name and lab")
	}
	if strings.HasPrefix(key, must(rc.Password("openbao-seal"))[:8]) {
		t.Error("keys and passwords of the same name must be unrelated")
	}
	for _, f := range []func(string) (string, error){RenderContext{}.Password, RenderContext{}.Key} {
		if _, err := f("x"); !errdefs.Is(err, errdefs.KindFailedPrecondition) {
			t.Errorf("without a seed: %v", err)
		}
	}
}

func TestResolveGitHubLeavesGiteaOut(t *testing.T) {
	t.Parallel()
	fsys := testCatalog()
	fsys["modules/gitea/module.yaml"] = &fstest.MapFile{Data: []byte(moduleYAML("gitea", "gateway", helmSpec))}
	fsys["modules/gitea/values.yaml"] = &fstest.MapFile{Data: []byte("{}\n")}
	fsys["profiles/gitops.yaml"] = &fstest.MapFile{Data: []byte("apiVersion: hangar/v1alpha1\nkind: Profile\nmetadata: {name: gitops, title: GitOps, description: gitops}\nspec: {modules: [rollouts, gitea]}\n")}
	c := mustLoad(t, fsys)

	lab := blueprint.New("dev", "gitops")
	if sel, err := c.Resolve(&lab); err != nil || !sel.Has("gitea") || len(sel.Skipped) != 0 {
		t.Fatalf("gitea lab = %v, %v", sel, err)
	}
	lab.Spec.Git = blueprint.Git{Provider: blueprint.GitGitHub, URL: "https://github.example.com", Repos: []string{"platform/deploy"}}
	sel, err := c.Resolve(&lab)
	if err != nil || sel.Has("gitea") || !sel.Has("argocd") || sel.Skipped["gitea"] != "repositories are on github.example.com" || len(sel.Warnings) != 0 {
		t.Fatalf("github lab = %v (skipped %v, warnings %v), %v", sel.Names(), sel.Skipped, sel.Warnings, err)
	}
	// An explicit opt-in keeps Gitea next to GitHub.
	on := true
	lab.Spec.Modules = map[string]blueprint.ModuleConfig{"gitea": {Enabled: &on}}
	if sel, err := c.Resolve(&lab); err != nil || !sel.Has("gitea") || len(sel.Skipped) != 0 {
		t.Fatalf("enabled gitea = %v, %v", sel, err)
	}
}
