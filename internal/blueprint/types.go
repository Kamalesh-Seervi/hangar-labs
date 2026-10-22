// Package blueprint defines the lab blueprint (hangar.yaml): the declarative
// description of a lab that `hangar plan` and `hangar up` reconcile.
package blueprint

import "github.com/Kamalesh-Seervi/hangar-labs/internal/githost"

// API identifiers of the blueprint format.
const (
	APIVersion = "hangar/v1alpha1"
	KindLab    = "Lab"
)

// DefaultFile is the blueprint file name looked up in the working directory.
const DefaultFile = "hangar.yaml"

// SchemaURL is advertised to editors through a yaml-language-server modeline.
const SchemaURL = "https://raw.githubusercontent.com/Kamalesh-Seervi/hangar-labs/main/schema/v1alpha1/lab.json"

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
	Git               Git                     `json:"git,omitzero"`
	Budget            Budget                  `json:"budget,omitzero"`
}

// GitProvider hosts a lab's GitOps repositories.
type GitProvider string

// Git providers.
const (
	// GitGitea runs a Gitea server inside the lab (the gitops profile's default).
	GitGitea GitProvider = "gitea"
	// GitGitHub reads repositories from github.com or GitHub Enterprise
	// Server instead, and leaves Gitea out.
	GitGitHub GitProvider = "github"
)

// Git chooses where Argo CD reads the lab's repositories from.
type Git struct {
	Provider GitProvider `json:"provider,omitzero" jsonschema:"enum=gitea,enum=github,default=gitea,description=Where the lab's GitOps repositories live: gitea (a Git server inside the lab) or github (github.com or GitHub Enterprise Server; Gitea is then not installed)."`
	URL      string      `json:"url,omitzero" jsonschema:"description=Web URL of the GitHub host (default https://github.com; for GitHub Enterprise Server e.g. https://github.example.com)."`
	Repos    []string    `json:"repos,omitempty" jsonschema:"uniqueItems=true,description=Repositories to register in Argo CD with the host's token (see hangar git login): owner/name or HTTPS URLs on the host."`
}

// GitHub reports whether the lab reads its repositories from GitHub.
func (g Git) GitHub() bool { return g.Provider == GitGitHub }

// Web is the GitHub host's web URL (https://github.com unless set).
func (g Git) Web() string {
	if web, err := githost.NormalizeWeb(g.URL); err == nil {
		return web
	}
	return g.URL
}

// RepoRefs parses Repos.
func (g Git) RepoRefs() ([]githost.Repo, error) {
	out := make([]githost.Repo, 0, len(g.Repos))
	for _, ref := range g.Repos {
		r, err := githost.ParseRepo(g.URL, ref)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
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
