package gcpemu

import (
	"strings"
	"testing"
)

func TestVariables(t *testing.T) {
	t.Parallel()
	in := InCluster()
	if len(in) != len(Emulators)+1 || in[0].String() != "GOOGLE_CLOUD_PROJECT=hangar-lab" {
		t.Fatalf("in-cluster = %v", in)
	}
	for _, v := range in[1:] {
		if !strings.Contains(v.Value, ".gcp-emulators.svc.cluster.local:") {
			t.Errorf("%s = %s", v.Name, v.Value)
		}
	}
	local := Local(map[string]int{"firestore": 40123})
	want := map[string]string{
		"PUBSUB_EMULATOR_HOST":    "localhost:8085",
		"FIRESTORE_EMULATOR_HOST": "localhost:40123",
		"STORAGE_EMULATOR_HOST":   "http://localhost:4443",
		"BIGQUERY_EMULATOR_HOST":  "http://localhost:9050",
		"SPANNER_EMULATOR_HOST":   "localhost:9010",
	}
	for _, v := range local[1:] {
		if want[v.Name] != v.Value {
			t.Errorf("%s = %s, want %s", v.Name, v.Value, want[v.Name])
		}
	}
}
