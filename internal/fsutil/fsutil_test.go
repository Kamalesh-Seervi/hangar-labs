package fsutil

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

func TestWriteFileAtomic(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "config.yaml")

	if err := WriteFileAtomic(path, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "v2" {
		t.Fatalf("content = %q, %v", got, err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("perm = %v", st.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestTryLockConflictNamesHolder(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lab.lock")
	l1, err := TryLock(path, "hangar up")
	if err != nil {
		t.Fatal(err)
	}
	_, err = TryLock(path, "hangar destroy")
	if !errdefs.IsConflict(err) {
		t.Fatalf("second TryLock err = %v, want conflict", err)
	}
	if !strings.Contains(err.Error(), "hangar up") {
		t.Fatalf("error should name holder: %v", err)
	}
	if err := l1.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := l1.Unlock(); err != nil {
		t.Fatalf("double unlock: %v", err)
	}
	l2, err := TryLock(path, "hangar destroy")
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	_ = l2.Unlock()
}

func TestLockWaitsAndRespectsContext(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lab.lock")
	held, err := TryLock(path, "holder")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if _, err := Lock(ctx, path, "waiter"); !errdefs.Is(err, errdefs.KindDeadlineExceeded) {
		t.Fatalf("Lock err = %v, want deadline exceeded", err)
	}

	var wg sync.WaitGroup
	acquired := make(chan *FileLock, 1)
	wg.Go(func() {
		l, err := Lock(t.Context(), path, "waiter")
		if err != nil {
			t.Error(err)
			return
		}
		acquired <- l
	})
	time.Sleep(50 * time.Millisecond)
	_ = held.Unlock()
	wg.Wait()
	l := <-acquired
	_ = l.Unlock()
}
