package engine

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/module"
)

// Gateway identifies the shared lab gateway that routes attach to.
const (
	GatewayName      = "hangar"
	GatewayNamespace = "hangar-system"
)

// Routes returns the HTTPRoutes that publish a module's endpoints at
// <host>.<domain> through the lab gateway: those of the endpoints the
// blueprint's values for the module enable, and those of the endpoints they
// turn off (see module.Endpoint.When).
func Routes(m *module.Module, domain string, values map[string]any) (enabled, disabled []*unstructured.Unstructured) {
	for i := range m.Spec.Endpoints {
		ep := &m.Spec.Endpoints[i]
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "gateway.networking.k8s.io/v1",
			"kind":       "HTTPRoute",
			"metadata": map[string]any{
				"name":      "hangar-" + ep.Name,
				"namespace": m.Spec.Namespace,
				"labels": map[string]any{
					"app.kubernetes.io/managed-by": "hangar",
					"hangar.dev/module":            m.Name(),
					"hangar.dev/endpoint":          ep.Name,
				},
			},
			"spec": map[string]any{
				"parentRefs": []any{map[string]any{"name": GatewayName, "namespace": GatewayNamespace}},
				"hostnames":  []any{ep.Host + "." + domain},
				"rules": []any{map[string]any{
					"backendRefs": []any{map[string]any{"name": ep.Service, "port": int64(ep.Port)}},
				}},
			},
		}}
		if ep.Enabled(values) {
			enabled = append(enabled, u)
		} else {
			disabled = append(disabled, u)
		}
	}
	return enabled, disabled
}
