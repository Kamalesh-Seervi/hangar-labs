package catalog_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/module"
)

// TestChartsTemplate renders every Helm module with `helm template` against
// the pinned chart, catching values the chart rejects (schema errors) and
// verifying key outcomes. It needs the helm CLI and network access, so it only
// runs when HANGAR_TEST_CHARTS=1.
func TestChartsTemplate(t *testing.T) {
	if os.Getenv("HANGAR_TEST_CHARTS") != "1" {
		t.Skip("set HANGAR_TEST_CHARTS=1 to render charts with helm (needs network)")
	}
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm CLI not installed")
	}
	c := load(t)
	var profiles []string
	for _, p := range c.Profiles() {
		profiles = append(profiles, p.Metadata.Name)
	}
	lab := blueprint.New("dev", profiles...)
	sel, err := c.Resolve(&lab)
	if err != nil {
		t.Fatal(err)
	}
	rc := renderContext(sel)

	// Strings that must (or must not) appear in the rendered output.
	expect := map[string][]string{
		"argocd":                  {`server.insecure: "true"`},
		"gitea":                   {"DB_TYPE=sqlite3", "!postgresql", "!valkey"},
		"loki":                    {"kind: StatefulSet", "replicas: 1", "!loki-read", "!loki-write", "!memcached"},
		"kube-prometheus-stack":   {"enableRemoteWriteReceiver: true", "name: Loki", "name: Tempo", "!kube-etcd"},
		"opentelemetry-collector": {"otlp_http/loki", "prometheusremotewrite", "kind: DaemonSet"},
		"metrics-server":          {"--kubelet-insecure-tls"},
	}

	for _, m := range sel.Modules {
		if m.Spec.Helm == nil {
			continue
		}
		t.Run(m.Name(), func(t *testing.T) {
			t.Parallel()
			vals, err := c.Values(m, rc, nil)
			if err != nil {
				t.Fatal(err)
			}
			data, err := yaml.Marshal(vals)
			if err != nil {
				t.Fatal(err)
			}
			valuesFile := filepath.Join(t.TempDir(), "values.yaml")
			if err := os.WriteFile(valuesFile, data, 0o600); err != nil {
				t.Fatal(err)
			}
			h := m.Spec.Helm
			args := []string{"template", m.ReleaseName(), h.Chart, "--version", h.Version, "--namespace", m.Spec.Namespace, "-f", valuesFile, "--kube-version", "1.37.0"}
			if h.Repo != "" {
				args = append(args, "--repo", h.Repo)
			}
			out, err := exec.CommandContext(t.Context(), helm, args...).CombinedOutput() //nolint:gosec // test-only helm invocation
			if err != nil {
				t.Fatalf("helm %s\n%s", strings.Join(args, " "), out)
			}
			// NetworkPolicies from chart defaults can cut controllers off on
			// kind's kindnet (Argo CD never synced); a lab leaves them to its user.
			if regexp.MustCompile(`(?m)^kind: NetworkPolicy$`).Match(out) {
				t.Errorf("rendered %s creates NetworkPolicies; disable them in its values", m.Name())
			}
			for _, want := range expect[m.Name()] {
				if neg, ok := strings.CutPrefix(want, "!"); ok {
					if strings.Contains(string(out), neg) {
						t.Errorf("rendered %s unexpectedly contains %q", m.Name(), neg)
					}
				} else if !strings.Contains(string(out), want) {
					t.Errorf("rendered %s lacks %q", m.Name(), want)
				}
			}
		})
	}
}

// TestPinnedManifests downloads every URL manifest, checks its pinned
// digest, and checks values that must match a pinned release. It needs
// network access, so it runs with HANGAR_TEST_CHARTS=1.
func TestPinnedManifests(t *testing.T) {
	if os.Getenv("HANGAR_TEST_CHARTS") != "1" {
		t.Skip("set HANGAR_TEST_CHARTS=1 to download pinned manifests (needs network)")
	}
	c := load(t)
	f := &module.Fetcher{CacheDir: t.TempDir()}
	fetched := map[string]string{}
	for _, m := range c.Modules() {
		for _, src := range m.Spec.Manifests {
			if src.URL == "" {
				continue
			}
			data, err := f.Fetch(t.Context(), src.URL, src.SHA256)
			if err != nil {
				t.Errorf("%s: %v", m.Name(), err)
				continue
			}
			fetched[src.URL] = string(data)
		}
	}
	// Knative: config.yaml replaces config-deployment, so its queue image
	// must be the one of the pinned serving-core.yaml.
	kn, err := c.Module("knative-serving")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := c.RenderManifestFile(kn, "config.yaml", module.RenderContext{Domain: "hangar.localhost"})
	if err != nil {
		t.Fatal(err)
	}
	queue := regexp.MustCompile(`queue-sidecar-image: (\S+)`)
	ours := queue.FindStringSubmatch(string(cfg))
	var core string
	for url, body := range fetched {
		if strings.HasSuffix(url, "/serving-core.yaml") {
			core = body
		}
	}
	theirs := queue.FindStringSubmatch(core)
	if len(ours) < 2 || len(theirs) < 2 || ours[1] != theirs[1] {
		t.Errorf("queue-sidecar-image in config.yaml (%v) differs from serving-core.yaml (%v)", ours, theirs)
	}
}
