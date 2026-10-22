package views

// ProviderView is a configured AI provider.
type ProviderView struct {
	Name, Type, Model, Endpoint, Auth, KeyRef string
	Default, NeedsKey, KeyStored, Local       bool
	VertexProject, VertexLocation, BaseURL    string
}

// ProvidersView is the AI providers page.
type ProvidersView struct {
	Providers []ProviderView
	Default   string
}

// ProviderForm adds or edits a provider.
type ProviderForm struct {
	Name, Type, Model, BaseURL, KeyRef, VertexProject, VertexLocation string
	Edit, Default, UseVertex                                          bool
	Types                                                             []KV
	Error                                                             string
	Hints                                                             []string
}

// ModelsView is the model picker of a provider.
type ModelsView struct {
	Provider, Current string
	Models            []string
	Error             string
	Hints             []string
}

// ChannelView is a notification channel.
type ChannelView struct {
	Name, Type, Events, MinSeverity, Targets, URLRef string
	HasURL, Desktop                                  bool
}

// ChannelForm adds or edits a channel.
type ChannelForm struct {
	Name, Type, MinSeverity, URLRef string
	Events, Targets                 []string
	AllEvents, AllTargets           []string
	Edit                            bool
	Types                           []KV
	Error                           string
	Hints                           []string
}

// ClusterView is an attached cluster.
type ClusterView struct {
	Name, Context, Kubeconfig, Policy string
	Problems                          int
}

// AttachForm attaches a cluster.
type AttachForm struct {
	Name, Kubeconfig, Context, Policy string
	Contexts                          []KubeContextView
	ContextsError                     string
	Error                             string
	Hints                             []string
}

// KubeContextView is a kubeconfig context.
type KubeContextView struct {
	Name, Cluster, User, Namespace string
	Current                        bool
}

// contextPickerAt is how many kubeconfig contexts the attach form lists
// as cards; beyond it they get a filter and a scrolling list.
const contextPickerAt = 8
