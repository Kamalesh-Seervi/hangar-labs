package daemon

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
)

// MaxLogBytes is the size at which the launchd log is rotated.
const MaxLogBytes = 10 << 20

// LogFile is where launchd writes the service's output.
func LogFile(p config.Paths) string { return filepath.Join(p.StateDir, "logs", "daemon.log") }

// TrimLog keeps a log file bounded. launchd holds the file open in append
// mode, so the file is copied to path.1 and truncated in place rather than
// renamed.
func TrimLog(path string, limit int64) error {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && fi.Size() <= limit) {
		return nil
	}
	if err != nil {
		return err
	}
	src, err := os.Open(path) //nolint:gosec // hangar-owned log path
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(path+".1", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // hangar-owned log path
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Truncate(path, 0)
}
