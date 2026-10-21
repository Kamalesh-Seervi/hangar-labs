//go:build e2e

// Package e2e drives the real hangar binary against a real kind cluster:
// create a lab, reach it over TLS through the gateway, converge again
// without changes, break a workload and let AIOps detect, investigate (with
// a scripted model) and roll it back, then stop, resume and destroy it.
//
// Run with `make e2e` (Docker or Podman required; about 5 minutes on a warm
// image cache). HANGAR_BIN overrides the binary under test (default
// ../../bin/hangar).
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type harness struct {
	t    *testing.T
	bin  string
	home string
	dir  string
	lab  string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	bin := os.Getenv("HANGAR_BIN")
	if bin == "" {
		bin = filepath.Join("..", "..", "bin", "hangar")
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("hangar binary not found at %s: run 'make build' or set HANGAR_BIN", bin)
	}
	suffix := make([]byte, 3)
	_, _ = rand.Read(suffix)
	return &harness{t: t, bin: bin, home: t.TempDir(), dir: t.TempDir(), lab: fmt.Sprintf("ci-%x", suffix)}
}

// run executes hangar and returns its exit code with its standard output
// (which -o json keeps machine-readable) or, when it fails, its standard
// output and error. Progress written to standard error is logged.
func (h *harness) run(timeout time.Duration, args ...string) (string, int) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.bin, args...)
	cmd.Dir = h.dir
	cmd.Env = append(os.Environ(), "HANGAR_HOME="+h.home, "NO_COLOR=1")
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		if stderr.Len() > 0 {
			h.t.Logf("hangar %s (stderr):\n%s", strings.Join(args, " "), stderr.String())
		}
		return stdout.String(), 0
	case errors.As(err, &ee) && ctx.Err() == nil:
		return stdout.String() + stderr.String(), ee.ExitCode()
	default:
		h.t.Fatalf("hangar %s: %v\n%s%s", strings.Join(args, " "), err, stdout.String(), stderr.String())
		return "", -1
	}
}

// must runs hangar and fails the test on a non-zero exit.
func (h *harness) must(timeout time.Duration, args ...string) string {
	h.t.Helper()
	out, code := h.run(timeout, args...)
	if code != 0 {
		h.t.Fatalf("hangar %s: exit %d\n%s", strings.Join(args, " "), code, out)
	}
	return out
}

type labStatus struct {
	Lab struct {
		Status     string `json:"status"`
		Kubeconfig string `json:"kubeconfig"`
	} `json:"lab"`
	Cluster struct {
		Exists bool `json:"exists"`
		Nodes  []struct {
			State string `json:"state"`
		} `json:"nodes"`
	} `json:"cluster"`
	Modules []struct {
		Module string `json:"module"`
		Status string `json:"status"`
	} `json:"modules"`
	Endpoints []struct {
		Module string `json:"module"`
		URL    string `json:"url"`
	} `json:"endpoints"`
}

func (h *harness) status() labStatus {
	h.t.Helper()
	var st labStatus
	out := h.must(2*time.Minute, "status", "-o", "json")
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		h.t.Fatalf("status JSON: %v\n%s", err, out)
	}
	return st
}

// diagnostics prints cluster state when the test failed, before cleanup
// destroys the evidence.
func (h *harness) diagnostics() {
	out, _ := h.run(2*time.Minute, "status")
	h.t.Logf("hangar status:\n%s", out)
	out, _ = h.run(time.Minute, "jobs", "list")
	h.t.Logf("hangar jobs list:\n%s", out)
	kubeconfig := filepath.Join(h.home, "state", "labs", h.lab, "kubeconfig")
	if _, err := os.Stat(kubeconfig); err != nil {
		return
	}
	for _, args := range [][]string{{"get", "pods", "-A", "-o", "wide"}, {"get", "events", "-A", "--sort-by=.lastTimestamp"}} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		b, err := exec.CommandContext(ctx, "kubectl", append([]string{"--kubeconfig", kubeconfig}, args...)...).CombinedOutput()
		cancel()
		h.t.Logf("kubectl %s (%v):\n%s", strings.Join(args, " "), err, b)
	}
}

