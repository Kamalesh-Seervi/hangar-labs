//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// scriptedLLM is an OpenAI-compatible chat API that plays a competent
// investigator: read the log patterns, propose a rollback, report. It lets
// the real binary's agent, tools, approvals and report validation run end
// to end without a model.
type scriptedLLM struct {
	mu       sync.Mutex
	requests int
	results  map[string]string // tool_call_id -> tool output
}

func (s *scriptedLLM) handler(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/models":
		_, _ = io.WriteString(w, `{"data":[{"id":"scripted"}]}`)
		return
	case "/v1/chat/completions":
	default:
		http.NotFound(w, r)
		return
	}
	var req struct {
		Stream   bool `json:"stream"`
		Messages []struct {
			Role       string  `json:"role"`
			Content    *string `json:"content"`
			ToolCallID string  `json:"tool_call_id"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.requests++
	for _, m := range req.Messages {
		if m.Role == "tool" && m.Content != nil {
			s.results[m.ToolCallID] = *m.Content
		}
	}
	_, haveLogs := s.results["call_logs"]
	_, haveUndo := s.results["call_undo"]
	s.mu.Unlock()

	var id, name, args string
	switch {
	case !haveLogs:
		id, name, args = "call_logs", "log_patterns", `{"namespace":"shop","name":"web"}`
	case !haveUndo:
		id, name, args = "call_undo", "rollout_undo", `{"namespace":"shop","name":"web"}`
	default:
		report, _ := json.Marshal(map[string]any{
			"summary":    "Revision 2 of shop/web exits on start because it cannot reach its database; rolling back restores service.",
			"root_cause": "The new revision fails to connect to the database at startup and exits.",
			"confidence": "high",
			"evidence": []map[string]any{
				{"claim": "Only the new revision logs 'connection refused' errors.", "tool_call_ids": []string{"call_logs"}},
				{"claim": "A rollback to the previous revision was proposed.", "tool_call_ids": []string{"call_undo"}},
			},
			"remediation": []map[string]any{{"title": "Roll back shop/web", "risk": "low", "steps": "Approve the proposed rollback."}},
		})
		id, name, args = "call_report", "submit_report", string(report)
	}
	if !req.Stream {
		resp, _ := json.Marshal(map[string]any{
			"model": "scripted",
			"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{
				"role": "assistant", "tool_calls": []any{map[string]any{"id": id, "type": "function", "function": map[string]any{"name": name, "arguments": args}}},
			}}},
			"usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 20},
		})
		_, _ = w.Write(resp)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	chunk, _ := json.Marshal(map[string]any{
		"model": "scripted",
		"choices": []any{map[string]any{"finish_reason": "tool_calls", "delta": map[string]any{
			"tool_calls": []any{map[string]any{"index": 0, "id": id, "function": map[string]any{"name": name, "arguments": args}}},
		}}},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20}}\n\ndata: [DONE]\n\n", chunk)
}

type problemJSON struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Status   string `json:"status"`
	Title    string `json:"title"`
	Findings []struct {
		Rule string `json:"rule"`
	} `json:"findings"`
}

func (p problemJSON) rules() []string {
	var out []string
	for _, f := range p.Findings {
		out = append(out, f.Rule)
	}
	return out
}

// findProblem scans the lab until a problem for key satisfies ok.
func (h *harness) findProblem(key string, all bool, timeout time.Duration, ok func(problemJSON) bool) problemJSON {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		args := []string{"problems", "-o", "json"}
		if all {
			args = append(args, "--all")
		}
		out := h.must(2*time.Minute, args...)
		var ps []problemJSON
		if err := json.Unmarshal([]byte(out), &ps); err != nil {
			h.t.Fatalf("problems JSON: %v\n%s", err, out)
		}
		for _, p := range ps {
			if p.Key == key && ok(p) {
				return p
			}
		}
		last = out
		time.Sleep(10 * time.Second)
	}
	h.t.Fatalf("no matching problem for %s within %s; last scan:\n%s", key, timeout, last)
	return problemJSON{}
}

// testAIOps breaks a Deployment with a bad rollout and drives detection,
// an investigation, the approved rollback and the problem's resolution.
func (h *harness) testAIOps(t *testing.T, kubeconfig string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	cs := kubernetes.NewForConfigOrDie(cfg)

	// Revision 1 serves; revision 2 cannot reach its database and exits,
	// while revision 1's pod keeps running (maxUnavailable 0).
	if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	zero, one := intstr.FromInt32(0), intstr.FromInt32(1)
	replicas := int32(1)
	labels := map[string]string{"app": "web"}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas, Selector: &metav1.LabelSelector{MatchLabels: labels},
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType, RollingUpdate: &appsv1.RollingUpdateDeployment{MaxUnavailable: &zero, MaxSurge: &one}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "app", Image: "busybox:1.36",
					Command: []string{"sh", "-c", `echo "serving on :8080"; while true; do echo "GET /healthz 200 3ms"; sleep 5; done`},
				}}},
			},
		},
	}
	if _, err := cs.AppsV1().Deployments("shop").Create(ctx, dep, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(ctx, t, 5*time.Minute, "web revision 1 to be available", func() bool {
		d, err := cs.AppsV1().Deployments("shop").Get(ctx, "web", metav1.GetOptions{})
		return err == nil && d.Status.AvailableReplicas == 1
	})
	d, err := cs.AppsV1().Deployments("shop").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	crash := `echo "starting v2"; for i in 1 2 3; do echo "ERROR dial tcp 10.96.0.15:5432: connect: connection refused"; done; exit 1`
	d.Spec.Template.Spec.Containers[0].Command = []string{"sh", "-c", crash}
	if _, err := cs.AppsV1().Deployments("shop").Update(ctx, d, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	// Detection: the crash loop and the log diff between the revisions.
	p := h.findProblem("Deployment shop/web", false, 6*time.Minute, func(p problemJSON) bool {
		rules := strings.Join(p.rules(), ",")
		return strings.Contains(rules, "crashloop") && strings.Contains(rules, "new-log-errors")
	})
	t.Logf("problem %s: %s (rules %v)", p.ID, p.Title, p.rules())

	// Investigation with the scripted model.
	llm := &scriptedLLM{results: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(llm.handler))
	defer srv.Close()
	h.must(time.Minute, "ai", "add", "scripted", "--type", "openai-compatible", "--base-url", srv.URL+"/v1", "--model", "scripted", "--default")
	h.must(time.Minute, "ai", "test")
	out := h.must(5*time.Minute, "investigate", p.ID, "-o", "json")
	var run struct {
		Report struct {
			Confidence string `json:"confidence"`
			RootCause  string `json:"root_cause"`
		} `json:"report"`
		Calls []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Output string `json:"output"`
		} `json:"calls"`
	}
	if err := json.Unmarshal([]byte(out), &run); err != nil {
		t.Fatalf("investigate JSON: %v\n%s", err, out)
	}
	if run.Report.Confidence != "high" || len(run.Calls) < 2 {
		t.Fatalf("investigation = %s", out)
	}
	if logs := run.Calls[0].Output; !strings.Contains(logs, "connection refused") || !strings.Contains(logs, "NEW in") {
		t.Errorf("log_patterns output lacks the new error pattern:\n%s", logs)
	}

	// The rollback waits for approval, then restores revision 1.
	out = h.must(time.Minute, "approvals", "-o", "json")
	var approvals []struct {
		ID   string `json:"id"`
		Tool string `json:"tool"`
	}
	if err := json.Unmarshal([]byte(out), &approvals); err != nil || len(approvals) != 1 || approvals[0].Tool != "rollout_undo" {
		t.Fatalf("approvals = %s (%v)", out, err)
	}
	h.must(2*time.Minute, "approve", approvals[0].ID, "--yes")
	waitFor(ctx, t, 5*time.Minute, "web to roll back", func() bool {
		d, err := cs.AppsV1().Deployments("shop").Get(ctx, "web", metav1.GetOptions{})
		return err == nil && d.Status.UpdatedReplicas == 1 && d.Status.AvailableReplicas == 1 && d.Status.UnavailableReplicas == 0 &&
			strings.Contains(strings.Join(d.Spec.Template.Spec.Containers[0].Command, " "), "serving on")
	})
	h.findProblem("Deployment shop/web", true, 6*time.Minute, func(p problemJSON) bool { return p.Status == "resolved" })

	_ = cs.CoreV1().Namespaces().Delete(ctx, "shop", metav1.DeleteOptions{})
}

func waitFor(ctx context.Context, t *testing.T, timeout time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if ok() {
			return
		}
		time.Sleep(3 * time.Second)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, what)
}
