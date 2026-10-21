// Package lab persists hangar's record of labs: what was applied, where the
// cluster lives, and which modules are installed with which configuration.
package lab

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/store"
)

// Status is a lab's lifecycle state.
type Status string

// Lab statuses.
const (
	StatusCreating   Status = "creating"
	StatusReady      Status = "ready"
	StatusDegraded   Status = "degraded"
	StatusStopped    Status = "stopped"
	StatusFailed     Status = "failed"
	StatusDestroying Status = "destroying"
)

// Record is the stored state of one lab.
type Record struct {
	Name          string        `json:"name"`
	BlueprintPath string        `json:"blueprintPath,omitempty"`
	Spec          blueprint.Lab `json:"spec"`
	Provider      string        `json:"provider"`
	ClusterName   string        `json:"clusterName"`
	Kubeconfig    string        `json:"kubeconfig"`
	HTTPPort      int           `json:"httpPort"`
	HTTPSPort     int           `json:"httpsPort"`
	Status        Status        `json:"status"`
	Message       string        `json:"message,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`
	UpdatedAt     time.Time     `json:"updatedAt"`
}

// ModuleStatus is a module's state within a lab.
type ModuleStatus string

// Module statuses.
const (
	ModuleInstalled ModuleStatus = "installed"
	ModuleFailed    ModuleStatus = "failed"
	ModuleSkipped   ModuleStatus = "skipped"
)

// ModuleRecord is the stored state of one module in a lab.
type ModuleRecord struct {
	Module     string       `json:"module"`
	Version    string       `json:"version,omitempty"`
	ConfigHash string       `json:"configHash,omitempty"`
	Status     ModuleStatus `json:"status"`
	Message    string       `json:"message,omitempty"`
	UpdatedAt  time.Time    `json:"updatedAt"`
}

// Store reads and writes lab records.
type Store struct {
	db  *store.DB
	now func() time.Time
}

// NewStore returns a lab store.
func NewStore(db *store.DB) *Store { return &Store{db: db, now: time.Now} }

// Get returns a lab, or KindNotFound.
func (s *Store) Get(ctx context.Context, name string) (Record, error) {
	row := s.db.Reader().QueryRowContext(ctx, `SELECT name, blueprint_path, spec, provider, cluster_name, kubeconfig,
		http_port, https_port, status, message, created_at, updated_at FROM labs WHERE name = ?`, name)
	r, err := scanLab(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "lab %q not found", name), "list labs with 'hangar ls'")
	}
	return r, err
}

