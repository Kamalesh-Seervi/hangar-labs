package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/cloudrun"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/kube"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/lab"
)

// cloudRunLab is a lab's clients and the gateway port its URLs use.
type cloudRunLab struct {
	clients   *kube.Clients
	httpsPort int
}

// cloudRunTarget connects to a lab that runs Knative Serving.
func (a *App) cloudRunTarget(ctx context.Context, name string) (*cloudRunLab, error) {
	db, err := a.DB(ctx)
	if err != nil {
		return nil, err
	}
	rec, err := lab.NewStore(db).Get(ctx, name)
	if err != nil {
		return nil, err
	}
	t, err := a.LabTarget(ctx, name)
	if err != nil {
		return nil, err
	}
	gk := schema.GroupKind{Group: cloudrun.ServiceGVR.Group, Kind: "Service"}
	if _, err := t.Clients.Mapper.RESTMapping(gk, cloudrun.ServiceGVR.Version); err != nil {
		if meta.IsNoMatchError(err) {
			return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "lab %s does not run Knative Serving", name),
				"add the gcp profile to the lab's hangar.yaml (profiles: [gcp]) and run 'hangar up'")
		}
		return nil, kube.Classify(err)
	}
	return &cloudRunLab{clients: t.Clients, httpsPort: rec.HTTPSPort}, nil
}

// CloudRunDeploy applies a Knative Service to a lab. With wait > 0 it waits
// that long for the service to become ready, reporting progress.
func (a *App) CloudRunDeploy(ctx context.Context, labName string, svc *unstructured.Unstructured, wait time.Duration, progress func(string)) (cloudrun.Summary, error) {
	t, err := a.cloudRunTarget(ctx, labName)
	if err != nil {
		return cloudrun.Summary{}, err
	}
	ns := svc.GetNamespace()
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{cloudrun.LabelManagedBy: cloudrun.ManagedBy}}}
	if _, err := t.clients.Kube.CoreV1().Namespaces().Create(ctx, nsObj, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return cloudrun.Summary{}, kube.Classify(err)
	}
	if _, err := t.clients.Applier().Apply(ctx, []*unstructured.Unstructured{svc}, kube.ApplyOptions{DefaultNamespace: ns, Force: true}); err != nil {
		return cloudrun.Summary{}, err
	}
	if wait <= 0 {
		return t.summary(ctx, ns, svc.GetName())
	}
	return t.waitReady(ctx, ns, svc.GetName(), wait, progress)
}

// Polling of services and their pods while waiting for a deploy.
const (
	cloudRunPoll    = 2 * time.Second
	cloudRunRequest = 15 * time.Second
)

// waitReady polls a service until its latest generation is ready, it
// fails, or wait is over. Requests run under ctx rather than the wait
// deadline, so running out of time is always reported as such, with the
// reason the service is not ready: often a problem of the revision's pods
// that Knative only reports as "deploying", such as a missing Secret.
func (t *cloudRunLab) waitReady(ctx context.Context, ns, name string, wait time.Duration, progress func(string)) (cloudrun.Summary, error) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(cloudRunPoll)
	defer tick.Stop()
	var s cloudrun.Summary
	var trouble, lastReason, lastTrouble string
	report := func(msg string, last *string) {
		if msg != *last {
			*last = msg
			if msg != "" && progress != nil {
				progress(msg)
			}
		}
	}
	for {
		rctx, cancel := context.WithTimeout(ctx, cloudRunRequest)
		u, err := t.clients.Dynamic.Resource(cloudrun.ServiceGVR).Namespace(ns).Get(rctx, name, metav1.GetOptions{})
		cancel()
		err = kube.Classify(err)
		switch {
		case ctx.Err() != nil:
			return s, ctx.Err()
		case err != nil && !errdefs.IsTransient(err):
			return s, err
		case err == nil:
			s = cloudrun.Summarize(u, t.httpsPort)
			observed, _, _ := unstructured.NestedInt64(u.Object, "status", "observedGeneration")
			current := observed == u.GetGeneration()
			if current && s.Ready {
				return s, nil
			}
			if rev, _, _ := unstructured.NestedString(u.Object, "status", "latestCreatedRevisionName"); rev != "" {
				trouble = t.podTrouble(ctx, ns, rev)
			}
			if current && failed(u) {
				return s, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "service %s/%s is not ready: %s", ns, name, notReady(s.Reason, trouble)),
					"see 'hangar problems', or describe the revision's pods")
			}
			report(s.Reason, &lastReason)
			report(trouble, &lastTrouble)
		}
		select {
		case <-ctx.Done():
			return s, ctx.Err()
		case <-deadline.C:
			return s, errdefs.WithHint(errdefs.Newf(errdefs.KindDeadlineExceeded, "service %s/%s was not ready within %s: %s", ns, name, wait, notReady(s.Reason, trouble)),
				"it may still become ready: check 'hangar cloudrun list', or 'hangar problems'")
		case <-tick.C:
		}
	}
}

