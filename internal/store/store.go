// Package store persists hangar state in an embedded, CGO-free SQLite database.
//
// SQLite allows one writer at a time, so the store keeps a single-connection
// write pool (transactions start IMMEDIATE to avoid upgrade deadlocks) and a
// separate query-only read pool that runs concurrently thanks to WAL mode.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// DB is hangar's state database.
type DB struct {
	path  string
	write *sql.DB
	read  *sql.DB
}

// Options tunes Open. Zero values select defaults.
type Options struct {
	// ReadConns is the size of the read pool (default 4).
	ReadConns int
	// BusyTimeout is how long a connection waits on a locked database (default 5s).
	BusyTimeout time.Duration
}

// Open opens (creating if needed) the database at file and applies pending migrations.
func Open(ctx context.Context, file string, opts Options) (*DB, error) {
	if opts.ReadConns <= 0 {
		opts.ReadConns = 4
	}
	if opts.BusyTimeout <= 0 {
		opts.BusyTimeout = 5 * time.Second
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return nil, fmt.Errorf("creating state directory: %w", err)
	}

	write, err := sql.Open("sqlite", dsn(file, opts, false))
	if err != nil {
		return nil, err
	}
	write.SetMaxOpenConns(1)
	write.SetMaxIdleConns(1)
	write.SetConnMaxLifetime(0)

	db := &DB{path: file, write: write}
	if err := write.PingContext(ctx); err != nil {
		_ = write.Close()
		return nil, errdefs.WithHint(fmt.Errorf("opening state database %s: %w", file, err),
			"check permissions of the state directory, or set HANGAR_HOME")
	}
	if err := migrate(ctx, write, migrationsFS); err != nil {
		_ = write.Close()
		return nil, err
	}
	// Restrict the database file itself to the owner; it may hold job logs.
	_ = os.Chmod(file, 0o600)

	read, err := sql.Open("sqlite", dsn(file, opts, true))
	if err != nil {
		_ = write.Close()
		return nil, err
	}
	read.SetMaxOpenConns(opts.ReadConns)
	read.SetMaxIdleConns(opts.ReadConns)
	db.read = read
	if err := read.PingContext(ctx); err != nil {
		_ = db.CloseContext(ctx)
		return nil, err
	}
	return db, nil
}

func dsn(file string, opts Options, readOnly bool) string {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout("+strconv.FormatInt(opts.BusyTimeout.Milliseconds(), 10)+")")
	q.Add("_pragma", "foreign_keys(1)")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(NORMAL)")
		q.Set("_txlock", "immediate")
	}
	u := url.URL{Scheme: "file", Path: file, RawQuery: q.Encode()}
	return u.String()
}

// Path returns the database file location.
func (db *DB) Path() string { return db.path }

// Reader returns the concurrent, query-only pool.
func (db *DB) Reader() *sql.DB { return db.read }

// Writer returns the single-connection write pool. Prefer WriteTx.
func (db *DB) Writer() *sql.DB { return db.write }

// WriteTx runs fn in a write transaction, committing on success and rolling
// back on error or panic.
func (db *DB) WriteTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
	}()
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Close checkpoints the WAL and closes both pools.
func (db *DB) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return db.CloseContext(ctx)
}

// CloseContext is Close with a caller-provided deadline for the final checkpoint.
func (db *DB) CloseContext(ctx context.Context) error {
	var errs []error
	if db.read != nil {
		errs = append(errs, db.read.Close())
	}
	if db.write != nil {
		_, _ = db.write.ExecContext(ctx, "PRAGMA optimize; PRAGMA wal_checkpoint(TRUNCATE);")
		errs = append(errs, db.write.Close())
	}
	return errors.Join(errs...)
}

// HasFTS5 reports whether full-text search is available.
func (db *DB) HasFTS5(ctx context.Context) bool {
	_, err := db.write.ExecContext(ctx, "CREATE VIRTUAL TABLE IF NOT EXISTS temp.fts5_probe USING fts5(x); DROP TABLE temp.fts5_probe;")
	return err == nil
}

// SchemaVersion returns the latest applied migration version.
func (db *DB) SchemaVersion(ctx context.Context) (int, error) {
	var v int
	err := db.read.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&v)
	return v, err
}

type migration struct {
	version int
	name    string
	sql     string
}

func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.Glob(fsys, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	ms := make([]migration, 0, len(entries))
	for _, e := range entries {
		base := path.Base(e)
		num, name, ok := strings.Cut(strings.TrimSuffix(base, ".sql"), "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil || v <= 0 {
			return nil, fmt.Errorf("migration %s: name must look like 0001_description.sql", base)
		}
		body, err := fs.ReadFile(fsys, e)
		if err != nil {
			return nil, err
		}
		ms = append(ms, migration{version: v, name: name, sql: string(body)})
	}
	slices.SortFunc(ms, func(a, b migration) int { return a.version - b.version })
	for i := 1; i < len(ms); i++ {
		if ms[i].version == ms[i-1].version {
			return nil, fmt.Errorf("duplicate migration version %d", ms[i].version)
		}
	}
	return ms, nil
}

func migrate(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	ms, err := loadMigrations(fsys)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL) STRICT`); err != nil {
		return fmt.Errorf("creating schema_migrations: %w", err)
	}
	var current int
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&current); err != nil {
		return err
	}
	latest := 0
	if len(ms) > 0 {
		latest = ms[len(ms)-1].version
	}
	if current > latest {
		return errdefs.WithHint(
			errdefs.Newf(errdefs.KindFailedPrecondition,
				"state database schema v%d is newer than this hangar supports (v%d)", current, latest),
			"upgrade hangar (brew upgrade hangar), or point HANGAR_HOME at a fresh directory")
	}
	for _, m := range ms {
		if m.version <= current {
			continue
		}
		if err := applyMigration(ctx, db, m); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, m migration) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, m.sql); err != nil {
		return fmt.Errorf("applying migration %04d_%s: %w", m.version, m.name, err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
		m.version, m.name, time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}
