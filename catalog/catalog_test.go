package catalog_test

import (
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/catalog"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
)

func load(t *testing.T) *module.Catalog {
	t.Helper()
	c, err := module.Load(catalog.FS)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func renderContext(sel *module.Selection) module.RenderContext {
	mods := map[string]bool{}
	for _, n := range sel.Names() {
		mods[n] = true
	}
	return module.RenderContext{
		Lab: "dev", Domain: "hangar.localhost", Provider: "kind",
		Ports:   module.Ports{HTTP: 8080, HTTPS: 8443},
		Modules: mods,
		CA:      module.CA{CertPEM: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n", KeyPEM: "-----BEGIN EC PRIVATE KEY-----\nMHc\n-----END EC PRIVATE KEY-----\n"},
		Seed:    []byte("0123456789abcdef0123456789abcdef"),
	}
}

// TestEmbeddedCatalogRendersForEveryProfile loads the real catalog, resolves
// every profile and renders every value and manifest template, catching
// template, YAML and manifest errors before they reach a cluster.
func TestEmbeddedCatalogRendersForEveryProfile(t *testing.T) {
	t.Parallel()
	c := load(t)
	var all []string
	for _, p := range c.Profiles() {
		if p.Metadata.Name != module.BaseProfile {
			all = append(all, p.Metadata.Name)
		}
	}
	cases := map[string][]string{"base only": nil, "everything": all}
	for _, p := range all {
		cases["profile "+p] = []string{p}
	}
	for name, profiles := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lab := blueprint.New("dev", profiles...)
			sel, err := c.Resolve(&lab)
			if err != nil {
				t.Fatal(err)
			}
			rc := renderContext(sel)
			for _, m := range sel.Modules {
				if m.Spec.Helm != nil {
					vals, err := c.Values(m, rc, nil)
					if err != nil {
						t.Fatalf("%s values: %v", m.Name(), err)
					}
					if _, err := yaml.Marshal(vals); err != nil {
						t.Fatalf("%s values do not marshal: %v", m.Name(), err)
					}
				}
				for _, src := range m.Spec.Manifests {
					if src.File == "" {
						continue
					}
					out, err := c.RenderManifestFile(m, src.File, rc)
					if err != nil {
						t.Fatalf("%s/%s: %v", m.Name(), src.File, err)
					}
					objs, err := kube.DecodeManifests(out)
					if err != nil {
						t.Fatalf("%s/%s does not decode: %v\n%s", m.Name(), src.File, err, out)
					}
					if len(objs) == 0 {
						t.Fatalf("%s/%s rendered no objects", m.Name(), src.File)
					}
				}
			}
		})
	}
}

func TestEmbeddedCatalogConventions(t *testing.T) {
	t.Parallel()
	c := load(t)
	hosts := map[string]string{}
	for _, m := range c.Modules() {
		if len(c.ProfilesOf(m.Name())) == 0 {
			t.Errorf("module %s is not part of any profile", m.Name())
		}
		if m.CPUMillis() == 0 || m.MemoryBytes() == 0 {
			t.Errorf("module %s must estimate its resources", m.Name())
		}
		for _, e := range m.Spec.Endpoints {
			if other, dup := hosts[e.Host]; dup {
				t.Errorf("endpoint host %q used by %s and %s", e.Host, other, m.Name())
			}
			hosts[e.Host] = m.Name()
			if len(e.Host+".hangar.localhost") > 63 {
				t.Errorf("endpoint host %q is too long", e.Host)
			}
			if !slices.Contains(m.Spec.DependsOn, "gateway") {
				t.Errorf("module %s publishes endpoints, so it must depend on gateway", m.Name())
			}
		}
	}
	gw, err := c.Module("gateway")
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.RenderManifestFile(gw, "gateway.yaml", module.RenderContext{Domain: "hangar.localhost"})
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"nodePort: 30080", "nodePort: 30443"} {
		if !strings.Contains(string(out), port) {
			t.Errorf("gateway must expose %s to match provider.Gateway*NodePort", port)
		}
	}
	if provider.GatewayHTTPNodePort != 30080 || provider.GatewayHTTPSNodePort != 30443 {
		t.Error("provider NodePorts drifted from the gateway module")
	}
}

func TestEmbeddedCatalogBudget(t *testing.T) {
	t.Parallel()
	c := load(t)
	lab := blueprint.New("dev", "gitops", "observability")
	sel, err := c.Resolve(&lab)
	if err != nil {
		t.Fatal(err)
	}
	cpu, mem := sel.Requests()
	// The default profiles must fit the resource guidance `hangar doctor` gives (6 CPUs / 12 GiB).
	if cpu > 4000 || mem > 8<<30 {
		t.Fatalf("gitops+observability request %dm CPU and %d MiB; too heavy for a laptop", cpu, mem>>20)
	}
}
