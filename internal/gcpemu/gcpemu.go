// Package gcpemu describes the gcp profile's emulators: where they listen
// and the variables Google's client libraries read to use them.
package gcpemu

import (
	"fmt"
	"strconv"
)

// Namespace and Project of the gcp-emulators module.
const (
	Namespace = "gcp-emulators"
	Project   = "hangar-lab"
)

// Port is one forwarded port: the Service port and the preferred local one.
type Port struct {
	Remote, Local int
}

// Emulator is one emulator Service.
type Emulator struct {
	// Name is the Deployment, Service and app.kubernetes.io/name label.
	Name  string
	Title string
	// Env is the variable client libraries read; it points at Ports[0].
	Env string
	// URL marks variables that take a URL rather than host:port.
	URL   bool
	Ports []Port
}

// Emulators lists the module's emulators. Firestore is forwarded to 8086:
// labs usually own local port 8080.
var Emulators = []Emulator{
	{Name: "pubsub", Title: "Pub/Sub", Env: "PUBSUB_EMULATOR_HOST", Ports: []Port{{8085, 8085}}},
	{Name: "firestore", Title: "Firestore", Env: "FIRESTORE_EMULATOR_HOST", Ports: []Port{{8080, 8086}}},
	{Name: "spanner", Title: "Spanner", Env: "SPANNER_EMULATOR_HOST", Ports: []Port{{9010, 9010}, {9020, 9020}}},
	{Name: "gcs", Title: "Cloud Storage", Env: "STORAGE_EMULATOR_HOST", URL: true, Ports: []Port{{4443, 4443}}},
	{Name: "bigquery", Title: "BigQuery", Env: "BIGQUERY_EMULATOR_HOST", URL: true, Ports: []Port{{9050, 9050}, {9060, 9060}}},
}

// Var is an environment variable.
type Var struct {
	Name, Value string
}

func (v Var) String() string { return v.Name + "=" + v.Value }

func value(e Emulator, host string, port int) string {
	hp := host + ":" + strconv.Itoa(port)
	if e.URL {
		return "http://" + hp
	}
	return hp
}

// InCluster returns the variables for workloads in the lab.
func InCluster() []Var {
	out := make([]Var, 0, 1+len(Emulators))
	out = append(out, Var{"GOOGLE_CLOUD_PROJECT", Project})
	for _, e := range Emulators {
		out = append(out, Var{e.Env, value(e, fmt.Sprintf("%s.%s.svc.cluster.local", e.Name, Namespace), e.Ports[0].Remote)})
	}
	return out
}

// Local returns the variables for this machine while 'hangar gcp forward'
// runs; bound maps emulator names to the local port of their first port
// (missing entries use the preferred port).
func Local(bound map[string]int) []Var {
	out := make([]Var, 0, 1+len(Emulators))
	out = append(out, Var{"GOOGLE_CLOUD_PROJECT", Project})
	for _, e := range Emulators {
		port := e.Ports[0].Local
		if p, ok := bound[e.Name]; ok {
			port = p
		}
		out = append(out, Var{e.Env, value(e, "localhost", port)})
	}
	return out
}
