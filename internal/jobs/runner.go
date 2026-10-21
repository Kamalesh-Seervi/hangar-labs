package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/bus"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/idgen"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/telemetry"
)

// Func is the work a job performs. It must return promptly once ctx is done.
type Func func(ctx context.Context, rep *Reporter) error

// ErrCanceledByUser is the cancellation cause used by Cancel.
var ErrCanceledByUser = errors.New("canceled by user")

var errShutdown = errors.New("hangar is shutting down")

const (
	storeTimeout       = 10 * time.Second
	crossProcessPoll   = 500 * time.Millisecond
	interruptedMessage = "hangar exited while the job was running; re-run the command to resume"
)

// Options configures a Runner.
type Options struct {
	// RunDir holds per-runner liveness lock files (required).
	RunDir string
	Logger *slog.Logger
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Runner executes jobs in background goroutines.
type Runner struct {
	store  Store
	bus    *bus.Bus[Event]
	log    *slog.Logger
	now    func() time.Time
	owner  string
	runDir string
	lock   *fsutil.FileLock

	baseCtx context.Context
	stopAll context.CancelCauseFunc

	mu      sync.Mutex
	active  map[string]*handle
	results map[string]error // outcomes of finished local jobs, until Await collects them
	closed  bool
	wg      sync.WaitGroup
}

type handle struct {
	cancel context.CancelCauseFunc
	unlink func() bool
	done   chan struct{}
	err    error // written before done is closed
}

// NewRunner creates a runner. The runner holds a liveness lock until Shutdown
// so other hangar processes can tell its jobs are still alive.
func NewRunner(st Store, b *bus.Bus[Event], o Options) (*Runner, error) {
	if o.RunDir == "" {
		return nil, errors.New("jobs: Options.RunDir is required")
	}
	if o.Logger == nil {
		o.Logger = telemetry.Discard()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if err := os.MkdirAll(o.RunDir, 0o700); err != nil {
		return nil, err
	}
	owner := idgen.New()
	lock, err := fsutil.TryLock(ownerLockPath(o.RunDir, owner), "job runner")
	if err != nil {
		return nil, fmt.Errorf("acquiring runner lock: %w", err)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	return &Runner{
		store: st, bus: b, log: o.Logger, now: o.Now, owner: owner, runDir: o.RunDir, lock: lock,
		baseCtx: ctx, stopAll: cancel, active: make(map[string]*handle), results: make(map[string]error),
	}, nil
}

func ownerLockPath(runDir, owner string) string {
	return filepath.Join(runDir, "runner-"+owner+".lock")
}

// Recover finalizes jobs left pending or running by hangar processes that no
// longer exist. Jobs of live processes (e.g. the daemon) are left alone.
func (r *Runner) Recover(ctx context.Context) (int64, error) {
	owners, err := r.store.ActiveOwners(ctx)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, o := range owners {
		if o == r.owner {
			continue
		}
		if o != "" && idgen.Valid(o) {
			path := ownerLockPath(r.runDir, o)
			probe, err := fsutil.TryLock(path, "recovery probe")
			if errdefs.IsConflict(err) {
				continue // owner still alive
			}
			if err != nil {
				return total, err
			}
			_ = probe.Unlock()
			_ = os.Remove(path)
		}
		n, err := r.store.MarkInterrupted(ctx, o, r.now(), interruptedMessage)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// Start records a job and runs fn in the background. ctx only bounds the
// bookkeeping; the job itself runs until it finishes, is cancelled, or the
// runner shuts down.
func (r *Runner) Start(ctx context.Context, spec Spec, fn Func) (Job, error) {
	if spec.Kind == "" || fn == nil {
		return Job{}, errdefs.New(errdefs.KindInvalidArgument, "job kind and function are required")
	}
	if r.isClosed() {
		return Job{}, errdefs.New(errdefs.KindUnavailable, "job runner is shutting down")
	}
	now := r.now()
	job := Job{ID: idgen.NewAt(now), Kind: spec.Kind, Lab: spec.Lab, Ref: spec.Ref, Owner: r.owner, Status: StatusPending, CreatedAt: now}
	if err := r.store.Create(ctx, job); err != nil {
		return Job{}, fmt.Errorf("recording job: %w", err)
	}
	jctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	// Jobs outlive the request that started them (values are inherited, its
	// cancellation is not) but stop when the runner shuts down.
	unlink := context.AfterFunc(r.baseCtx, func() { cancel(context.Cause(r.baseCtx)) }) //nolint:contextcheck // deliberate link to the runner lifecycle
	h := &handle{cancel: cancel, done: make(chan struct{}), unlink: unlink}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		unlink()
		cancel(errShutdown)
		_, _ = r.store.MarkInterrupted(context.WithoutCancel(ctx), r.owner, r.now(), errShutdown.Error())
		return Job{}, errdefs.New(errdefs.KindUnavailable, "job runner is shutting down")
	}
	r.active[job.ID] = h
	r.wg.Add(1)
	r.mu.Unlock()

	go r.execute(jctx, job, h, fn)
	return job, nil
}

// Run starts a job and waits for it. Cancelling ctx cancels the job and waits
// for it to stop. The returned error is the job function's own error, so its
// kind (and exit code) is preserved.
func (r *Runner) Run(ctx context.Context, spec Spec, fn Func) (Job, error) {
	job, err := r.Start(ctx, spec, fn)
	if err != nil {
		return Job{}, err
	}
	h := r.handle(job.ID)
	if h != nil {
		select {
		case <-h.done:
		case <-ctx.Done():
			h.cancel(ErrCanceledByUser)
			<-h.done
		}
	}
	final, err := r.store.Get(context.WithoutCancel(ctx), job.ID)
	if err != nil {
		return job, err
	}
	if h != nil {
		return final, h.err
	}
	return final, nil
}

func (r *Runner) execute(ctx context.Context, job Job, h *handle, fn Func) {
	defer r.wg.Done()
	rep := &Reporter{runner: r, jobID: job.ID, ctx: ctx}

	job.Status = StatusRunning
	job.StartedAt = r.now()
	r.persist(ctx, "mark job running", func(c context.Context) error { return r.store.Update(c, job) })
	rep.emit(LevelInfo, "", "started", nil, StatusRunning)

	err := r.call(ctx, fn, rep)

	job.FinishedAt = r.now()
	level, msg := LevelInfo, "succeeded"
	switch {
	case err == nil:
		job.Status, job.Progress = StatusSucceeded, 1
	case errors.Is(context.Cause(ctx), errShutdown):
		job.Status, job.Error, level, msg = StatusInterrupted, interruptedMessage, LevelWarn, "interrupted: "+errShutdown.Error()
	case errdefs.IsCanceled(err) || errors.Is(context.Cause(ctx), ErrCanceledByUser):
		job.Status, job.Error, level, msg = StatusCanceled, ErrCanceledByUser.Error(), LevelWarn, "canceled"
	default:
		job.Status, job.Error, level, msg = StatusFailed, err.Error(), LevelError, "failed: "+err.Error()
	}
	job.Progress = max(job.Progress, rep.currentProgress())
	terminal := rep.next(level, "", msg, nil, job.Status)
	r.persist(ctx, "finish job", func(c context.Context) error { return r.store.Finish(c, job, terminal) })
	r.bus.Publish(terminal)

	h.err = err
	r.mu.Lock()
	delete(r.active, job.ID)
	r.results[job.ID] = err
	r.mu.Unlock()
	h.unlink()
	h.cancel(nil)
	close(h.done)
}

func (r *Runner) call(ctx context.Context, fn Func, rep *Reporter) (err error) {
	defer func() {
		if p := recover(); p != nil {
			r.log.Error("job panicked", "job", rep.jobID, "panic", p, "stack", string(debug.Stack()))
			err = errdefs.Newf(errdefs.KindInternal, "internal error: %v (this is a bug, please report it)", p)
		}
	}()
	return fn(ctx, rep)
}

// persist runs a bookkeeping write that must succeed even when the job context
// has been cancelled: it keeps ctx's values but not its cancellation, and has
// its own timeout. Failures are logged, not fatal.
func (r *Runner) persist(ctx context.Context, what string, fn func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := fn(ctx); err != nil {
		r.log.Warn("job bookkeeping failed", "op", what, "err", err)
	}
}

// Cancel requests cancellation of a job running in this process.
func (r *Runner) Cancel(ctx context.Context, id string) error {
	if h := r.handle(id); h != nil {
		h.cancel(ErrCanceledByUser)
		return nil
	}
	j, err := r.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if j.Status.Terminal() {
		return errdefs.Newf(errdefs.KindFailedPrecondition, "job %s already %s", id, j.Status)
	}
	return errdefs.WithHint(
		errdefs.Newf(errdefs.KindFailedPrecondition, "job %s is running in another hangar process", id),
		"cancel it where it was started (another terminal or the hangar daemon)")
}

// Wait blocks until the job is terminal or ctx is done.
func (r *Runner) Wait(ctx context.Context, id string) (Job, error) {
	if h := r.handle(id); h != nil {
		select {
		case <-h.done:
		case <-ctx.Done():
			return Job{}, ctx.Err()
		}
	}
	t := time.NewTicker(crossProcessPoll)
	defer t.Stop()
	for {
		j, err := r.store.Get(ctx, id)
		if err != nil || j.Status.Terminal() {
			return j, err
		}
		select {
		case <-ctx.Done():
			return j, ctx.Err()
		case <-t.C:
		}
	}
}

// Follow calls visit for every event of a job in order, replaying history
// first and then streaming live events, until the job is terminal. If the live
// subscription lags, missing events are backfilled from the store, so visit
// never sees a gap or a duplicate.
func (r *Runner) Follow(ctx context.Context, id string, visit func(Event) error) (Job, error) {
	sub := r.bus.Subscribe(1024, func(e Event) bool { return e.JobID == id })
	defer sub.Close()

	var last int64
	replay := func() error {
		evs, err := r.store.Events(ctx, id, last, 0)
		if err != nil {
			return err
		}
		for _, e := range evs {
			if err := visit(e); err != nil {
				return err
			}
			last = e.Seq
		}
		return nil
	}
	if err := replay(); err != nil {
		return Job{}, err
	}
	job, err := r.store.Get(ctx, id)
	if err != nil {
		return Job{}, err
	}
	if job.Status.Terminal() {
		// The terminal event is committed together with the status (Store.Finish).
		return job, replay()
	}
	// Jobs owned by another process publish on that process's bus, so they are
	// followed by polling the store instead.
	var pollC <-chan time.Time
	if r.handle(id) == nil {
		poll := time.NewTicker(crossProcessPoll)
		defer poll.Stop()
		pollC = poll.C
	}
	for {
		select {
		case <-ctx.Done():
			return job, ctx.Err()
		case e, ok := <-sub.C():
			if !ok {
				return r.store.Get(context.WithoutCancel(ctx), id)
			}
			if e.Seq > last+1 {
				// We lagged behind; events are persisted before they are
				// published, so the store has everything up to e.
				if err := replay(); err != nil {
					return job, err
				}
			}
			if e.Seq > last { // contiguous, or e itself failed to persist
				if err := visit(e); err != nil {
					return job, err
				}
				last = e.Seq
			}
			if e.Status.Terminal() {
				return r.store.Get(ctx, id)
			}
		case <-pollC:
			if err := replay(); err != nil {
				return job, err
			}
			if job, err = r.store.Get(ctx, id); err != nil || job.Status.Terminal() {
				if err == nil {
					err = replay()
				}
				return job, err
			}
		}
	}
}

// Await waits for a job started by this runner and returns the job
// function's own error (preserving its kind and hints). For jobs of other
// processes it derives an error from the recorded outcome.
func (r *Runner) Await(ctx context.Context, id string) error {
	if h := r.handle(id); h != nil {
		select {
		case <-h.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.mu.Lock()
	err, ok := r.results[id]
	delete(r.results, id)
	r.mu.Unlock()
	if ok {
		return err
	}
	job, err := r.Wait(ctx, id)
	if err != nil {
		return err
	}
	switch job.Status {
	case StatusSucceeded:
		return nil
	case StatusCanceled:
		return errdefs.Wrap(errdefs.KindCanceled, ErrCanceledByUser)
	default:
		return errdefs.Newf(errdefs.KindUnknown, "job %s %s: %s", id, job.Status, job.Error)
	}
}

// Get returns a job.
func (r *Runner) Get(ctx context.Context, id string) (Job, error) { return r.store.Get(ctx, id) }

// List returns jobs, newest first.
func (r *Runner) List(ctx context.Context, o ListOptions) ([]Job, error) { return r.store.List(ctx, o) }

// Events returns stored events after afterSeq.
func (r *Runner) Events(ctx context.Context, id string, afterSeq int64, limit int) ([]Event, error) {
	return r.store.Events(ctx, id, afterSeq, limit)
}

// Prune deletes finished jobs older than age.
func (r *Runner) Prune(ctx context.Context, age time.Duration) (int64, error) {
	return r.store.PruneFinished(ctx, r.now().Add(-age))
}

// Shutdown cancels running jobs (marking them interrupted) and waits for them
// to stop, then releases the runner's liveness lock.
func (r *Runner) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.stopAll(errShutdown)

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return fmt.Errorf("waiting for jobs to stop: %w", ctx.Err())
	}
	path := ownerLockPath(r.runDir, r.owner)
	err := r.lock.Unlock()
	_ = os.Remove(path)
	return err
}

func (r *Runner) handle(id string) *handle {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[id]
}

func (r *Runner) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}
