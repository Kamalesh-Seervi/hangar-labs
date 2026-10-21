package jobs

import (
	"context"
	"fmt"
	"sync"
)

// Reporter is handed to a job function to record progress. It is safe for
// concurrent use, e.g. by parallel install steps of a DAG.
type Reporter struct {
	runner *Runner
	jobID  string
	ctx    context.Context // the job context; used (without its cancellation) for bookkeeping

	mu       sync.Mutex
	seq      int64
	progress float64
}

// JobID returns the ID of the job being reported on.
func (rep *Reporter) JobID() string { return rep.jobID }

// Debug records a debug event.
func (rep *Reporter) Debug(step, msg string) { rep.emit(LevelDebug, step, msg, nil, "") }

// Info records an informational event.
func (rep *Reporter) Info(step, msg string) { rep.emit(LevelInfo, step, msg, nil, "") }

// Infof records a formatted informational event.
func (rep *Reporter) Infof(step, format string, args ...any) {
	rep.emit(LevelInfo, step, fmt.Sprintf(format, args...), nil, "")
}

// Warn records a warning.
func (rep *Reporter) Warn(step, msg string) { rep.emit(LevelWarn, step, msg, nil, "") }

// Error records an error event without failing the job; return an error from
// the job function to fail it.
func (rep *Reporter) Error(step, msg string) { rep.emit(LevelError, step, msg, nil, "") }

// Progress records overall completion in [0, 1] together with a message.
// Progress never moves backwards.
func (rep *Reporter) Progress(fraction float64, step, msg string) {
	fraction = min(max(fraction, 0), 1)
	rep.mu.Lock()
	fraction = max(fraction, rep.progress)
	rep.progress = fraction
	rep.mu.Unlock()
	rep.runner.persist(rep.ctx, "set job progress", func(ctx context.Context) error {
		return rep.runner.store.SetProgress(ctx, rep.jobID, fraction)
	})
	rep.emit(LevelInfo, step, msg, &fraction, "")
}

func (rep *Reporter) currentProgress() float64 {
	rep.mu.Lock()
	defer rep.mu.Unlock()
	return rep.progress
}

// emit persists and publishes an event. Holding the lock across both keeps
// publication order identical to sequence order.
func (rep *Reporter) emit(level Level, step, msg string, progress *float64, status Status) {
	rep.mu.Lock()
	defer rep.mu.Unlock()
	e := rep.nextLocked(level, step, msg, progress, status)
	rep.runner.persist(rep.ctx, "append job event", func(ctx context.Context) error {
		return rep.runner.store.AppendEvent(ctx, e)
	})
	rep.runner.bus.Publish(e)
}

// next allocates the next event without persisting it (used for the terminal
// event, which is persisted atomically with the final job state).
func (rep *Reporter) next(level Level, step, msg string, progress *float64, status Status) Event {
	rep.mu.Lock()
	defer rep.mu.Unlock()
	return rep.nextLocked(level, step, msg, progress, status)
}

func (rep *Reporter) nextLocked(level Level, step, msg string, progress *float64, status Status) Event {
	rep.seq++
	return Event{
		JobID: rep.jobID, Seq: rep.seq, At: rep.runner.now(), Level: level,
		Step: step, Message: msg, Progress: progress, Status: status,
	}
}