// List returns all labs by name.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT name, blueprint_path, spec, provider, cluster_name, kubeconfig,
		http_port, https_port, status, message, created_at, updated_at FROM labs ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := scanLab(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type scanner interface{ Scan(dest ...any) error }

func scanLab(sc scanner) (Record, error) {
	var (
		r                Record
		spec, status     string
		created, updated int64
	)
	if err := sc.Scan(&r.Name, &r.BlueprintPath, &spec, &r.Provider, &r.ClusterName, &r.Kubeconfig,
		&r.HTTPPort, &r.HTTPSPort, &status, &r.Message, &created, &updated); err != nil {
		return Record{}, err
	}
	if err := json.Unmarshal([]byte(spec), &r.Spec); err != nil {
		return Record{}, fmt.Errorf("decoding stored blueprint of %s: %w", r.Name, err)
	}
	r.Status = Status(status)
	r.CreatedAt, r.UpdatedAt = store.FromMillis(created), store.FromMillis(updated)
	return r, nil
}

// Put creates or replaces a lab record.
func (s *Store) Put(ctx context.Context, r Record) error {
	spec, err := json.Marshal(r.Spec)
	if err != nil {
		return err
	}
	now := s.now()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	_, err = s.db.Writer().ExecContext(ctx, `INSERT INTO labs (name, blueprint_path, spec, provider, cluster_name, kubeconfig,
		http_port, https_port, status, message, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET blueprint_path = excluded.blueprint_path, spec = excluded.spec,
		provider = excluded.provider, cluster_name = excluded.cluster_name, kubeconfig = excluded.kubeconfig,
		http_port = excluded.http_port, https_port = excluded.https_port, status = excluded.status,
		message = excluded.message, updated_at = excluded.updated_at`,
		r.Name, r.BlueprintPath, string(spec), r.Provider, r.ClusterName, r.Kubeconfig,
		r.HTTPPort, r.HTTPSPort, string(r.Status), r.Message, store.Millis(r.CreatedAt), store.Millis(now))
	return err
}

// SetStatus updates a lab's status and message.
func (s *Store) SetStatus(ctx context.Context, name string, st Status, msg string) error {
	res, err := s.db.Writer().ExecContext(ctx, "UPDATE labs SET status = ?, message = ?, updated_at = ? WHERE name = ?",
		string(st), msg, store.Millis(s.now()), name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errdefs.Newf(errdefs.KindNotFound, "lab %q not found", name)
	}
	return nil
}

// Delete removes a lab and its module records.
func (s *Store) Delete(ctx context.Context, name string) error {
	_, err := s.db.Writer().ExecContext(ctx, "DELETE FROM labs WHERE name = ?", name)
	return err
}

// Modules returns a lab's module records keyed by module name.
func (s *Store) Modules(ctx context.Context, labName string) (map[string]ModuleRecord, error) {
	rows, err := s.db.Reader().QueryContext(ctx,
		"SELECT module, version, config_hash, status, message, updated_at FROM lab_modules WHERE lab = ?", labName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ModuleRecord{}
	for rows.Next() {
		var (
			m       ModuleRecord
			status  string
			updated int64
		)
		if err := rows.Scan(&m.Module, &m.Version, &m.ConfigHash, &status, &m.Message, &updated); err != nil {
			return nil, err
		}
		m.Status, m.UpdatedAt = ModuleStatus(status), store.FromMillis(updated)
		out[m.Module] = m
	}
	return out, rows.Err()
}

// PutModule records a module's state.
func (s *Store) PutModule(ctx context.Context, labName string, m ModuleRecord) error {
	_, err := s.db.Writer().ExecContext(ctx, `INSERT INTO lab_modules (lab, module, version, config_hash, status, message, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (lab, module) DO UPDATE SET version = excluded.version,
		config_hash = excluded.config_hash, status = excluded.status, message = excluded.message, updated_at = excluded.updated_at`,
		labName, m.Module, m.Version, m.ConfigHash, string(m.Status), m.Message, store.Millis(s.now()))
	return err
}

// DeleteModule forgets a module.
func (s *Store) DeleteModule(ctx context.Context, labName, module string) error {
	_, err := s.db.Writer().ExecContext(ctx, "DELETE FROM lab_modules WHERE lab = ? AND module = ?", labName, module)
	return err
}

// Files are a lab's on-disk artifacts.
type Files struct{ Dir string }

// Kubeconfig is the lab's kubeconfig path.
func (f Files) Kubeconfig() string { return filepath.Join(f.Dir, "kubeconfig") }

// Seed returns the lab's secret seed, creating it on first use. It derives
// stable passwords for lab services and never leaves this file.
func (f Files) Seed() ([]byte, error) {
	path := filepath.Join(f.Dir, "seed")
	b, err := os.ReadFile(path) //nolint:gosec // hangar-managed state file
	if err == nil && len(b) >= 32 {
		return b, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	seed := make([]byte, 32)
	_, _ = rand.Read(seed) // crypto/rand.Read never fails
	if err := fsutil.WriteFileAtomic(path, seed, 0o600); err != nil {
		return nil, err
	}
	return seed, nil
}

// Remove deletes the lab directory.
func (f Files) Remove() error { return os.RemoveAll(f.Dir) }
