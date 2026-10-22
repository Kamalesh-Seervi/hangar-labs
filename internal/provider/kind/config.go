// Package kind implements the default lab provider on top of kind
// (Kubernetes in Docker), used as a library.
package kind

import (
	"fmt"
	"strings"

	"sigs.k8s.io/kind/pkg/apis/config/defaults"
	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
)

// DefaultNodeImage is the node image kind pins (by digest) for this release.
const DefaultNodeImage = defaults.Image

// IngressLabel marks the node that receives gateway traffic from the host.
const IngressLabel = "ingress-ready"

// containerdMirrorPatch points containerd at per-registry hosts.toml files so
// mirrors can be configured after nodes start (kind node images use the v2
// containerd config schema).
const containerdMirrorPatch = `[plugins."io.containerd.grpc.v1.cri".registry]
  config_path = "/etc/containerd/certs.d"`

// NodeImage returns the node image for a Kubernetes version ("" = default).
func NodeImage(version string) string {
	if version == "" {
		return DefaultNodeImage
	}
	if !strings.HasPrefix(version, "v") {
		version = "v" + version
	}
	return "kindest/node:" + version
}

// BuildConfig translates a cluster spec into a kind configuration.
func BuildConfig(spec provider.ClusterSpec) (*v1alpha4.Cluster, error) {
	if spec.ControlPlanes != 1 && spec.ControlPlanes != 3 {
		return nil, fmt.Errorf("kind: %d control-plane nodes requested; use 1 or 3", spec.ControlPlanes)
	}
	if spec.Workers < 0 {
		return nil, fmt.Errorf("kind: negative worker count %d", spec.Workers)
	}
	if spec.HTTPPort <= 0 || spec.HTTPSPort <= 0 || spec.HTTPPort == spec.HTTPSPort {
		return nil, fmt.Errorf("kind: invalid gateway host ports %d/%d", spec.HTTPPort, spec.HTTPSPort)
	}
	cfg := &v1alpha4.Cluster{
		TypeMeta: v1alpha4.TypeMeta{Kind: "Cluster", APIVersion: "kind.x-k8s.io/v1alpha4"},
		Name:     spec.Name,
		Networking: v1alpha4.Networking{
			// Keep the API server on loopback; never expose it on the LAN.
			APIServerAddress: "127.0.0.1",
		},
		ContainerdConfigPatches: []string{containerdMirrorPatch},
	}
	for i := range spec.ControlPlanes {
		n := v1alpha4.Node{Role: v1alpha4.ControlPlaneRole}
		if i == 0 {
			n.Labels = map[string]string{IngressLabel: "true"}
			n.ExtraPortMappings = []v1alpha4.PortMapping{
				{ContainerPort: provider.GatewayHTTPNodePort, HostPort: int32(spec.HTTPPort), ListenAddress: "127.0.0.1", Protocol: v1alpha4.PortMappingProtocolTCP},   //nolint:gosec // validated port range
				{ContainerPort: provider.GatewayHTTPSNodePort, HostPort: int32(spec.HTTPSPort), ListenAddress: "127.0.0.1", Protocol: v1alpha4.PortMappingProtocolTCP}, //nolint:gosec // validated port range
			}
		}
		cfg.Nodes = append(cfg.Nodes, n)
	}
	for range spec.Workers {
		cfg.Nodes = append(cfg.Nodes, v1alpha4.Node{Role: v1alpha4.WorkerRole})
	}
	v1alpha4.SetDefaultsCluster(cfg)
	return cfg, nil
}

// HostsTOML renders a containerd hosts.toml that prefers the mirror and falls
// back to the upstream registry.
func HostsTOML(m provider.Mirror) string {
	upstream := "https://" + m.Registry
	if m.Registry == "docker.io" {
		upstream = "https://registry-1.docker.io"
	}
	return fmt.Sprintf("server = %q\n\n[host.%q]\n  capabilities = [\"pull\", \"resolve\"]\n", upstream, m.Endpoint)
}
