package stats

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestBaseline(t *testing.T) {
	t.Parallel()
	xs := []float64{4, 1, math.NaN(), 3, 100, 2, math.Inf(1)}
	b := NewBaseline(xs)
	if b.N != 5 || b.Median != 3 || b.MAD != 1 {
		t.Fatalf("baseline = %+v", b)
	}
	if xs[0] != 4 || xs[4] != 100 {
		t.Fatal("NewBaseline must not reorder its input")
	}
	if z := b.Z(10, 0); !near(z, 7/1.4826) {
		t.Fatalf("z = %v", z)
	}
	// A flat baseline needs the floor to keep scores finite.
	flat := NewBaseline([]float64{5, 5, 5, 5})
	if flat.MAD != 0 || flat.Z(6, 0.5) != 2 || math.IsInf(flat.Z(6, 0), 0) {
		t.Fatalf("flat = %+v z=%v", flat, flat.Z(6, 0.5))
	}
	if empty := NewBaseline(nil); empty.N != 0 || !math.IsNaN(empty.Median) || empty.Z(1, 1) != 0 {
		t.Fatalf("empty = %+v", empty)
	}
	if m := Median([]float64{3, 1, 2, 4}); m != 2.5 {
		t.Fatalf("even median = %v", m)
	}
	if !math.IsNaN(Median([]float64{math.NaN()})) {
		t.Fatal("median of nothing finite must be NaN")
	}
}

func TestEWMA(t *testing.T) {
	t.Parallel()
	var e EWMA
	if e.Z(1, 1) != 0 {
		t.Fatal("an empty EWMA scores nothing")
	}
	for range 50 {
		e.Update(10)
	}
	e.Update(math.NaN())
	if e.N() != 50 || e.Mean() != 10 || e.Std() != 0 || e.Z(12, 0.5) != 4 {
		t.Fatalf("constant: n=%d mean=%v std=%v", e.N(), e.Mean(), e.Std())
	}
	// It follows a level shift: after enough samples at 20 the mean is near 20.
	e2 := EWMA{Alpha: 0.2}
	for range 30 {
		e2.Update(10)
	}
	for range 40 {
		e2.Update(20)
	}
	if e2.Mean() < 19.9 || e2.Std() > 0.5 {
		t.Fatalf("after shift: mean=%v std=%v", e2.Mean(), e2.Std())
	}
	// Noisy data has a standard deviation in the right range.
	r := rand.New(rand.NewPCG(1, 2))
	e3 := EWMA{Alpha: 0.05}
	for range 5000 {
		e3.Update(100 + r.NormFloat64()*5)
	}
	if math.Abs(e3.Mean()-100) > 3 || e3.Std() < 3 || e3.Std() > 7 {
		t.Fatalf("noisy: mean=%v std=%v", e3.Mean(), e3.Std())
	}
}

func TestLinearFit(t *testing.T) {
	t.Parallel()
	xs := []float64{0, 1, 2, 3, math.NaN(), 5}
	ys := []float64{1, 3, 5, 7, 100, 11}
	f, ok := LinearFit(xs, ys)
	if !ok || !near(f.Slope, 2) || !near(f.Intercept, 1) || !near(f.R2, 1) || f.N != 5 {
		t.Fatalf("fit = %+v, %v", f, ok)
	}
	if _, ok := LinearFit([]float64{1, 1}, []float64{2, 3}); ok {
		t.Fatal("no spread in x cannot be fitted")
	}
	if _, ok := LinearFit([]float64{1}, []float64{2}); ok {
		t.Fatal("one point cannot be fitted")
	}
	f, _ = LinearFit([]float64{0, 1, 2}, []float64{4, 4, 4})
	if f.Slope != 0 || f.R2 != 1 {
		t.Fatalf("flat fit = %+v", f)
	}
	noisy, _ := LinearFit([]float64{0, 1, 2, 3}, []float64{0, 10, 0, 10})
	if noisy.R2 > 0.5 {
		t.Fatalf("zig-zag must fit poorly: %+v", noisy)
	}
}

func FuzzBaseline(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	f.Add(make([]byte, 64))
	f.Fuzz(func(t *testing.T, raw []byte) {
		xs := make([]float64, 0, len(raw)/8)
		for len(raw) >= 8 {
			xs = append(xs, math.Float64frombits(binary.LittleEndian.Uint64(raw)))
			raw = raw[8:]
		}
		b := NewBaseline(xs)
		vals := Finite(xs)
		if b.N != len(vals) {
			t.Fatalf("N = %d, want %d", b.N, len(vals))
		}
		if b.N == 0 {
			return
		}
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, x := range vals {
			lo, hi = math.Min(lo, x), math.Max(hi, x)
		}
		if b.Median < lo || b.Median > hi || b.MAD < 0 && !math.IsNaN(b.MAD) {
			t.Fatalf("baseline %+v outside [%v, %v]", b, lo, hi)
		}
		_ = b.Z(vals[0], 1)
		var e EWMA
		for _, x := range xs {
			e.Update(x)
		}
		_ = e.Z(vals[0], 1)
		ys := make([]float64, len(xs))
		for i := range ys {
			ys[i] = float64(i)
		}
		_, _ = LinearFit(ys, xs)
	})
}

func BenchmarkBaseline(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	xs := make([]float64, 120) // two hours at one-minute steps
	for i := range xs {
		xs[i] = 0.2 + r.Float64()*0.05
	}
	b.ReportAllocs()
	for b.Loop() {
		_ = NewBaseline(xs)
	}
}

func BenchmarkEWMA(b *testing.B) {
	xs := make([]float64, 120)
	for i := range xs {
		xs[i] = float64(i % 7)
	}
	b.ReportAllocs()
	for b.Loop() {
		e := EWMA{Alpha: 0.1}
		for _, x := range xs {
			e.Update(x)
		}
	}
}
