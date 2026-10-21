package provider

import (
	"errors"
	"testing"
)

func TestChoosePorts(t *testing.T) {
	t.Parallel()
	freeExcept := func(busy ...int) PortProbe {
		return func(p int) bool {
			for _, b := range busy {
				if p == b {
					return false
				}
			}
			return true
		}
	}
	cases := []struct {
		name            string
		http, https     int
		probe           PortProbe
		wantH, wantS    int
		wantErrContains bool
	}{
		{"privileged ports free", 0, 0, freeExcept(), 80, 443, false},
		{"privileged ports unavailable", 0, 0, freeExcept(80, 443), 8080, 8443, false},
		{"fallback skips busy", 0, 0, freeExcept(80, 443, 8080, 8443), 8081, 8444, false},
		{"explicit ports win", 9000, 9443, freeExcept(9000, 9443), 9000, 9443, false},
		{"mixed", 8088, 0, freeExcept(443), 8088, 8443, false},
		{"nothing free", 0, 0, func(int) bool { return false }, 0, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h, s, err := ChoosePorts(c.http, c.https, c.probe)
			if c.wantErrContains {
				if !errors.Is(err, ErrNoFreePort) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil || h != c.wantH || s != c.wantS {
				t.Fatalf("ChoosePorts = %d, %d, %v; want %d, %d", h, s, err, c.wantH, c.wantS)
			}
		})
	}
}

func TestStatusHelpers(t *testing.T) {
	t.Parallel()
	running := Status{Exists: true, Nodes: []Node{{State: NodeRunning}, {State: NodeRunning}}}
	mixed := Status{Exists: true, Nodes: []Node{{State: NodeRunning}, {State: NodeStopped}}}
	stopped := Status{Exists: true, Nodes: []Node{{State: NodeStopped}}}
	if !running.Running() || running.Stopped() || mixed.Running() || mixed.Stopped() || !stopped.Stopped() || (Status{}).Running() {
		t.Fatal("status helpers")
	}
}

func TestMirrorValidate(t *testing.T) {
	t.Parallel()
	ok := []Mirror{{Registry: "docker.io", Endpoint: "http://m:5000"}, {Registry: "registry.k8s.io", Endpoint: "x"}, {Registry: "localhost:5001", Endpoint: "x"}}
	bad := []Mirror{{Registry: "../etc", Endpoint: "x"}, {Registry: "Docker.io", Endpoint: "x"}, {Registry: "a b", Endpoint: "x"}, {Registry: "ghcr.io"}}
	for _, m := range ok {
		if err := m.Validate(); err != nil {
			t.Errorf("%+v: %v", m, err)
		}
	}
	for _, m := range bad {
		if m.Validate() == nil {
			t.Errorf("%+v must be rejected", m)
		}
	}
}
