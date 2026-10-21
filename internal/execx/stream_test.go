//go:build unix

package execx

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStream(t *testing.T) {
	t.Parallel()
	var lines []string
	code, err := Stream(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "echo one; echo two >&2; printf 'no newline'; exit 3"}}, func(l string) { lines = append(lines, l) })
	if err != nil || code != 3 {
		t.Fatalf("code = %d, err = %v", code, err)
	}
	if !slices.Equal(lines, []string{"one", "two", "no newline"}) {
		t.Fatalf("lines = %q", lines)
	}

	// Long lines are split, not dropped.
	lines = nil
	if _, err := Stream(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "head -c 40000 /dev/zero | tr '\\0' x; echo"}}, func(l string) { lines = append(lines, l) }); err != nil {
		t.Fatal(err)
	}
	if total := len(strings.Join(lines, "")); total != 40000 || len(lines) < 3 {
		t.Fatalf("got %d lines, %d bytes", len(lines), total)
	}

	if _, err := Stream(t.Context(), Cmd{Name: "definitely-not-a-command-hangar"}, func(string) {}); err == nil {
		t.Fatal("a missing binary must fail")
	}
}

func TestStreamCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	// The trap shows the command is interrupted before it is killed.
	var lines []string
	_, err := Stream(ctx, Cmd{Name: "sh", Args: []string{"-c", "trap 'echo interrupted; exit 130' INT; echo started; sleep 30 & wait"}, GracePeriod: 3 * time.Second},
		func(l string) { lines = append(lines, l) })
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
	if !slices.Contains(lines, "interrupted") {
		t.Fatalf("lines = %q: the command must get an interrupt first", lines)
	}
}
