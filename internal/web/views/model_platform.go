package views

// CloudRunView is the Cloud Run page of a lab.
type CloudRunView struct {
	Lab       string
	Services  []CloudRunService
	Available bool // the lab runs Knative (the gcp profile)
	Error     string
}

// CloudRunService is one Knative service.
type CloudRunService struct {
	Name, Namespace, URL, Revision, Image, Reason string
	Ready                                         bool
}

// CloudRunForm deploys a service.
type CloudRunForm struct {
	Lab, Name, Namespace, Image, Env, Args, CPU, Memory, YAML string
	Port, Concurrency, MinInstances, MaxInstances             int
	Mode                                                      string // form or yaml
	Error                                                     string
	Hints                                                     []string
}

// GCPView is the GCP emulators page.
type GCPView struct {
	Lab       string
	Available bool
	InCluster []KV
	Local     []KV
	Forward   *ForwardView
	Emulators []EmulatorView
}

// ForwardView is the server's emulator forward of a lab.
type ForwardView struct {
	State, Error string
	Count        int
	Vars         []KV
	Skipped      []string
}

// EmulatorView is one emulator.
type EmulatorView struct {
	Name, Title, Endpoint string
	Running               bool
}

// IaCView is the infrastructure-as-code page.
type IaCView struct {
	Lab, Dir, Name, Tool string
	Tools                []string
	Detected             string
	Runs                 []JobRow
	Crossplane           bool
}

// CatalogView is the catalog page.
type CatalogView struct {
	Profiles   []CatalogProfile
	Modules    []CatalogModule
	Categories []string
}

// CatalogModule is one module in the catalog.
type CatalogModule struct {
	Name, Title, Category, Version, Description, CPU, Memory, OpenShift, GCP, Docs string
	Profiles, DependsOn                                                            []string
	Endpoints                                                                      []string
	Installed                                                                      bool
}

// CatalogProfile is one profile.
type CatalogProfile struct {
	Name, Title, Description string
	Modules                  []string
}
