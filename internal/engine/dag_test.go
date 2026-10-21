package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

func TestRunDAGOrderAndParallelism(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var running, peak atomic.Int32
		var mu sync.Mutex
		var order []string
		work := func(id string) func(context.Context) error {
			return func(context.Context) error {
				n := running.Add(1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				time.Sleep(time.Second)
				running.Add(-1)
				mu.Lock()
				order = append(order, id)
				mu.Unlock()
				return nil
			}
		}
		tasks := []Task{
			{ID: "cert-manager", Run: work("cert-manager")},
			{ID: "envoy", Run: work("envoy")},
			{ID: "loki", Run: work("loki")},
			{ID: "tempo", Run: work("tempo")},
			{ID: "gateway", Deps: []string{"cert-manager", "envoy"}, Run: work("gateway")},
			{ID: "argocd", Deps: []string{"gateway"}, Run: work("argocd")},
		}
		results, err := RunDAG(t.Context(), tasks, 2, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		for id, r := range results {
			if r.State != TaskSucceeded {
				t.Fatalf("%s = %+v", id, r)
			}
		}
		if peak.Load() != 2 {
			t.Fatalf("peak parallelism = %d, want 2", peak.Load())
		}
		idx := func(id string) int { return slices.Index(order, id) }
		if idx("gateway") < idx("cert-manager") || idx("gateway") < idx("envoy") || idx("argocd") < idx("gateway") {
			t.Fatalf("dependency order violated: %v", order)
		}
	})
}

func TestRunDAGStartsTasksAsSoonAsTheirDepsFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		started := map[string]time.Duration{}
		var mu sync.Mutex
		sleep := func(d time.Duration) func(context.Context) error {
			return func(context.Context) error { time.Sleep(d); return nil }
		}
		tasks := []Task{
			{ID: "fast", Run: sleep(time.Second)},
			{ID: "slow", Run: sleep(10 * time.Second)},
			{ID: "after-fast", Deps: []string{"fast"}, Run: sleep(time.Second)},
		}
		_, err := RunDAG(t.Context(), tasks, 4, func(id string) {
			mu.Lock()
			started[id] = time.Since(start)
			mu.Unlock()
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if started["after-fast"] != time.Second {
			t.Fatalf("after-fast started at %v; it must not wait for unrelated tasks", started["after-fast"])
		}
	})
}

func TestRunDAGFailureSkipsOnlyDependents(t *testing.T) {
	t.Parallel()
	boom := errors.New("helm install timed out")
	var ran sync.Map
	ok := func(id string) func(context.Context) error {
		return func(context.Context) error { ran.Store(id, true); return nil }
	}
	tasks := []Task{
		{ID: "a", Run: func(context.Context) error { return boom }},
		{ID: "b", Deps: []string{"a"}, Run: ok("b")},
		{ID: "c", Deps: []string{"b"}, Run: ok("c")},
		{ID: "d", Run: ok("d")},
	}
	var dones atomic.Int32
	results, err := RunDAG(t.Context(), tasks, 3, nil, func(string, TaskResult) { dones.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	if results["a"].State != TaskFailed || !errors.Is(results["a"].Err, boom) {
		t.Fatalf("a = %+v", results["a"])
	}
	for _, id := range []string{"b", "c"} {
		if results[id].State != TaskSkipped || !errors.Is(results[id].Err, ErrDependencyFailed) {
			t.Fatalf("%s = %+v", id, results[id])
		}
		if _, did := ran.Load(id); did {
			t.Fatalf("%s must not run", id)
		}
	}
	if results["d"].State != TaskSucceeded || dones.Load() != 4 {
		t.Fatalf("d = %+v, done callbacks = %d", results["d"], dones.Load())
	}
}

func TestRunDAGCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		tasks := []Task{
			{ID: "long", Run: func(ctx context.Context) error {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Hour):
					return nil
				}
			}},
			{ID: "next", Deps: []string{"long"}, Run: func(context.Context) error { return nil }},
			{ID: "queued", Run: func(context.Context) error { return nil }},
		}
		go func() {
			time.Sleep(time.Second)
			cancel()
		}()
		results, err := RunDAG(ctx, tasks, 1, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if results["long"].State != TaskCanceled || results["next"].State != TaskSkipped {
			t.Fatalf("results = %+v", results)
		}
		if s := results["queued"].State; s != TaskCanceled && s != TaskSucceeded {
			t.Fatalf("queued = %+v", results["queued"])
		}
	})
}

func TestRunDAGValidation(t *testing.T) {
	t.Parallel()
	noop := func(context.Context) error { return nil }
	cases := [][]Task{
		{{ID: "a", Run: noop}, {ID: "a", Run: noop}},
		{{ID: "a", Deps: []string{"ghost"}, Run: noop}},
		{{ID: "a", Deps: []string{"b"}, Run: noop}, {ID: "b", Deps: []string{"a"}, Run: noop}},
	}
	for i, tasks := range cases {
		if _, err := RunDAG(t.Context(), tasks, 2, nil, nil); err == nil {
			t.Errorf("case %d: expected a validation error", i)
		}
	}
}
