package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

func TestTailFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.log")
	if _, err := tailFile(path, 10); !errdefs.IsNotFound(err) {
		t.Fatalf("missing log = %v", err)
	}
	var b strings.Builder
	for i := range 300 {
		fmt.Fprintf(&b, "line %d\r\n", i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := tailFile(path, 3)
	if err != nil || !slices.Equal(got, []string{"line 297", "line 298", "line 299"}) {
		t.Fatalf("tail = %q, %v", got, err)
	}
	all, err := tailFile(path, 5000)
	if err != nil || len(all) != 300 || all[0] != "line 0" {
		t.Fatalf("tail all = %d lines, %v", len(all), err)
	}

	// Huge logs are read from the end only, without a partial first line.
	big := strings.Repeat("x", maxTailBytes) + "\npartial-tail-test\nlast\n"
	if err := os.WriteFile(path, []byte("first\n"+big), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = tailFile(path, 5)
	if err != nil || len(got) != 2 || got[0] != "partial-tail-test" || got[1] != "last" {
		t.Fatalf("tail of a big log = %d lines (%.20q…), %v", len(got), got, err)
	}
}
