package catalog_test

import (
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/gcpemu"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/kube"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/module"
)

// TestEmulatorEnvMatchesCLI keeps the emulator-env ConfigMap that workloads
// read in step with what 'hangar gcp env' prints.
func TestEmulatorEnvMatchesCLI(t *testing.T) {
	t.Parallel()
	c := load(t)
	m, err := c.Module("gcp-emulators")
	if err != nil {
		t.Fatal(err)
	}
	if m.Spec.Namespace != gcpemu.Namespace {
		t.Fatalf("namespace %s, gcpemu says %s", m.Spec.Namespace, gcpemu.Namespace)
	}
	out, err := c.RenderManifestFile(m, "emulators.yaml", module.RenderContext{Domain: "hangar.localhost", Namespace: m.Spec.Namespace})
	if err != nil {
		t.Fatal(err)
	}
	objs, err := kube.DecodeManifests(out)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	deployments := map[string]bool{}
	for _, o := range objs {
		switch o.GetKind() {
		case "ConfigMap":
			data, _ = o.Object["data"].(map[string]any)
		case "Deployment":
			deployments[o.GetName()] = true
		}
	}
	vars := gcpemu.InCluster()
	if len(data) != len(vars) {
		t.Fatalf("ConfigMap has %d variables, gcpemu %d", len(data), len(vars))
	}
	for _, v := range vars {
		if data[v.Name] != v.Value {
			t.Errorf("ConfigMap %s = %v, gcpemu %s", v.Name, data[v.Name], v.Value)
		}
	}
	for _, e := range gcpemu.Emulators {
		if !deployments[e.Name] {
			t.Errorf("no Deployment for emulator %s", e.Name)
		}
	}
}
