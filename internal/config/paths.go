package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Paths holds hangar's on-disk locations. Directories follow the XDG base
// directory spec on every OS (like gh, kubectl plugins and most DevOps CLIs),
// unless HANGAR_HOME roots everything in one place.
type Paths struct {
	ConfigDir string `json:"configDir"`
	StateDir  string `json:"stateDir"`
	CacheDir  string `json:"cacheDir"`
}

// ConfigFile is the global configuration file.
func (p Paths) ConfigFile() string { return filepath.Join(p.ConfigDir, "config.yaml") }

// DBFile is the SQLite state database.
func (p Paths) DBFile() string { return filepath.Join(p.StateDir, "hangar.db") }

// RunDir holds locks, sockets and pid files.
func (p Paths) RunDir() string { return filepath.Join(p.StateDir, "run") }

// LabsDir holds per-lab state (kubeconfigs, generated certificates, ...).
func (p Paths) LabsDir() string { return filepath.Join(p.StateDir, "labs") }

// LabDir returns the state directory of one lab.
func (p Paths) LabDir(name string) string { return filepath.Join(p.LabsDir(), name) }

// ResolvePaths computes locations from the environment.
func ResolvePaths(getenv func(string) string) (Paths, error) {
	if h := strings.TrimSpace(getenv("HANGAR_HOME")); h != "" {
		root, err := filepath.Abs(h)
		if err != nil {
			return Paths{}, err
		}
		return Paths{
			ConfigDir: root,
			StateDir:  filepath.Join(root, "state"),
			CacheDir:  filepath.Join(root, "cache"),
		}, nil
	}
	home := getenv("HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, errors.New("cannot determine home directory: set HOME or HANGAR_HOME")
		}
		home = h
	}
	xdg := func(env, fallback string) string {
		// The XDG spec says relative paths must be ignored.
		if v := getenv(env); v != "" && filepath.IsAbs(v) {
			return v
		}
		return filepath.Join(home, fallback)
	}
	return Paths{
		ConfigDir: filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "hangar"),
		StateDir:  filepath.Join(xdg("XDG_STATE_HOME", filepath.Join(".local", "state")), "hangar"),
		CacheDir:  filepath.Join(xdg("XDG_CACHE_HOME", ".cache"), "hangar"),
	}, nil
}

// Ensure creates all directories with owner-only permissions.
func (p Paths) Ensure() error {
	for _, d := range []string{p.ConfigDir, p.StateDir, p.CacheDir, p.RunDir(), p.LabsDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}
