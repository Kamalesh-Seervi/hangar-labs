package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/fsutil"
)

// ConfigStore owns the global configuration of a running hangar: commands
// and the dashboard read immutable snapshots, and every change goes through
// Update or SaveRaw, which validate, back up and write the file atomically.
// Edits made by other processes (a CLI command while the dashboard runs) are
// noticed and loaded.
type ConfigStore struct {
	path      string
	backupDir string
	getenv    func(string) string
	log       *slog.Logger
	now       func() time.Time

	// KeepBackups is how many backups of the file are kept (default 20).
	KeepBackups int

	mu        sync.Mutex // serializes writes and reloads
	cur       atomic.Pointer[configSnapshot]
	lastCheck atomic.Int64 // unix nanos of the last external-change check
	version   atomic.Uint64
}

type configSnapshot struct {
	cfg config.Config
	// hash identifies the file content the snapshot came from ("" when the
	// file does not exist), for optimistic concurrency in editors.
	hash  string
	stamp fileStamp
	// loadErr is set when the file changed on disk but is invalid: the
	// snapshot keeps the last good configuration.
	loadErr error
}

type fileStamp struct {
	exists  bool
	size    int64
	modTime time.Time
}

func (f fileStamp) same(o fileStamp) bool {
	return f.exists == o.exists && f.size == o.size && f.modTime.Equal(o.modTime)
}

// externalCheckEvery limits how often Get looks for edits by other processes.
const externalCheckEvery = time.Second

// NewConfigStore returns a store for the file at path, seeded with cfg (as
// loaded at startup). Backups go to backupDir.
func NewConfigStore(path, backupDir string, cfg config.Config, getenv func(string) string, log *slog.Logger) *ConfigStore {
	if getenv == nil {
		getenv = os.Getenv
	}
	s := &ConfigStore{path: path, backupDir: backupDir, getenv: getenv, log: log, now: time.Now, KeepBackups: 20}
	data, stamp, _ := readStamped(path)
	s.cur.Store(&configSnapshot{cfg: cfg, hash: contentHash(data, stamp.exists), stamp: stamp})
	s.lastCheck.Store(s.now().UnixNano())
	return s
}

// Path is the configuration file.
func (s *ConfigStore) Path() string { return s.path }

// Get returns the current configuration. Callers must not modify its maps.
func (s *ConfigStore) Get() config.Config {
	s.checkExternal()
	return s.cur.Load().cfg
}

// Version increases whenever the configuration changes, from this process
// or another.
func (s *ConfigStore) Version() uint64 {
	s.checkExternal()
	return s.version.Load()
}

// LoadError reports why the file on disk could not be loaded, if it was
// edited into an invalid state; the last good configuration stays in use.
func (s *ConfigStore) LoadError() error {
	s.checkExternal()
	return s.cur.Load().loadErr
}

// Set replaces the in-memory configuration without writing the file, for
// tests and for configurations that come from flags.
func (s *ConfigStore) Set(cfg config.Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.cur.Load()
	s.cur.Store(&configSnapshot{cfg: cfg, hash: old.hash, stamp: old.stamp})
	s.version.Add(1)
}

// checkExternal reloads the file when another process changed it.
func (s *ConfigStore) checkExternal() {
	now := s.now().UnixNano()
	last := s.lastCheck.Load()
	if now-last < int64(externalCheckEvery) || !s.lastCheck.CompareAndSwap(last, now) {
		return
	}
	if statStamp(s.path).same(s.cur.Load().stamp) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.reloadLocked(); err != nil && s.log != nil {
		s.log.Warn("configuration file changed but is invalid; keeping the previous configuration", "path", s.path, "err", err)
	}
}

// Reload reads the file again.
func (s *ConfigStore) Reload() (config.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reloadLocked()
}

func (s *ConfigStore) reloadLocked() (config.Config, error) {
	data, stamp, err := readStamped(s.path)
	if err != nil {
		return s.cur.Load().cfg, err
	}
	hash := contentHash(data, stamp.exists)
	old := s.cur.Load()
	if hash == old.hash && old.loadErr == nil {
		s.cur.Store(&configSnapshot{cfg: old.cfg, hash: hash, stamp: stamp})
		return old.cfg, nil
	}
	cfg, err := config.Parse(data, s.getenv)
	if err != nil {
		err = errdefs.WithHint(fmt.Errorf("%s: %w", s.path, err), "fix the file in the dashboard's Configuration page or an editor")
		s.cur.Store(&configSnapshot{cfg: old.cfg, hash: hash, stamp: stamp, loadErr: err})
		s.version.Add(1)
		return old.cfg, err
	}
	s.cur.Store(&configSnapshot{cfg: cfg, hash: hash, stamp: stamp})
	s.version.Add(1)
	return cfg, nil
}

