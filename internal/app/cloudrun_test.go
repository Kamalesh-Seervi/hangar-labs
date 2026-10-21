package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/cloudrun"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/kube"
)

// knService is a Knative Service whose Ready condition has the given status.
func knService(ready, reason, message string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "serving.knative.dev/v1",
		"kind":       "Service",
		"metadata":   map[string]any{"name": "orders", "namespace": "cloudrun", "generation": int64(1)},
		"status": map[string]any{
			"observedGeneration":        int64(1),
			"latestCreatedRevisionName": "orders-00001",
			"url":                       "https://orders-cloudrun.hangar.localhost",
			"conditions": []any{
				map[string]any{"type": "ConfigurationsReady", "status": ready, "reason": reason, "message": message},
				map[string]any{"type": "Ready", "status": ready, "reason": reason, "message": message},
			},
		},
	}}
	return u
}

// revisionPod is a pod of revision orders-00001 with one container status.
func revisionPod(cs corev1.ContainerStatus, conds ...corev1.PodCondition) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "orders-00001-deployment-abc", Namespace: "cloudrun", Labels: map[string]string{knativeRevisionLabel: "orders-00001"}},
		Status:     corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{cs}, Conditions: conds},
	}
}

func cloudRunTestLab(svc *unstructured.Unstructured, pods ...runtime.Object) *cloudRunLab {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{cloudrun.ServiceGVR: "ServiceList"}, svc)
	return &cloudRunLab{clients: &kube.Clients{Kube: kubefake.NewClientset(pods...), Dynamic: dyn}, httpsPort: 8443}
}

func TestCloudRunWaitReady(t *testing.T) {
	t.Parallel()
	waiting := "RevisionMissing"
	missingSecret := revisionPod(corev1.ContainerStatus{Name: "user-container", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
		Reason: "CreateContainerConfigError", Message: `secret "orders-api-key" not found`,
	}}})

	t.Run("timeout explains the pods", func(t *testing.T) {
		t.Parallel()
		var progress []string
		l := cloudRunTestLab(knService("Unknown", waiting, `Configuration "orders" is waiting for a Revision to become ready.`), missingSecret)
		_, err := l.waitReady(t.Context(), "cloudrun", "orders", 100*time.Millisecond, func(s string) { progress = append(progress, s) })
		want := `pod orders-00001-deployment-abc: container user-container: CreateContainerConfigError: secret "orders-api-key" not found`
		if !errdefs.Is(err, errdefs.KindDeadlineExceeded) || !strings.Contains(err.Error(), "was not ready within 100ms: "+want) {
			t.Fatalf("err = %v", err)
		}
		if len(progress) != 2 || !strings.HasPrefix(progress[0], waiting) || progress[1] != want {
			t.Errorf("progress = %q", progress)
		}
	})

	t.Run("interrupted", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		l := cloudRunTestLab(knService("Unknown", waiting, ""), missingSecret)
		if _, err := l.waitReady(ctx, "cloudrun", "orders", time.Minute, nil); !errors.Is(err, context.Canceled) || errdefs.KindOf(err) != errdefs.KindCanceled {
			t.Fatalf("an interrupted wait must report the interruption, not a timeout: %v", err)
		}
	})

	t.Run("ready", func(t *testing.T) {
		t.Parallel()
		s, err := cloudRunTestLab(knService("True", "", "")).waitReady(t.Context(), "cloudrun", "orders", time.Minute, nil)
		if err != nil || !s.Ready || s.URL != "https://orders-cloudrun.hangar.localhost:8443" {
			t.Fatalf("ready = %+v, %v", s, err)
		}
	})

	t.Run("failed revision", func(t *testing.T) {
		t.Parallel()
		crash := revisionPod(corev1.ContainerStatus{
			Name:                 "user-container",
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off 40s restarting failed container"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}},
		})
		l := cloudRunTestLab(knService("False", "RevisionFailed", `Revision "orders-00001" failed with message: Container failed.`), crash)
		_, err := l.waitReady(t.Context(), "cloudrun", "orders", time.Minute, nil)
		if !errdefs.Is(err, errdefs.KindFailedPrecondition) || !strings.Contains(err.Error(), "CrashLoopBackOff: back-off 40s restarting failed container (last exit code 1)") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("unschedulable", func(t *testing.T) {
		t.Parallel()
		pending := revisionPod(corev1.ContainerStatus{Name: "user-container"}, corev1.PodCondition{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			Message: "0/2 nodes are available:\n2 Insufficient memory.",
		})
		_, err := cloudRunTestLab(knService("Unknown", waiting, ""), pending).waitReady(t.Context(), "cloudrun", "orders", 50*time.Millisecond, nil)
		if !strings.Contains(err.Error(), "pod orders-00001-deployment-abc cannot be scheduled: 0/2 nodes are available: 2 Insufficient memory.") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("no pods yet", func(t *testing.T) {
		t.Parallel()
		_, err := cloudRunTestLab(knService("Unknown", waiting, "starting")).waitReady(t.Context(), "cloudrun", "orders", 50*time.Millisecond, nil)
		if !strings.HasSuffix(err.Error(), "not ready within 50ms: RevisionMissing starting") {
			t.Fatalf("without pod trouble the Knative reason is reported: %v", err)
		}
	})
}
