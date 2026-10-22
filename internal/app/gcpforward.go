package app

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/portforward"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/gcpemu"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
)

// ForwardGCP forwards a lab's GCP emulators to this machine until ctx ends
// or a forward fails. Once every emulator listens, ready receives the
// variables that point client libraries at them; warn reports emulators
// that are not running.
func (a *App) ForwardGCP(ctx context.Context, labName string, ready func(vars []gcpemu.Var, started int), warn func(string)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t, err := a.LabTarget(ctx, labName)
	if err != nil {
		return err
	}
	pods, err := t.Clients.Kube.CoreV1().Pods(gcpemu.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/part-of=gcp-emulators"})
	if err != nil {
		return kube.Classify(err)
	}
	running := map[string]string{} // emulator -> pod
	for i := range pods.Items {
		if p := &pods.Items[i]; podReady(p) {
			running[p.Labels["app.kubernetes.io/name"]] = p.Name
		}
	}
	if len(running) == 0 {
		return errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "no emulator is running in lab %s", labName),
			"add the gcp profile to the lab's hangar.yaml and run 'hangar up'")
	}
	var (
		mu    sync.Mutex
		bound = map[string]int{}
		wg    sync.WaitGroup
		errs  = make(chan error, len(gcpemu.Emulators))
	)
	started := 0
	for _, e := range gcpemu.Emulators {
		pod, ok := running[e.Name]
		if !ok {
			if warn != nil {
				warn(e.Title + " is not running; skipped")
			}
			continue
		}
		ports := make([]string, 0, len(e.Ports))
		for _, p := range e.Ports {
			ports = append(ports, strconv.Itoa(freePortOr0(ctx, p.Local))+":"+strconv.Itoa(p.Remote))
		}
		started++
		wg.Add(1)
		go func() {
			var once sync.Once
			err := t.Clients.PortForward(ctx, gcpemu.Namespace, pod, ports, func(fp []portforward.ForwardedPort) {
				mu.Lock()
				bound[e.Name] = int(fp[0].Local)
				mu.Unlock()
				once.Do(wg.Done)
			})
			if err != nil && ctx.Err() == nil {
				errs <- fmt.Errorf("%s: %w", e.Title, err)
			}
		}()
	}
	allUp := make(chan struct{})
	go func() { wg.Wait(); close(allUp) }()
	select {
	case <-allUp:
	case err := <-errs:
		return err
	case <-ctx.Done():
		return nil
	}
	mu.Lock()
	vars := gcpemu.Local(bound)
	mu.Unlock()
	if ready != nil {
		ready(vars, started)
	}
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
		return nil
	}
}

func podReady(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodRunning || p.DeletionTimestamp != nil {
		return false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// freePortOr0 returns port if it is free on loopback, else 0 (any free port).
func freePortOr0(ctx context.Context, port int) int {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return 0
	}
	_ = l.Close()
	return port
}

// GCPForward is a running (or finished) emulator forward of the server.
type GCPForward struct {
	Lab     string       `json:"lab"`
	State   string       `json:"state"` // starting, forwarding, failed, stopped
	Started time.Time    `json:"started"`
	Vars    []gcpemu.Var `json:"vars,omitempty"`
	Count   int          `json:"count"`
	Error   string       `json:"error,omitempty"`
	Skipped []string     `json:"skipped,omitempty"`
}

// Forward states.
const (
	ForwardStarting   = "starting"
	ForwardForwarding = "forwarding"
	ForwardFailed     = "failed"
	ForwardStopped    = "stopped"
)

type gcpForwards struct {
	mu     sync.Mutex
	byLab  map[string]*forwardSession
	closed bool
}

type forwardSession struct {
	info   GCPForward
	cancel context.CancelFunc
	done   chan struct{}
}

// forwardStartTimeout bounds how long StartGCPForward waits for the
// emulators to listen.
const forwardStartTimeout = 45 * time.Second

// StartGCPForward forwards a lab's emulators from this process until
// StopGCPForward or Close, and returns once they listen (or fail).
func (a *App) StartGCPForward(ctx context.Context, labName string) (GCPForward, error) {
	f := &a.forwards
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return GCPForward{}, errdefs.New(errdefs.KindUnavailable, "hangar is shutting down")
	}
	if f.byLab == nil {
		f.byLab = map[string]*forwardSession{}
	}
	if s, ok := f.byLab[labName]; ok && (s.info.State == ForwardStarting || s.info.State == ForwardForwarding) {
		info := s.info
		f.mu.Unlock()
		return info, nil
	}
	fctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &forwardSession{info: GCPForward{Lab: labName, State: ForwardStarting, Started: time.Now()}, cancel: cancel, done: make(chan struct{})}
	f.byLab[labName] = s
	f.mu.Unlock()

	readyc := make(chan struct{})
	go func() {
		defer close(s.done)
		err := a.ForwardGCP(fctx, labName, func(vars []gcpemu.Var, started int) {
			f.mu.Lock()
			s.info.State, s.info.Vars, s.info.Count = ForwardForwarding, vars, started
			f.mu.Unlock()
			close(readyc)
		}, func(msg string) {
			f.mu.Lock()
			s.info.Skipped = append(s.info.Skipped, msg)
			f.mu.Unlock()
		})
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case err != nil:
			s.info.State, s.info.Error = ForwardFailed, err.Error()
			a.Log.Warn("GCP emulator forward stopped", "lab", labName, "err", err)
		default:
			s.info.State = ForwardStopped
		}
	}()
	timer := time.NewTimer(forwardStartTimeout)
	defer timer.Stop()
	select {
	case <-readyc:
	case <-s.done:
	case <-timer.C:
		cancel()
		<-s.done
		return a.forward(labName), errdefs.New(errdefs.KindDeadlineExceeded, "the emulators did not start forwarding in time")
	case <-ctx.Done():
		// The forward keeps starting in the background.
	}
	info := a.forward(labName)
	if info.State == ForwardFailed {
		return info, errdefs.New(errdefs.KindUnavailable, info.Error)
	}
	return info, nil
}

// StopGCPForward stops a lab's forward. It reports whether one was running.
func (a *App) StopGCPForward(labName string) bool {
	f := &a.forwards
	f.mu.Lock()
	s, ok := f.byLab[labName]
	f.mu.Unlock()
	if !ok {
		return false
	}
	s.cancel()
	<-s.done
	return true
}

// GCPForwards lists the forwards started by this process, by lab.
func (a *App) GCPForwards() []GCPForward {
	f := &a.forwards
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]GCPForward, 0, len(f.byLab))
	for _, s := range f.byLab {
		info := s.info
		info.Vars = slices.Clone(info.Vars)
		info.Skipped = slices.Clone(info.Skipped)
		out = append(out, info)
	}
	slices.SortFunc(out, func(x, y GCPForward) int {
		switch {
		case x.Lab < y.Lab:
			return -1
		case x.Lab > y.Lab:
			return 1
		}
		return 0
	})
	return out
}

func (a *App) forward(labName string) GCPForward {
	f := &a.forwards
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.byLab[labName]; ok {
		return s.info
	}
	return GCPForward{Lab: labName, State: ForwardStopped}
}

// stopForwards ends every forward; Close calls it.
func (a *App) stopForwards() {
	f := &a.forwards
	f.mu.Lock()
	f.closed = true
	sessions := make([]*forwardSession, 0, len(f.byLab))
	for _, s := range f.byLab {
		sessions = append(sessions, s)
	}
	f.mu.Unlock()
	for _, s := range sessions {
		s.cancel()
		<-s.done
	}
}
