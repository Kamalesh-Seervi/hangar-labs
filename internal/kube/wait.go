package kube

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fluxcd/cli-utils/pkg/kstatus/status"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// ObjectStatus is the readiness of one object.
type ObjectStatus struct {
	Object  string `json:"object"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

func (s ObjectStatus) String() string {
	if s.Message == "" {
		return s.Object + ": " + s.Status
	}
	return s.Object + ": " + s.Message
}

// WaitOptions configures WaitReady.
type WaitOptions struct {
	// Interval between polls (default 2s).
	Interval         time.Duration
	DefaultNamespace string
	// OnProgress receives the objects that are not ready yet after each poll.
	OnProgress func(pending []ObjectStatus)
}

// NeedsWait reports whether readiness of a kind is meaningful to wait for.
// Status-less kinds (ConfigMaps, RBAC, ...) and kinds that legitimately stay
// pending on a laptop (LoadBalancer Services, unbound PVCs) are skipped.
func NeedsWait(gvk schema.GroupVersionKind) bool {
	switch gvk.Group {
	case "apps":
		return gvk.Kind == "Deployment" || gvk.Kind == "StatefulSet" || gvk.Kind == "DaemonSet" || gvk.Kind == "ReplicaSet"
	case "batch":
		return gvk.Kind == "Job"
	case "":
		return gvk.Kind == "Pod"
	case "apiextensions.k8s.io":
		return gvk.Kind == "CustomResourceDefinition"
	default:
		return !isBuiltinGroup(gvk.Group) // custom resources usually report conditions
	}
}

// WaitReady polls objs until kstatus reports every one as Current. It fails
// fast when an object reports Failed, and on timeout lists what is still
// pending and why.
func (a *Applier) WaitReady(ctx context.Context, objs []*unstructured.Unstructured, o WaitOptions) error {
	interval := o.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	var targets []*unstructured.Unstructured
	for _, obj := range objs {
		if NeedsWait(obj.GroupVersionKind()) {
			targets = append(targets, obj)
		}
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	var pending []ObjectStatus
	for {
		select {
		case <-ctx.Done():
			return waitTimeoutError(ctx, pending)
		case <-timer.C:
		}
		current := make([]ObjectStatus, 0, len(pending))
		for _, obj := range targets {
			st, err := a.objectStatus(ctx, obj, o.DefaultNamespace)
			if err != nil {
				if ctx.Err() != nil {
					// The time ran out during this poll: report the last
					// complete one rather than the interrupted request.
					if len(pending) == 0 {
						pending = current
					}
					return waitTimeoutError(ctx, pending)
				}
				return err
			}
			switch st.Status {
			case status.CurrentStatus.String():
			case status.FailedStatus.String():
				return errdefs.Newf(errdefs.KindFailedPrecondition, "%s failed: %s", st.Object, st.Message)
			default:
				current = append(current, st)
			}
		}
		pending = current
		if len(pending) == 0 {
			return nil
		}
		if o.OnProgress != nil {
			o.OnProgress(pending)
		}
		timer.Reset(interval)
	}
}

func (a *Applier) objectStatus(ctx context.Context, obj *unstructured.Unstructured, defaultNS string) (ObjectStatus, error) {
	desc := Describe(obj)
	live, err := a.Get(ctx, obj, defaultNS)
	switch {
	case errdefs.IsNotFound(err):
		return ObjectStatus{Object: desc, Status: status.NotFoundStatus.String(), Message: "not found yet"}, nil
	case errdefs.IsTransient(err) && ctx.Err() == nil:
		return ObjectStatus{Object: desc, Status: status.UnknownStatus.String(), Message: err.Error()}, nil
	case err != nil:
		return ObjectStatus{}, fmt.Errorf("checking %s: %w", desc, err)
	}
	if live.GetNamespace() != "" {
		desc = live.GetKind() + " " + live.GetNamespace() + "/" + live.GetName()
	}
	if conds, ok := readyConditions[live.GroupVersionKind().GroupKind()]; ok {
		return conditionStatus(desc, live, conds), nil
	}
	res, err := status.Compute(live)
	if err != nil {
		// An uncomputable status is reported as Unknown, not as a failure.
		return ObjectStatus{Object: desc, Status: status.UnknownStatus.String(), Message: err.Error()}, nil //nolint:nilerr // see above
	}
	return ObjectStatus{Object: desc, Status: res.Status.String(), Message: res.Message}, nil
}

// readyConditions lists the conditions that must all be True for kinds
// whose readiness kstatus cannot infer (they report no Ready condition).
var readyConditions = map[schema.GroupKind][]string{
	{Group: "pkg.crossplane.io", Kind: "Provider"}:      {"Installed", "Healthy"},
	{Group: "pkg.crossplane.io", Kind: "Function"}:      {"Installed", "Healthy"},
	{Group: "pkg.crossplane.io", Kind: "Configuration"}: {"Installed", "Healthy"},
	// Managed resources report Ready only once their provider reconciled them.
	{Group: "kubernetes.crossplane.io", Kind: "Object"}:   {"Ready", "Synced"},
	{Group: "kubernetes.m.crossplane.io", Kind: "Object"}: {"Ready", "Synced"},
	{Group: "helm.crossplane.io", Kind: "Release"}:        {"Ready", "Synced"},
	{Group: "helm.m.crossplane.io", Kind: "Release"}:      {"Ready", "Synced"},
	// External Secrets objects have no status until reconciled, which kstatus
	// would count as ready; they are ready once the store authenticates and
	// the secret is synced.
	{Group: "external-secrets.io", Kind: "ClusterSecretStore"}: {"Ready"},
	{Group: "external-secrets.io", Kind: "SecretStore"}:        {"Ready"},
	{Group: "external-secrets.io", Kind: "ExternalSecret"}:     {"Ready"},
}

func conditionStatus(desc string, live *unstructured.Unstructured, want []string) ObjectStatus {
	conds, _, _ := unstructured.NestedSlice(live.Object, "status", "conditions")
	byType := map[string]map[string]any{}
	for _, c := range conds {
		if cm, ok := c.(map[string]any); ok {
			byType[fmt.Sprint(cm["type"])] = cm
		}
	}
	for _, t := range want {
		c := byType[t]
		if c == nil || c["status"] != "True" {
			msg := t + " is not True yet"
			if c != nil {
				if m := strings.TrimSpace(fmt.Sprintf("%v %v", c["reason"], orEmpty(c["message"]))); m != "" {
					msg = t + ": " + m
				}
			}
			return ObjectStatus{Object: desc, Status: status.InProgressStatus.String(), Message: msg}
		}
	}
	return ObjectStatus{Object: desc, Status: status.CurrentStatus.String()}
}

func orEmpty(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func waitTimeoutError(ctx context.Context, pending []ObjectStatus) error {
	cause := ctx.Err()
	if len(pending) == 0 {
		return cause
	}
	lines := make([]string, 0, len(pending))
	for _, p := range pending {
		lines = append(lines, "  "+p.String())
	}
	msg := fmt.Sprintf("%d object(s) not ready:\n%s", len(pending), strings.Join(lines, "\n"))
	if errors.Is(cause, context.DeadlineExceeded) {
		return errdefs.WithHint(fmt.Errorf("timed out waiting: %s: %w", msg, cause),
			"inspect with 'kubectl describe' or 'hangar problems'; slow image pulls are the usual cause on a first run")
	}
	return fmt.Errorf("%s: %w", msg, cause)
}