// Update applies fn to the configuration file and saves it. The file is
// read without environment overrides, so overrides such as
// HANGAR_LOG_LEVEL are never persisted; the previous file is backed up.
func (s *ConfigStore) Update(fn func(*config.Config) error) (config.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, stamp, err := readStamped(s.path)
	if err != nil {
		return config.Config{}, err
	}
	cfg, err := config.Parse(data, nil)
	if err != nil {
		return config.Config{}, errdefs.WithHint(fmt.Errorf("%s: %w", s.path, err), "fix the file first (Configuration page or an editor)")
	}
	if err := fn(&cfg); err != nil {
		return config.Config{}, err
	}
	out, err := config.Marshal(cfg)
	if err != nil {
		return config.Config{}, err
	}
	if err := s.writeLocked(data, stamp.exists, out); err != nil {
		return config.Config{}, err
	}
	return s.reloadLocked()
}

// Raw returns the configuration file's content and its hash. A missing file
// yields an example built from the defaults.
func (s *ConfigStore) Raw() (data []byte, hash string, err error) {
	data, stamp, err := readStamped(s.path)
	if err != nil {
		return nil, "", err
	}
	hash = contentHash(data, stamp.exists)
	if !stamp.exists {
		data, err = config.Marshal(config.Default())
	}
	return data, hash, err
}

// ErrConfigConflict reports that the file changed since the editor loaded it.
var ErrConfigConflict = errors.New("the configuration file changed since you opened it")

// SaveRaw replaces the file with data after validating it, if the file
// still has the content identified by expectHash (from Raw). Comments and
// formatting are kept exactly.
func (s *ConfigStore) SaveRaw(data []byte, expectHash string) (config.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, stamp, err := readStamped(s.path)
	if err != nil {
		return config.Config{}, err
	}
	if contentHash(cur, stamp.exists) != expectHash {
		return config.Config{}, errdefs.WithHint(errdefs.Wrap(errdefs.KindConflict, ErrConfigConflict),
			"reload to see the current file, then apply your change again")
	}
	if _, err := config.Parse(data, nil); err != nil {
		return config.Config{}, err
	}
	if !bytes.HasSuffix(data, []byte("\n")) {
		data = append(slices.Clone(data), '\n')
	}
	if err := s.writeLocked(cur, stamp.exists, data); err != nil {
		return config.Config{}, err
	}
	return s.reloadLocked()
}

// Hash identifies the configuration file's current content.
func (s *ConfigStore) Hash() string {
	s.checkExternal()
	return s.cur.Load().hash
}

func (s *ConfigStore) writeLocked(previous []byte, existed bool, next []byte) error {
	if existed && !bytes.Equal(previous, next) {
		if err := s.backupLocked(previous); err != nil {
			return fmt.Errorf("backing up %s: %w", s.path, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(s.path, next, 0o600)
}

// ConfigBackup is one saved copy of the configuration file.
type ConfigBackup = Backup

func (s *ConfigStore) backups() backups {
	return backups{dir: s.backupDir, prefix: "config-", suffix: ".yaml", keep: s.KeepBackups, now: s.now}
}

func (s *ConfigStore) backupLocked(data []byte) error {
	return s.backups().save(data)
}

// Backups lists saved copies of the file, newest first.
func (s *ConfigStore) Backups() ([]ConfigBackup, error) { return s.backups().list() }

// Backup returns a saved copy's content.
func (s *ConfigStore) Backup(name string) ([]byte, error) { return s.backups().read(name) }

// Restore makes a backup the current configuration (backing up the
// current file first).
func (s *ConfigStore) Restore(name string) (config.Config, error) {
	data, err := s.Backup(name)
	if err != nil {
		return config.Config{}, err
	}
	_, hash, err := s.Raw()
	if err != nil {
		return config.Config{}, err
	}
	return s.SaveRaw(data, hash)
}

func readStamped(path string) ([]byte, fileStamp, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the user's own configuration file
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fileStamp{}, nil
	}
	if err != nil {
		return nil, fileStamp{}, fmt.Errorf("reading %s: %w", path, err)
	}
	return data, statStamp(path), nil
}

func statStamp(path string) fileStamp {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{exists: true, size: info.Size(), modTime: info.ModTime()}
}

func contentHash(data []byte, exists bool) string {
	if !exists {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