// notReady explains why a service is not ready, preferring what its pods
// report over Knative's summary.
func notReady(reason, trouble string) string {
	switch {
	case trouble != "":
		return trouble
	case reason != "":
		return reason
	default:
		return "no status reported yet"
	}
}

// podWaitingTrouble lists container waiting reasons that keep a pod from
// starting until something changes, as opposed to normal startup.
var podWaitingTrouble = map[string]bool{
	"CreateContainerConfigError": true, // a missing Secret or ConfigMap
	"CreateContainerError":       true,
	"RunContainerError":          true,
	"ErrImagePull":               true,
	"ImagePullBackOff":           true,
	"InvalidImageName":           true,
	"ErrImageNeverPull":          true,
	"CrashLoopBackOff":           true,
}

// podTrouble describes why a revision's pods do not start: a container stuck
// waiting or a pod that cannot be scheduled. It returns "" when there is
// nothing to report or the pods cannot be read.
func (t *cloudRunLab) podTrouble(ctx context.Context, ns, revision string) string {
	ctx, cancel := context.WithTimeout(ctx, cloudRunRequest)
	defer cancel()
	pods, err := t.clients.Kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: knativeRevisionLabel + "=" + revision})
	if err != nil {
		return ""
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		statuses := slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
		for j := range statuses {
			cs := &statuses[j]
			w := cs.State.Waiting
			if w == nil || !podWaitingTrouble[w.Reason] {
				continue
			}
			msg := fmt.Sprintf("pod %s: container %s: %s", p.Name, cs.Name, w.Reason)
			if m := strings.Join(strings.Fields(w.Message), " "); m != "" {
				msg += ": " + truncateRunes(m, 300)
			}
			if last := cs.LastTerminationState.Terminated; w.Reason == "CrashLoopBackOff" && last != nil {
				msg += fmt.Sprintf(" (last exit code %d)", last.ExitCode)
			}
			return msg
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
				return fmt.Sprintf("pod %s cannot be scheduled: %s", p.Name, truncateRunes(strings.Join(strings.Fields(c.Message), " "), 300))
			}
		}
	}
	return ""
}

// knativeRevisionLabel names the revision on Knative's pods.
const knativeRevisionLabel = "serving.knative.dev/revision"

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// failed reports a Ready=False condition with a reason Knative gives for
// errors that do not fix themselves (as opposed to progress).
func failed(u *unstructured.Unstructured) bool {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		cm, _ := c.(map[string]any)
		if cm["type"] == "Ready" && cm["status"] == "False" {
			return true
		}
	}
	return false
}

func (t *cloudRunLab) summary(ctx context.Context, ns, name string) (cloudrun.Summary, error) {
	u, err := t.clients.Dynamic.Resource(cloudrun.ServiceGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return cloudrun.Summary{}, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "no service %s in namespace %s", name, ns), "list services with 'hangar cloudrun list'")
		}
		return cloudrun.Summary{}, kube.Classify(err)
	}
	return cloudrun.Summarize(u, t.httpsPort), nil
}

// CloudRunGet returns one service.
func (a *App) CloudRunGet(ctx context.Context, labName, ns, name string) (cloudrun.Summary, error) {
	t, err := a.cloudRunTarget(ctx, labName)
	if err != nil {
		return cloudrun.Summary{}, err
	}
	return t.summary(ctx, ns, name)
}

// CloudRunList lists services in a namespace ("" for all).
func (a *App) CloudRunList(ctx context.Context, labName, ns string) ([]cloudrun.Summary, error) {
	t, err := a.cloudRunTarget(ctx, labName)
	if err != nil {
		return nil, err
	}
	list, err := t.clients.Dynamic.Resource(cloudrun.ServiceGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, kube.Classify(err)
	}
	out := make([]cloudrun.Summary, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, cloudrun.Summarize(&list.Items[i], t.httpsPort))
	}
	cloudrun.SortSummaries(out)
	return out, nil
}

// CloudRunDelete deletes a service.
func (a *App) CloudRunDelete(ctx context.Context, labName, ns, name string) error {
	t, err := a.cloudRunTarget(ctx, labName)
	if err != nil {
		return err
	}
	err = t.clients.Dynamic.Resource(cloudrun.ServiceGVR).Namespace(ns).Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "no service %s in namespace %s", name, ns), "list services with 'hangar cloudrun list'")
	}
	if err != nil {
		return kube.Classify(fmt.Errorf("deleting %s/%s: %w", ns, name, err))
	}
	return nil
}
