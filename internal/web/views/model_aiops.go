package views

import "time"

// ProblemRow is one problem in a list.
type ProblemRow struct {
	ID, ShortID, Target, Title, Severity, Status string
	Rules                                        []string
	FirstSeen, LastSeen                          time.Time
	Findings                                     int
}

// ProblemsView is the problems page.
type ProblemsView struct {
	Rows     []ProblemRow
	Targets  []TargetOption
	Target   string // filter: target ID
	Status   string // filter: active (default), all
	Severity string // filter
	Query    string
	Counts   SeverityCounts
	Trend    []float64 // problems opened per hour, last 24h
}

// SeverityCounts counts active problems by severity.
type SeverityCounts struct{ Critical, Warning, Info int }

// TargetOption is a lab or attached cluster that can be scanned.
type TargetOption struct {
	ID, Label string
	Lab       bool
}

// ProblemView is the problem detail page.
type ProblemView struct {
	ID, ShortID, Target, Title, Severity, Status string
	FirstSeen, LastSeen                          time.Time
	Findings                                     []FindingView
	Report                                       *ReportView
	Analyses                                     []AnalysisRow
	// CanInvestigate is false when no AI provider is configured.
	CanInvestigate bool
	Provider       string
	Lab            string
	Active         bool
	Running        string // job ID of an investigation in progress
}

// FindingView is one finding of a problem.
type FindingView struct {
	Rule, Severity, Object, Detail, Runbook string
	Evidence                                []string
	Since                                   time.Time
}

// ReportView is a root-cause report.
type ReportView struct {
	AnalysisID, Model, Confidence, Summary, RootCause, Impact string
	Created                                                   time.Time
	Evidence                                                  []EvidenceView
	Remediation                                               []RemediationView
	Prevention                                                []string
	Uncited                                                   int
	Downgraded                                                bool
}

// EvidenceView is one cited claim.
type EvidenceView struct {
	Claim, Calls string
	Cited        bool
}

// RemediationView is one proposed fix.
type RemediationView struct {
	Title, Risk, Steps, ApprovalID, ApprovalShort, ApprovalStatus string
}

// AnalysisRow is one AI analysis of a problem.
type AnalysisRow struct {
	ID, ShortID, Model, Status, Tokens, Error string
	Created                                   time.Time
}

// InvestigateView is the investigate dialog.
type InvestigateView struct {
	ProblemID, Title string
	Providers        []ProviderOption
	Default          string
	MaxSteps         int
}

// ProviderOption is an AI provider in a select.
type ProviderOption struct {
	Name, Label string
	Local       bool
}

// ApprovalView is a change proposed by the AI agent.
type ApprovalView struct {
	ID, ShortID, Target, Tool, Summary, Diff, Rollback, Status, Result, DecidedBy string
	Created                                                                       time.Time
	Pending                                                                       bool
}

// ApprovalsView is the approvals page.
type ApprovalsView struct {
	Rows    []ApprovalView
	All     bool
	Pending int
}

// AuditRow is one audit entry.
type AuditRow struct {
	At                                              time.Time
	Actor, Target, Tool, Outcome, Detail, Arguments string
}

// AuditView is the audit page.
type AuditView struct {
	Rows                                []AuditRow
	Actor, Tool, Target, Outcome, Query string
	Limit                               int
	Actors, Tools                       []string
}

// JobRow is one job in a list.
type JobRow struct {
	ID, Kind, Lab, Status, Error string
	// Command is the command line of a console job.
	Command  string
	Progress int
	Created  time.Time
	Duration string
}

// JobsView is the jobs page.
type JobsView struct {
	Rows                 []JobRow
	Kind, Lab, Status    string
	Kinds, Labs          []string
	Running, Failed, All int
}

// JobView is the job page.
type JobView struct {
	ID, Kind, Lab, Status, Error string
	Progress                     int
	Created                      time.Time
	Lines                        []LogLineView
	Terminal                     bool
	// LastSeq is the sequence of the last rendered line; the live stream resumes after it.
	LastSeq int64
	// Link points at the job's result, such as an investigated problem.
	Link, LinkLabel string
}

// LogLineView is one job event.
type LogLineView struct {
	Time, Level, Step, Message string
	// HTML is set for console output: escaped text with ANSI color spans.
	HTML string
}
