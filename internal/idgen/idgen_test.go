package idgen

import (
	"slices"
	"testing"
	"time"
)

func TestNewAtMatchesULIDSpecTimestamp(t *testing.T) {
	t.Parallel()
	// Example from the ULID specification: 1469918176385 ms -> 01ARYZ6S41.
	id := NewAt(time.UnixMilli(1469918176385))
	if got := id[:10]; got != "01ARYZ6S41" {
		t.Fatalf("timestamp prefix = %s, want 01ARYZ6S41 (id %s)", got, id)
	}
	if !Valid(id) {
		t.Fatalf("Valid(%s) = false", id)
	}
}

func TestIDsSortByTime(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	ids := make([]string, 0, 50)
	for i := range 50 {
		ids = append(ids, NewAt(base.Add(time.Duration(i)*time.Millisecond)))
	}
	if !slices.IsSorted(ids) {
		t.Fatal("IDs generated in time order must sort lexicographically")
	}
}

func TestNewIsUnique(t *testing.T) {
	t.Parallel()
	seen := make(map[string]bool, 10000)
	for range 10000 {
		id := New()
		if seen[id] {
			t.Fatalf("duplicate id %s", id)
		}
		seen[id] = true
	}
}

func TestValid(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "short", "81ARYZ6S41TSV4RRFFQ69G5FAV", "01ARYZ6S41TSV4RRFFQ69G5FAU!", "01ARYZ6S41TSV4RRFFQ69G5FAI"} {
		if Valid(s) {
			t.Errorf("Valid(%q) = true", s)
		}
	}
	if !Valid("01ARYZ6S41TSV4RRFFQ69G5FAV") {
		t.Error("spec example should be valid")
	}
}

func BenchmarkNew(b *testing.B) {
	for b.Loop() {
		_ = New()
	}
}
