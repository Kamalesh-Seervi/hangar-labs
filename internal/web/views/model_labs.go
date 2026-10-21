package views

import "time"

// LabCard summarizes a lab in the lab list and on the overview.
type LabCard struct {
	Name, Status, Provider, Gateway, Message string
	Profiles                                 []string
	Modules, Failed, Endpoints, Problems     int
	Nodes                                    int
	Created                                  time.Time
	Current                                  bool
}

// NodeView is one cluster node.
type NodeView struct{ Name, Role, State string }

// EndpointView is one published lab URL.
type EndpointView struct {
	ID, Module, Name, Title, URL string
	HasCredentials, Ready        bool
}

// ModuleRow is one module of a lab.
type ModuleRow struct {
	Name, Title, Category, Status, Version, Message string
	Updated                                         time.Time
}

// LabView is the lab detail page.
type LabView struct {
	Name, Status, Message, Provider, Cluster, Gateway, Kubeconfig, BlueprintPath, Domain string
	Tab                                                                                  string
	Stopped, ClusterMissing                                                              bool
	ClockWarning                                                                         string
	// EngineError is set when the container engine is unavailable: the page
	// shows what hangar recorded.
	EngineError string
	EngineHints []string
	Nodes       []NodeView
	Endpoints   []EndpointView
	Modules     []ModuleRow
	Missing     []string
	Profiles    []string
	Graph       []DAGNode
	Problems    []ProblemRow
	Jobs        []JobRow
	Editor      *EditorView
	// Requests and capacity, for the resource gauges.
	CPUMillis, MemoryBytes int64
	EngineCPUs             int
	EngineMemory           int64
	Created                time.Time
	Installed, Failed      int
}

// EditorView is a YAML file in the built-in editor.
type EditorView struct {
	ID       string // element ID prefix
	Path     string
	Content  string
	Hash     string
	Validate string // POST URL that validates the content
	Save     string // POST URL that saves it
	Plan     string // optional POST URL that previews a plan
	Backups  []BackupRow
	// BackupURL is the prefix of a backup's view URL (name appended).
	BackupURL  string
	RestoreURL string
	Note       string
}

// BackupRow is one saved copy of an edited file.
type BackupRow struct {
	Name  string
	Size  int64
	Saved time.Time
}

// ValidationView is the editor's status line after a validation.
type ValidationView struct {
	OK      bool
	Message string
	Errors  []ValidationError
	Summary string
}

// ValidationError is one problem, with its line when known.
type ValidationError struct {
	Line    int
	Message string
}

// PlanView previews what `hangar up` would do.
type PlanView struct {
	Lab      string
	Actions  []PlanAction
	Warnings []string
	Summary  string
	CPU      string
	Memory   string
	Changes  bool
	Error    string
	Hints    []string
}

// PlanAction is one planned change.
type PlanAction struct{ Kind, Target, Reason string }

// WizardView is the new-lab wizard.
type WizardView struct {
	Name, Description, Provider, Domain, Dir    string
	Workers, ControlPlanes, HTTPPort, HTTPSPort int
	Profiles                                    []ProfileChoice
	Modules                                     []ModuleChoice
	EngineCPUs                                  int
	EngineMemory                                int64
	Error                                       string
	Hints                                       []string
	CRCInstalled                                bool
}

// ProfileChoice is a selectable profile.
type ProfileChoice struct {
	Name, Title, Description string
	Modules                  []string
	Selected, Base           bool
	MemoryBytes              int64
}

// ModuleChoice is a module that can be added or removed on top of profiles.
type ModuleChoice struct {
	Name, Title, Category string
	// State is "profile" (selected through a profile), "added", "removed" or "".
	State string
}

// WizardPreview is the live summary next to the wizard form.
type WizardPreview struct {
	YAML        string
	Modules     []string
	CPU, Memory string
	MemoryBytes int64
	Capacity    int64
	Fits        bool
	Error       string
	Hints       []string
}
