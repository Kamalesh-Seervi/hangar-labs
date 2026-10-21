package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/container"
)

// ClockSkewTolerance is how far a lab's clock may differ from this machine's
// before hangar warns. A container engine VM's clock stops while the host
// sleeps and, when the network blocks NTP, never catches up.
const ClockSkewTolerance = time.Minute

// clockSkewTimeout bounds the clock check, so a hanging API server cannot
// slow down `hangar status`.
const clockSkewTimeout = 3 * time.Second

// clockSkew returns how far the cluster's clock is ahead of this machine's
// (negative when behind), to the second, or zero when the difference is
// within ClockSkewTolerance or the API server cannot be reached.
func clockSkew(ctx context.Context, cl Cluster) time.Duration {
	ctx, cancel := context.WithTimeout(ctx, clockSkewTimeout)
	defer cancel()
	skew := time.Until(cl.ServerTime(ctx)).Round(time.Second)
	if skew.Abs() < ClockSkewTolerance {
		return 0
	}
	return skew
}

// warnClockSkew reports a skewed cluster clock.
func (e *Engine) warnClockSkew(ctx context.Context, cl Cluster, rep Reporter) {
	if skew := clockSkew(ctx, cl); skew != 0 {
		rep.Warn("cluster", e.clockWarning(ctx, skew))
	}
}

// clockWarning explains a skew with the fix for the container engine in use.
func (e *Engine) clockWarning(ctx context.Context, skew time.Duration) string {
	var p container.Provider
	if e.d.Capacity != nil {
		if info, err := e.d.Capacity(ctx); err == nil {
			p = info.Provider
		}
	}
	return clockSkewWarning(skew, p)
}

// clockSkewWarning explains a clock difference (positive: the cluster is
// ahead) and how to fix it on the given container engine provider (empty if
// unknown).
func clockSkewWarning(skew time.Duration, p container.Provider) string {
	direction, effect := "behind", "metrics and logs are stamped in the past, so Grafana shows no recent data"
	if skew > 0 {
		direction, effect = "ahead of", "certificates issued in the lab are not yet valid on this machine"
	}
	return fmt.Sprintf("the cluster's clock is %s %s this machine's: %s. %s",
		formatSkew(skew), direction, effect, clockFix(p))
}

func clockFix(p container.Provider) string {
	switch p {
	case container.ProviderPodmanMachine:
		return `Sync it with: podman machine ssh "sudo date -u -s @$(date +%s)"`
	case container.ProviderColima:
		return "Sync it with: colima ssh -- sudo date -u -s @$(date +%s)"
	case container.ProviderDockerDesktop, container.ProviderOrbStack, container.ProviderRancherDesktop:
		return "Restart the container engine to sync its clock."
	default:
		return "Sync the container engine's clock with this machine's."
	}
}

// formatSkew renders a skew of at least a minute as "15h 22m" or "4m".
func formatSkew(d time.Duration) string {
	d = d.Abs()
	h, m := int(d.Hours()), int(d.Minutes())%60
	if h > 0 {
		return fmt.Sprintf("%dh %dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}
