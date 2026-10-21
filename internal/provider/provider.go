// Package provider creates and operates the Kubernetes clusters labs run on.
package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
)

// Gateway NodePorts: the lab gateway (Envoy) listens on these inside the
// cluster, and the provider maps host ports onto them.
const (
	GatewayHTTPNodePort  = 30080
	GatewayHTTPSNodePort = 30443
)

// ClusterSpec describes a cluster to create.
type ClusterSpec struct {
	// Name is the provider-level cluster name (e.g. hangar-dev).
	Name              string
	KubernetesVersion string
	ControlPlanes     int
	Workers           int
	// HTTPPort and HTTPSPort are host ports (on 127.0.0.1) for the lab gateway.
	HTTPPort  int
	HTTPSPort int
	// Kubeconfig is the file the provider writes the cluster's kubeconfig to.
	Kubeconfig string
	// Mirrors are registry mirrors configured on every node.
	Mirrors []Mirror
	// NoProxy lists extra hosts that must bypass an HTTP proxy inside the
	// cluster (e.g. hangar's registry caches). Only used when a proxy is set.
	NoProxy []string
}

// Mirror redirects image pulls for Registry to Endpoint (falling back to the
// upstream registry when the mirror is unavailable).
type Mirror struct {
	// Registry is the upstream registry host, e.g. docker.io or ghcr.io.
	Registry string
	// Endpoint is the mirror URL as seen from the nodes, e.g. http://hangar-registry:5000.
	Endpoint string
}

var registryRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)

// Validate rejects registry names that are unsafe to use as directory names.
func (m Mirror) Validate() error {
	if !registryRE.MatchString(m.Registry) {
		return fmt.Errorf("invalid registry host %q", m.Registry)
	}
	if m.Endpoint == "" {
		return fmt.Errorf("mirror for %s has no endpoint", m.Registry)
	}
	return nil
}

// NodeState is a node container's state.
type NodeState string

// Node states.
const (
	NodeRunning NodeState = "running"
	NodeStopped NodeState = "stopped"
	NodePaused  NodeState = "paused"
	NodeOther   NodeState = "other"
)

// Node is one cluster node.
type Node struct {
	Name  string    `json:"name"`
	Role  string    `json:"role"`
	State NodeState `json:"state"`
}

// Status is a cluster's state as seen by the provider.
type Status struct {
	Exists bool   `json:"exists"`
	Nodes  []Node `json:"nodes,omitempty"`
}

// Running reports whether every node is running.
func (s Status) Running() bool { return s.Exists && s.all(NodeRunning) }

// Stopped reports whether every node is stopped.
func (s Status) Stopped() bool { return s.Exists && s.all(NodeStopped) }

func (s Status) all(state NodeState) bool {
	if len(s.Nodes) == 0 {
		return false
	}
	for _, n := range s.Nodes {
		if n.State != state {
			return false
		}
	}
	return true
}

// Progress receives human-readable progress messages.
type Progress func(msg string)

// Provider manages clusters.
type Provider interface {
	Name() string
	Create(ctx context.Context, spec ClusterSpec, progress Progress) error
	Delete(ctx context.Context, name, kubeconfig string) error
	Status(ctx context.Context, name string) (Status, error)
	// Stop pauses a cluster to free CPU and memory; Start resumes it.
	Stop(ctx context.Context, name string) error
	Start(ctx context.Context, name string) error
	ExportKubeconfig(ctx context.Context, name, path string) error
	ConfigureMirrors(ctx context.Context, name string, mirrors []Mirror) error
}

// PortProbe reports whether a host port can be bound on 127.0.0.1.
type PortProbe func(port int) bool

// LocalPortFree probes by binding 127.0.0.1:port.
func LocalPortFree(port int) bool {
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

// ErrNoFreePort is returned when no candidate port is available.
var ErrNoFreePort = errors.New("no free port")

// ChoosePorts picks host ports for the gateway. Explicit (non-zero) ports are
// used as given. Automatic ports prefer 80/443 and fall back to 8080/8443 and
// up, which avoids privileged ports where the engine cannot bind them.
func ChoosePorts(http, https int, free PortProbe) (int, int, error) {
	pick := func(want int, candidates []int, taken int) (int, error) {
		if want != 0 {
			return want, nil
		}
		for _, p := range candidates {
			if p != taken && free(p) {
				return p, nil
			}
		}
		return 0, ErrNoFreePort
	}
	candidates := func(first, from int) []int {
		c := []int{first}
		for p := from; p < from+20; p++ {
			c = append(c, p)
		}
		return c
	}
	h, err := pick(http, candidates(80, 8080), -1)
	if err != nil {
		return 0, 0, fmt.Errorf("choosing an HTTP port: %w", err)
	}
	s, err := pick(https, candidates(443, 8443), h)
	if err != nil {
		return 0, 0, fmt.Errorf("choosing an HTTPS port: %w", err)
	}
	return h, s, nil
}
