package app

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/telemetry"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestConfigStore(t *testing.T, content string, env map[string]string) (*ConfigStore, *fakeClock) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	getenv := func(k string) string { return env[k] }
	cfg, err := config.Load(path, false, getenv)
	if err != nil {
		t.Fatal(err)
	}
	s := NewConfigStore(path, filepath.Join(dir, "backups"), cfg, getenv, telemetry.Discard())
	clock := &fakeClock{t: time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)}
	s.now = clock.now
	s.lastCheck.Store(clock.now().UnixNano())
	return s, clock
}

func addProvider(name string) func(*config.Config) error {
	return func(c *config.Config) error {
		if c.AI.Providers == nil {
			c.AI.Providers = map[string]config.ProviderConfig{}
		}
		c.AI.Providers[name] = config.ProviderConfig{Type: config.ProviderOllama, Model: "llama3.2"}
		return nil
	}
}

func TestConfigStoreUpdate(t *testing.T) {
	t.Parallel()
	s, _ := newTestConfigStore(t, "log: {level: info}\n", map[string]string{"HANGAR_LOG_LEVEL": "debug"})
	if got := s.Get().Log.Level; got != "debug" {
		t.Fatalf("environment override not applied: %q", got)
	}
	cfg, err := s.Update(addProvider("local"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.AI.Providers["local"]; !ok || s.Get().Log.Level != "debug" {
		t.Fatalf("after update: %+v", s.Get())
	}
	data, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "debug") || !strings.Contains(string(data), "level: info") {
		t.Fatalf("environment overrides must not be persisted:\n%s", data)
	}
	backups, err := s.Backups()
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, %v", backups, err)
	}
	if b, _ := s.Backup(backups[0].Name); string(b) != "log: {level: info}\n" {
		t.Fatalf("backup = %q", b)
	}

	// An invalid change is rejected and nothing is written.
	_, err = s.Update(func(c *config.Config) error { c.AI.Default = "missing"; return nil })
	if !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("invalid update = %v", err)
	}
	if after, _ := os.ReadFile(s.Path()); !bytes.Equal(after, data) {
		t.Fatal("a rejected update must not touch the file")
	}
	// fn's own error is returned as is.
	boom := errors.New("boom")
	if _, err := s.Update(func(*config.Config) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestConfigStoreSeesExternalEdits(t *testing.T) {
	t.Parallel()
	s, clock := newTestConfigStore(t, "", nil)
	v := s.Version()
	if err := os.WriteFile(s.Path(), []byte("ai:\n  providers:\n    cli: {type: ollama, model: m}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get().AI.Providers["cli"]; ok {
		t.Fatal("checks are throttled; the edit must not be seen within a second")
	}
	clock.advance(2 * time.Second)
	if _, ok := s.Get().AI.Providers["cli"]; !ok || s.Version() == v {
		t.Fatalf("external edit not loaded: %+v", s.Get().AI)
	}

	// An invalid edit keeps the last good configuration and reports why.
	if err := os.WriteFile(s.Path(), []byte("ai: {default: nope}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock.advance(2 * time.Second)
	if _, ok := s.Get().AI.Providers["cli"]; !ok || s.LoadError() == nil || !strings.Contains(s.LoadError().Error(), "nope") {
		t.Fatalf("config = %+v, load error = %v", s.Get().AI, s.LoadError())
	}
	// Fixing the file clears the error.
	if err := os.WriteFile(s.Path(), []byte("log: {level: error}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock.advance(2 * time.Second)
	if s.LoadError() != nil || s.Get().Log.Level != "error" {
		t.Fatalf("level = %q, load error = %v", s.Get().Log.Level, s.LoadError())
	}
}

func TestConfigStoreSaveRaw(t *testing.T) {
	t.Parallel()
	s, clock := newTestConfigStore(t, "# mine\nlog: {level: info}\n", nil)
	data, hash, err := s.Raw()
	if err != nil || hash == "" || !strings.HasPrefix(string(data), "# mine") {
		t.Fatalf("raw = %q %q %v", data, hash, err)
	}
	edited := "# mine, kept\nlog: {level: warn} # inline comment\n"
	cfg, err := s.SaveRaw([]byte(edited), hash)
	if err != nil || cfg.Log.Level != "warn" {
		t.Fatalf("save = %+v, %v", cfg.Log, err)
	}
	if got, _ := os.ReadFile(s.Path()); string(got) != edited {
		t.Fatalf("comments must be kept exactly:\n%s", got)
	}
	// A stale hash is a conflict.
	if _, err := s.SaveRaw([]byte("log: {level: error}\n"), hash); !errdefs.Is(err, errdefs.KindConflict) || !errors.Is(err, ErrConfigConflict) {
		t.Fatalf("stale save = %v", err)
	}
	// Invalid YAML and invalid values are rejected.
	_, hash, _ = s.Raw()
	for _, bad := range []string{"log: [", "colour: blue\n", "ui: {address: 0.0.0.0:80}\n"} {
		if _, err := s.SaveRaw([]byte(bad), hash); err == nil {
			t.Errorf("SaveRaw(%q) must fail", bad)
		}
	}
	if got, _ := os.ReadFile(s.Path()); string(got) != edited {
		t.Fatal("rejected saves must not touch the file")
	}
	// A missing trailing newline is added.
	if _, err := s.SaveRaw([]byte("log: {level: error}"), hash); err != nil {
		t.Fatal(err)
	}
	clock.advance(2 * time.Second)
	if got, _ := os.ReadFile(s.Path()); string(got) != "log: {level: error}\n" || s.Get().Log.Level != "error" {
		t.Fatalf("file = %q", got)
	}
}

func TestConfigStoreMissingFile(t *testing.T) {
	t.Parallel()
	s, _ := newTestConfigStore(t, "", nil)
	data, hash, err := s.Raw()
	if err != nil || hash != "" || !strings.Contains(string(data), "address: 127.0.0.1:4264") {
		t.Fatalf("raw = %q %q %v", data, hash, err)
	}
	if _, err := s.SaveRaw(data, hash); err != nil {
		t.Fatalf("saving the example must create the file: %v", err)
	}
	if backups, _ := s.Backups(); len(backups) != 0 {
		t.Fatalf("nothing to back up when the file did not exist: %v", backups)
	}
}

func TestConfigStoreBackupsRotateAndRestore(t *testing.T) {
	t.Parallel()
	s, clock := newTestConfigStore(t, "log: {level: info}\n", nil)
	s.KeepBackups = 3
	for i := range 5 {
		clock.advance(time.Second)
		if _, err := s.Update(addProvider(fmt.Sprintf("p%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	backups, err := s.Backups()
	if err != nil || len(backups) != 3 {
		t.Fatalf("backups = %d, %v", len(backups), err)
	}
	if backups[0].Name <= backups[1].Name || backups[1].Name <= backups[2].Name {
		t.Fatalf("backups must be newest first: %v", backups)
	}
	oldest := backups[2].Name
	cfg, err := s.Restore(oldest)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.AI.Providers) != 2 {
		t.Fatalf("restored providers = %v", cfg.AI.Providers)
	}
	if after, _ := s.Backups(); after[0].Name == backups[0].Name {
		t.Fatal("restoring must back up the current file first")
	}
	for _, bad := range []string{"../config.yaml", "config.yaml", "config-x.json", "/etc/passwd"} {
		if _, err := s.Backup(bad); !errdefs.Is(err, errdefs.KindInvalidArgument) {
			t.Errorf("Backup(%q) = %v", bad, err)
		}
	}
}

func TestConfigStoreConcurrentUpdates(t *testing.T) {
	t.Parallel()
	s, _ := newTestConfigStore(t, "", nil)
	s.KeepBackups = 100
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			if _, err := s.Update(addProvider(fmt.Sprintf("p%d", i))); err != nil {
				t.Error(err)
			}
			_ = s.Get()
		})
	}
	wg.Wait()
	if n := len(s.Get().AI.Providers); n != 16 {
		t.Fatalf("lost updates: %d providers", n)
	}
}
