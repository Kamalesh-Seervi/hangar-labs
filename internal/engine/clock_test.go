package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/container"
)

func (c *fakeCluster) setSkew(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.skew = d
}

func TestClockSkewIsReported(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()

	// A VM clock that stopped while the host slept.
	e.cluster.setSkew(-(15*time.Hour + 22*time.Minute))
	rep := &logReporter{}
	if _, err := e.eng.Up(ctx, bp(), UpOptions{}, rep); err != nil {
		t.Fatal(err)
	}
	if !rep.contains("warn cluster: the cluster's clock is 15h 22m behind this machine's") || !rep.contains("colima ssh -- sudo date") {
		t.Fatalf("up must warn about the skew, with the fix for colima: %v", rep.lines)
	}
	st, err := e.eng.Status(ctx, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(-(15*3600 + 22*60)); st.ClockSkewSeconds < want-1 || st.ClockSkewSeconds > want+1 ||
		!strings.Contains(st.ClockWarning, "Grafana shows no recent data") {
		t.Fatalf("status skew = %ds, warning = %q", st.ClockSkewSeconds, st.ClockWarning)
	}

	// Ahead of this machine: resume warns too.
	if err := e.eng.Stop(ctx, "dev", &logReporter{}); err != nil {
		t.Fatal(err)
	}
	e.cluster.setSkew(2 * time.Hour)
	rep = &logReporter{}
	if err := e.eng.Resume(ctx, "dev", rep); err != nil {
		t.Fatal(err)
	}
	if !rep.contains("is 2h 0m ahead of this machine's: certificates issued in the lab are not yet valid") {
		t.Fatalf("resume must warn about the skew: %v", rep.lines)
	}

	// Small differences are normal.
	e.cluster.setSkew(20 * time.Second)
	if st, err = e.eng.Status(ctx, "dev"); err != nil || st.ClockSkewSeconds != 0 || st.ClockWarning != "" {
		t.Fatalf("a 20s skew must not be reported: %d %q %v", st.ClockSkewSeconds, st.ClockWarning, err)
	}
	rep = &logReporter{}
	if _, err := e.eng.Up(ctx, bp(), UpOptions{}, rep); err != nil {
		t.Fatal(err)
	}
	if rep.contains("clock") {
		t.Fatalf("a 20s skew must not be reported: %v", rep.lines)
	}
}

func TestClockSkewWarning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		skew time.Duration
		p    container.Provider
		want []string
	}{
		{-4 * time.Minute, container.ProviderPodmanMachine, []string{"is 4m behind", `podman machine ssh "sudo date -u -s @$(date +%s)"`}},
		{-50 * time.Hour, container.ProviderColima, []string{"is 50h 0m behind", "colima ssh -- sudo date -u -s @$(date +%s)"}},
		{90 * time.Minute, container.ProviderDockerDesktop, []string{"is 1h 30m ahead of", "not yet valid", "Restart the container engine"}},
		{time.Hour, "", []string{"Sync the container engine's clock"}},
	} {
		got := clockSkewWarning(tc.skew, tc.p)
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("clockSkewWarning(%v, %q) = %q, want it to contain %q", tc.skew, tc.p, got, w)
			}
		}
	}
}
