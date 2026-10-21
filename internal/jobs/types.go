// Package jobs runs long-running operations (creating a lab, an AI
// investigation, a drill) in the background. Status and an ordered event log
// are persisted so jobs can be listed, followed live from the CLI or the web UI
// without gaps, cancelled, and recovered after a crash.
package jobs

import "time"

// Status is a job's lifecycle state.
type Status string

// Job statuses.
const (
	StatusPending   Status = "pending"
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusCanceled  Status = "canceled"
	// StatusInterrupted means hangar stopped (crash or shutdown) while the job ran.
	// Lab operations are idempotent, so re-running the command resumes the work.
	StatusInterrupted Status = "interrupted"
)

// Terminal reports whether the status is final.
func (s Status) Terminal() bool {
	switch s {
	case StatusSucceeded, StatusFailed, StatusCanceled, StatusInterrupted:
		return true
	default:
		return false
	}
}

// Job is a persisted background operation.
type Job struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Lab        string    `json:"lab,omitempty"`
	Ref        string    `json:"ref,omitempty"`
	Owner      string    `json:"-"`
	Status     Status    `json:"status"`
	Error      string    `json:"error,omitempty"`
	Progress   float64   `json:"progress"`
	CreatedAt  time.Time `json:"createdAt"`
	StartedAt  time.Time `json:"startedAt,omitzero"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
}

// Level is an event severity.
type Level string

// Event levels.
const (
	LevelDebug Level = "debug"
	LevelInfo  Level = "info"
	LevelWarn  Level = "warn"
	LevelError Level = "error"
)

// Event is one entry in a job's log. Seq is strictly increasing per job.
type Event struct {
	JobID    string    `json:"jobId"`
	Seq      int64     `json:"seq"`
	At       time.Time `json:"at"`
	Level    Level     `json:"level"`
	Step     string    `json:"step,omitempty"`
	Message  string    `json:"message"`
	Progress *float64  `json:"progress,omitempty"`
	// Status is set on lifecycle events (started / finished).
	Status Status `json:"status,omitempty"`
}

// Spec describes a job to start.
type Spec struct {
	Kind string
	Lab  string
	// Ref names the object the job acts on, e.g. "problem/<id>".
	Ref string
}

// ListOptions filters List. Zero values match everything; Limit defaults to 50.
type ListOptions struct {
	Lab    string
	Kind   string
	Status Status
	Limit  int
}