// get fetches a lab URL through the gateway, verifying TLS against the lab
// CA. It dials loopback directly, so the test does not depend on how the
// host resolves *.localhost.
func (h *harness) get(rawURL string) (int, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0, "", err
	}
	pem, err := os.ReadFile(filepath.Join(h.home, "state", "ca", "ca.crt"))
	if err != nil {
		return 0, "", err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return 0, "", errors.New("lab CA is not valid PEM")
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			Proxy:           nil,
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", u.Port()))
			},
		},
	}
	resp, err := client.Get(rawURL)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(body), err
}

// eventually retries get until it returns 200 or the timeout passes.
func (h *harness) eventually(rawURL string, timeout time.Duration) string {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		code, body, err := h.get(rawURL)
		if err == nil && code == http.StatusOK {
			return body
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("GET %s: status %d, err %v", rawURL, code, err)
		}
		time.Sleep(3 * time.Second)
	}
}

func TestLabLifecycle(t *testing.T) {
	h := newHarness(t)
	t.Logf("lab %s, HANGAR_HOME=%s", h.lab, h.home)
	t.Cleanup(func() {
		if t.Failed() {
			h.diagnostics()
		}
		if out, _ := h.run(time.Minute, "ls", "-o", "json"); !strings.Contains(out, `"`+h.lab+`"`) {
			return // already destroyed
		}
		if out, code := h.run(10*time.Minute, "destroy", "--yes"); code != 0 {
			t.Errorf("cleanup: hangar destroy exit %d\n%s", code, out)
		}
	})

	out, _ := h.run(2*time.Minute, "doctor")
	t.Logf("hangar doctor:\n%s", out)

	h.must(time.Minute, "init", "--yes", "--name", h.lab, "--profiles=", "--workers", "0")
	if _, code := h.run(2*time.Minute, "plan", "--detailed-exitcode"); code != 4 {
		t.Fatalf("plan of a new lab: exit %d, want 4 (changes)", code)
	}

	start := time.Now()
	h.must(25*time.Minute, "up")
	t.Logf("hangar up took %s", time.Since(start).Round(time.Second))

	st := h.status()
	if st.Lab.Status != "ready" || !st.Cluster.Exists {
		t.Fatalf("lab after up: %+v", st)
	}
	for _, m := range st.Modules {
		if m.Status != "installed" {
			t.Errorf("module %s is %s", m.Module, m.Status)
		}
	}
	var podinfo string
	for _, ep := range st.Endpoints {
		if ep.Module == "podinfo" {
			podinfo = ep.URL
		}
	}
	if podinfo == "" {
		t.Fatalf("no podinfo endpoint in %+v", st.Endpoints)
	}
	if body := h.eventually(podinfo, 2*time.Minute); !strings.Contains(body, h.lab) {
		t.Errorf("podinfo does not greet the lab: %s", body)
	}

	// Converging again changes nothing.
	if out, code := h.run(2*time.Minute, "plan", "--detailed-exitcode"); code != 0 {
		t.Fatalf("plan after up: exit %d, want 0\n%s", code, out)
	}
	start = time.Now()
	h.must(10*time.Minute, "up")
	if d := time.Since(start); d > 3*time.Minute {
		t.Errorf("a no-op up took %s", d)
	}

	// AIOps: a bad rollout is detected, investigated, rolled back on
	// approval and resolved.
	start = time.Now()
	h.testAIOps(t, h.status().Lab.Kubeconfig)
	t.Logf("AIOps flow took %s", time.Since(start).Round(time.Second))

	// Stop and resume keep the lab's state.
	h.must(5*time.Minute, "down")
	if st := h.status(); st.Lab.Status != "stopped" {
		t.Fatalf("lab after down: %s", st.Lab.Status)
	}
	h.must(15*time.Minute, "resume")
	h.eventually(podinfo, 5*time.Minute)

	h.must(10*time.Minute, "destroy", "--yes")
	if out := h.must(time.Minute, "ls", "-o", "json"); strings.Contains(out, h.lab) {
		t.Fatalf("lab still listed after destroy: %s", out)
	}
}
