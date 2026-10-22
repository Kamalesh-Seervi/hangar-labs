package app

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
)

// Backup is one saved copy of a file hangar edits.
type Backup struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	SavedAt time.Time `json:"savedAt"`
}

// backups keeps rotating copies of a file before hangar overwrites it.
type backups struct {
	dir    string
	prefix string // e.g. "config-"
	suffix string // e.g. ".yaml"
	keep   int
	now    func() time.Time
}

// save stores data as the newest backup and drops the oldest beyond keep.
func (b backups) save(data []byte) error {
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return err
	}
	// Names sort by time: a UTC timestamp, then a counter for saves within
	// the same millisecond.
	stamp := strings.ReplaceAll(b.now().UTC().Format("20060102T150405.000Z"), ".", "")
	var name string
	for i := 0; ; i++ {
		name = fmt.Sprintf("%s%s-%02d%s", b.prefix, stamp, i, b.suffix)
		if _, err := os.Lstat(filepath.Join(b.dir, name)); errors.Is(err, fs.ErrNotExist) {
			break
		}
		if i >= 99 {
			return errdefs.Newf(errdefs.KindConflict, "too many backups within one millisecond")
		}
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(b.dir, name), data, 0o600); err != nil {
		return err
	}
	list, err := b.list()
	if err != nil {
		return err
	}
	for _, old := range list[min(len(list), max(b.keep, 1)):] {
		_ = os.Remove(filepath.Join(b.dir, old.Name))
	}
	return nil
}

// list returns the backups, newest first.
func (b backups) list() ([]Backup, error) {
	entries, err := os.ReadDir(b.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Backup
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !b.owns(name) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, Backup{Name: name, Size: info.Size(), SavedAt: info.ModTime()})
	}
	slices.SortFunc(out, func(x, y Backup) int { return strings.Compare(y.Name, x.Name) })
	return out, nil
}

func (b backups) owns(name string) bool {
	return name == filepath.Base(name) && strings.HasPrefix(name, b.prefix) && strings.HasSuffix(name, b.suffix)
}

// read returns a backup's content.
func (b backups) read(name string) ([]byte, error) {
	if !b.owns(name) {
		return nil, errdefs.Newf(errdefs.KindInvalidArgument, "%q is not a backup of this file", name)
	}
	data, err := os.ReadFile(filepath.Join(b.dir, name)) //nolint:gosec // name is validated above
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errdefs.Newf(errdefs.KindNotFound, "backup %s not found", name)
	}
	return data, err
}
