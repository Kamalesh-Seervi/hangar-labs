//go:build unix

package fsutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

// FileLock is an exclusive advisory lock backed by flock(2). It coordinates
// processes (CLI and daemon) as well as goroutines that open the lock
// separately, because flock locks belong to open file descriptions.
type FileLock struct {
	f    *os.File
	path string
}

const lockPollInterval = 100 * time.Millisecond

// TryLock acquires the lock without waiting. If another holder owns it, the
// returned error is KindConflict and names the holder when known.
func TryLock(path, owner string) (*FileLock, error) {
	f, err := openLockFile(path)
	if err != nil {
		return nil, err
	}
	if err := flock(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return finishLock(f, path, owner)
}

// Lock blocks until the lock is acquired or ctx is done.
func Lock(ctx context.Context, path, owner string) (*FileLock, error) {
	f, err := openLockFile(path)
	if err != nil {
		return nil, err
	}
	t := time.NewTicker(lockPollInterval)
	defer t.Stop()
	for {
		err := flock(f)
		if err == nil {
			return finishLock(f, path, owner)
		}
		if !errdefs.IsConflict(err) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("waiting for lock %s: %w", path, ctx.Err())
		case <-t.C:
		}
	}
}

// Unlock releases the lock. It is safe to call more than once.
func (l *FileLock) Unlock() error {
	if l == nil || l.f == nil {
		return nil
	}
	f := l.f
	l.f = nil
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:gosec // fd fits in int on supported platforms
	return errors.Join(err, f.Close())
}

// Holder returns the owner recorded in a lock file, if any.
func Holder(path string) string {
	b, err := os.ReadFile(path) //nolint:gosec // path is a hangar-managed lock file
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func openLockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // path is a hangar-managed lock file
	if err != nil {
		return nil, fmt.Errorf("opening lock %s: %w", path, err)
	}
	return f, nil
}

func flock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // fd fits in int on supported platforms
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		holder := Holder(f.Name())
		msg := "lock " + f.Name() + " is held by another process"
		if holder != "" {
			msg += " (" + holder + ")"
		}
		return errdefs.New(errdefs.KindConflict, msg)
	}
	return fmt.Errorf("locking %s: %w", f.Name(), err)
}

func finishLock(f *os.File, path, owner string) (*FileLock, error) {
	info := "pid " + strconv.Itoa(os.Getpid())
	if owner != "" {
		info += ": " + owner
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(info+"\n"), 0)
	}
	return &FileLock{f: f, path: path}, nil
}
