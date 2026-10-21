// Package stats holds the robust statistics behind hangar's anomaly
// detection: median and MAD baselines (modified z-scores after Iglewicz and
// Hoaglin), an exponentially weighted mean and variance, and a least-squares
// trend. NaN and infinite samples are ignored throughout, since gaps in
// metric series are normal.
package stats

import (
	"math"
	"slices"
)

// madScale makes the MAD a consistent estimator of the standard deviation
// for normally distributed data (1 / Φ⁻¹(3/4)).
const madScale = 1.4826

// Finite returns the finite values of xs in a new slice.
func Finite(xs []float64) []float64 {
	out := make([]float64, 0, len(xs))
	for _, x := range xs {
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			out = append(out, x)
		}
	}
	return out
}

// Median returns the median of the finite values of xs (NaN if none). It
// does not modify xs.
func Median(xs []float64) float64 {
	return medianInPlace(Finite(xs))
}

// medianInPlace reorders xs, which must hold finite values only.
func medianInPlace(xs []float64) float64 {
	n := len(xs)
	if n == 0 {
		return math.NaN()
	}
	slices.Sort(xs)
	if n%2 == 1 {
		return xs[n/2]
	}
	return (xs[n/2-1] + xs[n/2]) / 2
}

// Baseline summarizes typical behavior robustly: one outlier in a hundred
// samples moves neither the median nor the MAD.
type Baseline struct {
	Median float64
	// MAD is the median absolute deviation from the median.
	MAD float64
	N   int
}

// NewBaseline computes a baseline from the finite values of xs.
func NewBaseline(xs []float64) Baseline {
	vals := Finite(xs)
	b := Baseline{N: len(vals), Median: math.NaN(), MAD: math.NaN()}
	if b.N == 0 {
		return b
	}
	b.Median = medianInPlace(vals)
	for i, x := range vals {
		vals[i] = math.Abs(x - b.Median)
	}
	b.MAD = medianInPlace(vals)
	return b
}

// Sigma is the robust standard deviation estimate, at least floor.
func (b Baseline) Sigma(floor float64) float64 {
	return math.Max(madScale*b.MAD, floor)
}

// Z returns the robust z-score of x: its distance from the median in robust
// standard deviations. floor bounds the deviation estimate from below, so a
// perfectly flat baseline does not make every change infinitely surprising.
func (b Baseline) Z(x, floor float64) float64 {
	if b.N == 0 || math.IsNaN(x) {
		return 0
	}
	return (x - b.Median) / b.Sigma(minFloor(floor, b.Median))
}

// minFloor keeps deviations positive relative to the data's magnitude, so
// scores stay finite even with a zero floor.
func minFloor(floor, level float64) float64 {
	return math.Max(floor, 1e-9*math.Max(1, math.Abs(level)))
}

// EWMA tracks an exponentially weighted moving mean and variance. Recent
// samples weigh more, so it follows slow drifts that a fixed baseline
// would flag.
type EWMA struct {
	// Alpha is the weight of each new sample, in (0, 1].
	Alpha    float64
	mean     float64
	variance float64
	n        int
}

// Update adds a sample; non-finite samples are ignored.
func (e *EWMA) Update(x float64) {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return
	}
	a := e.Alpha
	if a <= 0 || a > 1 {
		a = 0.1
	}
	e.n++
	if e.n == 1 {
		e.mean = x
		return
	}
	d := x - e.mean
	incr := a * d
	e.mean += incr
	e.variance = (1 - a) * (e.variance + d*incr)
}

// N is the number of samples seen.
func (e *EWMA) N() int { return e.n }

// Mean is the weighted mean.
func (e *EWMA) Mean() float64 { return e.mean }

// Std is the weighted standard deviation.
func (e *EWMA) Std() float64 { return math.Sqrt(e.variance) }

// Z returns how many weighted standard deviations x is from the weighted
// mean, with the deviation bounded below by floor.
func (e *EWMA) Z(x, floor float64) float64 {
	if e.n == 0 || math.IsNaN(x) {
		return 0
	}
	return (x - e.mean) / math.Max(e.Std(), minFloor(floor, e.mean))
}

// Fit is a least-squares line y = Slope*x + Intercept.
type Fit struct {
	Slope, Intercept float64
	// R2 is the coefficient of determination: 1 for points on a line.
	R2 float64
	N  int
}

// LinearFit fits a line through the points whose x and y are both finite.
// ok is false with fewer than two such points or no spread in x.
func LinearFit(xs, ys []float64) (Fit, bool) {
	m := min(len(xs), len(ys))
	xs, ys = xs[:m], ys[:m]
	var n, sx, sy float64
	for i, x := range xs {
		if y := ys[i]; finite(x) && finite(y) {
			n++
			sx += x
			sy += y
		}
	}
	if n < 2 {
		return Fit{}, false
	}
	mx, my := sx/n, sy/n
	var sxx, sxy, syy float64
	for i, x := range xs {
		if y := ys[i]; finite(x) && finite(y) {
			dx, dy := x-mx, y-my
			sxx += dx * dx
			sxy += dx * dy
			syy += dy * dy
		}
	}
	if sxx == 0 {
		return Fit{}, false
	}
	f := Fit{Slope: sxy / sxx, N: int(n)}
	f.Intercept = my - f.Slope*mx
	f.R2 = 1
	if syy > 0 {
		f.R2 = (sxy * sxy) / (sxx * syy)
	}
	return f, true
}

func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }
