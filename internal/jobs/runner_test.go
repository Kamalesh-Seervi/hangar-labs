package jobs

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/bus"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/idgen"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/store"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type fixture struct {
	db     *store.DB
	store  *SQLStore
	bus    *bus.Bus[Event]
	runDir string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(t.Context(), filepath.Join(dir, "hangar.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	b := bus.New[Event]()
	t.Cleanup(func() {
		b.Close()
		_ = db.Close()
	})
	return &fixture{db: db, store: NewSQLStore(db), bus: b, runDir: filepath.Join(dir, "run")}
}

func (f *fixture) runner(t *testing.T) *Runner {
	t.Helper()
	r, err := NewRunner(f.store, f.bus, Options{RunDir: f.runDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return r
}

func messages(evs []Event) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.Message)
	}
	return out
}

func TestRunSuccessRecordsOrderedEvents(t *testing.T) {
	f := newFixture(t)
	r := f.runner(t)
	job, err := r.Run(t.Context(), Spec{Kind: "lab.up", Lab: "dev"}, func(_ context.Context, rep *Reporter) error {
		rep.Info("cluster", "creating kind cluster")
		rep.Progress(0.5, "cluster", "cluster ready")
		rep.Progress(0.2, "argocd", "progress never moves backwards")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != StatusSucceeded || job.Progress != 1 || job.StartedAt.IsZero() || job.FinishedAt.IsZero() {
		t.Fatalf("job = %+v", job)
	}
	evs, err := r.Events(t.Context(), job.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := messages(evs)
	want := []string{"started", "creating kind cluster", "cluster ready", "progress never moves backwards", "succeeded"}
	if len(got) != len(want) {
		t.Fatalf("events = %q", got)
	}
	for i := range want {
		if got[i] != want[i] || evs[i].Seq != int64(i+1) {
			t.Fatalf("event %d = %q (seq %d), want %q", i, got[i], evs[i].Seq, want[i])
		}
	}
	if p := evs[3].Progress; p == nil || *p != 0.5 {
		t.Fatalf("progress must be monotonic, got %v", p)
	}
	if evs[0].Status != StatusRunning || evs[4].Status != StatusSucceeded {
		t.Fatal("lifecycle events must carry status")
	}
}

func TestRunFailurePreservesErrorKind(t *testing.T) {
	f := newFixture(t)
	r := f.runner(t)
	cause := errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "docker is not running"), "colima start")
	job, err := r.Run(t.Context(), Spec{Kind: "lab.up"}, func(context.Context, *Reporter) error { return cause })
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || len(errdefs.Hints(err)) != 1 {
		t.Fatalf("err = %v", err)
	}
	if job.Status != StatusFailed || job.Error != "docker is not running" {
		t.Fatalf("job = %+v", job)
	}
}

func TestPanicBecomesInternalFailure(t *testing.T) {
	f := newFixture(t)
	r := f.runner(t)
	job, err := r.Run(t.Context(), Spec{Kind: "buggy"}, func(context.Context, *Reporter) error { panic("nil map") })
	if !errdefs.Is(err, errdefs.KindInternal) || job.Status != StatusFailed {
		t.Fatalf("job = %+v, err = %v", job, err)
	}
}

func TestRunCancelledByContext(t *testing.T) {
	f := newFixture(t)
	r := f.runner(t)
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	go func() {
		<-started
		cancel()
	}()
	job, err := r.Run(ctx, Spec{Kind: "slow"}, func(ctx context.Context, _ *Reporter) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	if !errdefs.IsCanceled(err) || job.Status != StatusCanceled {
		t.Fatalf("job = %+v, err = %v", job, err)
	}
}

func TestCancelByID(t *testing.T) {
	f := newFixture(t)
	r := f.runner(t)
	ctx := t.Context()
	running := make(chan struct{})
	job, err := r.Start(ctx, Spec{Kind: "slow"}, func(ctx context.Context, _ *Reporter) error {
		close(running)
		<-ctx.Done()
		return context.Cause(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	<-running
	if err := r.Cancel(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	final, err := r.Wait(ctx, job.ID)
	if err != nil || final.Status != StatusCanceled {
		t.Fatalf("final = %+v, err = %v", final, err)
	}
	if err := r.Cancel(ctx, job.ID); !errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("cancel finished job err = %v", err)
	}
	if err := r.Cancel(ctx, idgen.New()); !errdefs.IsNotFound(err) {
		t.Fatalf("cancel unknown job err = %v", err)
	}
}

func TestShutdownInterruptsJobsAndRefusesNewOnes(t *testing.T) {
	f := newFixture(t)
	r, err := NewRunner(f.store, f.bus, Options{RunDir: f.runDir})
	if err != nil {
		t.Fatal(err)
	}
	running := make(chan struct{})
	job, err := r.Start(t.Context(), Spec{Kind: "slow"}, func(ctx context.Context, _ *Reporter) error {
		close(running)
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-running
	if err := r.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := f.store.Get(t.Context(), job.ID)
	if got.Status != StatusInterrupted {
		t.Fatalf("status = %s", got.Status)
	}
	if _, err := r.Start(t.Context(), Spec{Kind: "late"}, func(context.Context, *Reporter) error { return nil }); !errdefs.Is(err, errdefs.KindUnavailable) {
		t.Fatalf("start after shutdown err = %v", err)
	}
}

func TestRecoverOnlyTouchesDeadOwners(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	// A job left behind by a crashed process: its owner holds no lock.
	dead := Job{ID: idgen.New(), Kind: "lab.up", Owner: idgen.New(), Status: StatusRunning, CreatedAt: time.Now()}
	if err := f.store.Create(ctx, dead); err != nil {
		t.Fatal(err)
	}
	// A job of a live process (e.g. the daemon).
	live := f.runner(t)
	release := make(chan struct{})
	liveJob, err := live.Start(ctx, Spec{Kind: "watch"}, func(ctx context.Context, _ *Reporter) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer close(release)

	cli := f.runner(t)
	n, err := cli.Recover(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Recover = %d, %v", n, err)
	}
	if got, _ := f.store.Get(ctx, dead.ID); got.Status != StatusInterrupted || got.Error == "" {
		t.Fatalf("dead job = %+v", got)
	}
	if got, _ := f.store.Get(ctx, liveJob.ID); got.Status.Terminal() {
		t.Fatalf("live job must not be touched: %+v", got)
	}
}

func TestFollowIsLosslessUnderLag(t *testing.T) {
	f := newFixture(t)
	r := f.runner(t)
	ctx := t.Context()
	const n = 3000
	gate := make(chan struct{})
	job, err := r.Start(ctx, Spec{Kind: "chatty"}, func(_ context.Context, rep *Reporter) error {
		<-gate
		for range n {
			rep.Debug("", "tick")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var last int64
	var slow atomic.Int32
	final, err := r.Follow(ctx, job.ID, func(e Event) error {
		if e.Seq != last+1 {
			return errors.New("gap or duplicate in followed events")
		}
		last = e.Seq
		if e.Seq == 1 {
			close(gate) // start flooding only once we are subscribed
		}
		if slow.Add(1) < 50 {
			time.Sleep(2 * time.Millisecond) // lag behind to force drops on the bus
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != StatusSucceeded || last != n+2 {
		t.Fatalf("final = %s, last seq = %d, want %d", final.Status, last, n+2)
	}
}

func TestListAndPrune(t *testing.T) {
	f := newFixture(t)
	r := f.runner(t)
	ctx := t.Context()
	for _, lab := range []string{"dev", "dev", "work"} {
		if _, err := r.Run(ctx, Spec{Kind: "lab.up", Lab: lab}, func(context.Context, *Reporter) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	devJobs, err := r.List(ctx, ListOptions{Lab: "dev"})
	if err != nil || len(devJobs) != 2 {
		t.Fatalf("list dev = %d, %v", len(devJobs), err)
	}
	if !devJobs[0].CreatedAt.After(devJobs[1].CreatedAt) && devJobs[0].ID < devJobs[1].ID {
		t.Fatal("list must be newest first")
	}
	pruned, err := r.Prune(ctx, -time.Minute) // everything finished "before the future"
	if err != nil || pruned != 3 {
		t.Fatalf("pruned = %d, %v", pruned, err)
	}
	if left, _ := r.List(ctx, ListOptions{}); len(left) != 0 {
		t.Fatalf("left = %d", len(left))
	}
}

func TestAwaitReturnsOriginalError(t *testing.T) {
	f := newFixture(t)
	r := f.runner(t)
	cause := errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "docker is not running"), "colima start")
	job, err := r.Start(t.Context(), Spec{Kind: "lab.up"}, func(context.Context, *Reporter) error { return cause })
	if err != nil {
		t.Fatal(err)
	}
	err = r.Await(t.Context(), job.ID)
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || len(errdefs.Hints(err)) != 1 {
		t.Fatalf("Await = %v", err)
	}
	// Collected results are released; later calls fall back to the stored outcome.
	if err := r.Await(t.Context(), job.ID); err == nil || errdefs.Is(err, errdefs.KindFailedPrecondition) {
		t.Fatalf("second Await = %v", err)
	}
	ok, _ := r.Start(t.Context(), Spec{Kind: "noop"}, func(context.Context, *Reporter) error { return nil })
	if err := r.Await(t.Context(), ok.ID); err != nil {
		t.Fatal(err)
	}
}
