// Package blueprint defines the lab blueprint (hangar.yaml): the declarative
// description of a lab that `hangar plan` and `hangar up` reconcile.
package blueprint

// API identifiers of the blueprint format.
const (
	APIVersion = "hangar/v1alpha1"
	KindLab    = "Lab"
)

// DefaultFile is the blueprint file name looked up in the working directory.
const DefaultFile = "hangar.yaml"

// SchemaURL is advertised to editors through a yaml-language-server modeline.
const SchemaURL = "https://raw.githubusercontent.com/Kamalesh-Seervi/hanger-labs/main/schema/v1alpha1/lab.json"

// Provider creates and runs the lab's Kubernetes cluster.
type Provider string

// Supported providers.
const (
	ProviderKind Provider = "kind"
	ProviderCRC  Provider = "crc"
)

// Lab is the root of a blueprint.
type Lab struct {
	APIVersion string   `json:"apiVersion" jsonschema:"required,enum=hangar/v1alpha1"`
	Kind       string   `json:"kind" jsonschema:"required,enum=Lab"`
	Metadata   Metadata `json:"metadata" jsonschema:"required"`
	Spec       Spec     `json:"spec"`
}

// Metadata identifies a lab.
type Metadata struct {
	Name        string `json:"name" jsonschema:"required,pattern=^[a-z0-9]([a-z0-9-]*[a-z0-9])?$,maxLength=40,description=Lab name (lowercase letters\\, digits and dashes; at most 40 characters)."`
	Description string `json:"description,omitzero" jsonschema:"description=Free-form description shown in the dashboard."`
}

// Spec describes the desired lab.
type Spec struct {
	Provider          Provider                `json:"provider,omitzero" jsonschema:"enum=kind,enum=crc,default=kind,description=Cluster provider: kind (default) or crc (OpenShift Local)."`
	KubernetesVersion string                  `json:"kubernetesVersion,omitzero" jsonschema:"pattern=^v?[0-9]+\\.[0-9]+(\\.[0-9]+)?$,description=Kubernetes version for kind node images; empty selects hangar's tested default."`
	Nodes             Nodes                   `json:"nodes,omitzero"`
	Domain            string                  `json:"domain,omitzero" jsonschema:"default=hangar.localhost,description=Wildcard DNS domain for lab endpoints (e.g. argocd.<domain>)."`
	Ports             Ports                   `json:"ports,omitzero"`
	Profiles          []string                `json:"profiles,omitempty" jsonschema:"uniqueItems=true,description=Module profiles to install on top of the base platform (e.g. gitops\\, observability)."`
	Modules           map[string]ModuleConfig `json:"modules,omitempty" jsonschema:"description=Per-module overrides keyed by module name."`
	Budget            Budget                  `json:"budget,omitzero"`
}

// Nodes sizes the cluster.
type Nodes struct {
	ControlPlanes int `json:"controlPlanes,omitzero" jsonschema:"enum=1,enum=3,default=1,description=Number of control-plane nodes (1\\, or 3 for HA)."`
	Workers       int `json:"workers,omitzero" jsonschema:"minimum=0,maximum=10,default=0,description=Number of worker nodes (0 runs workloads on the control plane)."`
}

// Ports are host ports for the lab gateway. Zero means automatic: 80/443 when
// free, otherwise the next free pair from 8080/8443.
type Ports struct {
	HTTP  int `json:"http,omitzero" jsonschema:"minimum=0,maximum=65535,description=Host port for HTTP (0 = automatic)."`
	HTTPS int `json:"https,omitzero" jsonschema:"minimum=0,maximum=65535,description=Host port for HTTPS (0 = automatic)."`
}

// ModuleConfig overrides one module.
type ModuleConfig struct {
	// Enabled adds a module outside the selected profiles (true) or removes one (false).
	Enabled *bool          `json:"enabled,omitempty" jsonschema:"description=Install (true) or skip (false) the module regardless of profiles."`
	Version string         `json:"version,omitzero" jsonschema:"description=Override the pinned chart or manifest version (unsupported versions may break)."`
	Values  map[string]any `json:"values,omitempty" jsonschema:"description=Helm values merged over hangar's defaults."`
}

// Budget caps what the lab may consume.
type Budget struct {
	CPUs   int    `json:"cpus,omitzero" jsonschema:"minimum=1,description=Maximum CPUs the lab's modules may request."`
	Memory string `json:"memory,omitzero" jsonschema:"pattern=^[0-9]+(\\.[0-9]+)?(Ki|Mi|Gi|Ti|K|M|G|T)?$,description=Maximum memory the lab's modules may request (e.g. 16Gi)."`
}
