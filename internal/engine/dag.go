// Package engine reconciles labs: it plans the changes a blueprint requires
// and applies them by creating clusters, starting registries and installing
// modules in dependency order.
package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// TaskState is the outcome of one DAG task.
type TaskState string

// Task states.
const (
	TaskSucceeded TaskState = "succeeded"
	TaskFailed    TaskState = "failed"
	TaskSkipped   TaskState = "skipped"
	TaskCanceled  TaskState = "canceled"
)

// Task is one unit of work in a dependency graph.
type Task struct {
	ID   string
	Deps []string
	Run  func(ctx context.Context) error
}

// TaskResult reports how a task ended.
type TaskResult struct {
	State TaskState
	Err   error
}

// ErrDependencyFailed marks tasks skipped because a dependency did not succeed.
var ErrDependencyFailed = errors.New("dependency failed")

// RunDAG executes tasks as soon as all their dependencies succeed, at most
// parallelism at a time. A failed task does not stop unrelated tasks; its
// dependents are skipped. Cancelling ctx stops tasks that have not started.
// onStart and onDone (both optional) observe progress.
func RunDAG(ctx context.Context, tasks []Task, parallelism int, onStart func(id string), onDone func(id string, r TaskResult)) (map[string]TaskResult, error) {
	if parallelism <= 0 {
		parallelism = 1
	}
	byID := make(map[string]*Task, len(tasks))
	for i := range tasks {
		t := &tasks[i]
		if _, dup := byID[t.ID]; dup {
			return nil, fmt.Errorf("duplicate task %q", t.ID)
		}
		byID[t.ID] = t
	}
	for _, t := range tasks {
		for _, d := range t.Deps {
			if _, ok := byID[d]; !ok {
				return nil, fmt.Errorf("task %q depends on unknown task %q", t.ID, d)
			}
		}
	}
	if err := checkAcyclic(tasks, byID); err != nil {
		return nil, err
	}

	var (
		mu      sync.Mutex
		results = make(map[string]TaskResult, len(tasks))
		done    = make(map[string]chan struct{}, len(tasks))
		sem     = make(chan struct{}, parallelism)
		wg      sync.WaitGroup
	)
	for _, t := range tasks {
		done[t.ID] = make(chan struct{})
	}
	finish := func(id string, r TaskResult) {
		mu.Lock()
		results[id] = r
		mu.Unlock()
		if onDone != nil {
			onDone(id, r)
		}
		close(done[id])
	}
	for _, t := range tasks {
		wg.Go(func() {
			for _, d := range t.Deps {
				select {
				case <-done[d]:
				case <-ctx.Done():
					// The dependency observes the same cancellation and will finish.
					<-done[d]
				}
				mu.Lock()
				dep := results[d]
				mu.Unlock()
				if dep.State != TaskSucceeded {
					finish(t.ID, TaskResult{State: TaskSkipped, Err: fmt.Errorf("%w: %s", ErrDependencyFailed, d)})
					return
				}
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				finish(t.ID, TaskResult{State: TaskCanceled, Err: ctx.Err()})
				return
			}
			defer func() { <-sem }()
			if err := ctx.Err(); err != nil {
				finish(t.ID, TaskResult{State: TaskCanceled, Err: err})
				return
			}
			if onStart != nil {
				onStart(t.ID)
			}
			if err := t.Run(ctx); err != nil {
				state := TaskFailed
				if ctx.Err() != nil {
					state = TaskCanceled
				}
				finish(t.ID, TaskResult{State: state, Err: err})
				return
			}
			finish(t.ID, TaskResult{State: TaskSucceeded})
		})
	}
	wg.Wait()
	return results, nil
}

func checkAcyclic(tasks []Task, byID map[string]*Task) error {
	state := map[string]int{}
	var visit func(id string, path []string) error
	visit = func(id string, path []string) error {
		switch state[id] {
		case 1:
			return fmt.Errorf("dependency cycle through %q (%v)", id, append(path, id))
		case 2:
			return nil
		}
		state[id] = 1
		for _, d := range byID[id].Deps {
			if err := visit(d, append(path, id)); err != nil {
				return err
			}
		}
		state[id] = 2
		return nil
	}
	for _, t := range tasks {
		if err := visit(t.ID, nil); err != nil {
			return err
		}
	}
	return nil
}

// Reporter receives progress from long-running engine operations.
// *jobs.Reporter implements it.
type Reporter interface {
	Debug(step, msg string)
	Info(step, msg string)
	Infof(step, format string, args ...any)
	Warn(step, msg string)
	Error(step, msg string)
	Progress(fraction float64, step, msg string)
}
