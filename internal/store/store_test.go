package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	// A space in the path exercises URI escaping in the DSN.
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "with space", "hangar.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return db
}

func TestOpenAppliesMigrationsAndPragmas(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	ctx := t.Context()

	v, err := db.SchemaVersion(ctx)
	if err != nil || v < 1 {
		t.Fatalf("schema version = %d, %v", v, err)
	}
	var mode string
	if err := db.Writer().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v", mode, err)
	}
	var fk int
	if err := db.Reader().QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys on read pool = %d, %v", fk, err)
	}
	st, err := os.Stat(db.Path())
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("db file perm = %v, %v", st, err)
	}
	if !db.HasFTS5(ctx) {
		t.Fatal("FTS5 must be available for the runbook knowledge base")
	}
}

func TestReadPoolIsQueryOnly(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	_, err := db.Reader().ExecContext(t.Context(), "INSERT INTO settings (key, value, updated_at) VALUES ('k', 'v', 0)")
	if err == nil {
		t.Fatal("writes through the read pool must fail")
	}
}

func TestReopenIsIdempotent(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "hangar.db")
	for range 2 {
		db, err := Open(t.Context(), file, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PutSetting(t.Context(), "k", "v"); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSettings(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	ctx := t.Context()
	if _, err := db.GetSetting(ctx, "active-lab"); !errdefs.IsNotFound(err) {
		t.Fatalf("missing setting err = %v", err)
	}
	if err := db.PutSetting(ctx, "active-lab", "dev"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutSetting(ctx, "active-lab", "work"); err != nil {
		t.Fatal(err)
	}
	if v, err := db.GetSetting(ctx, "active-lab"); err != nil || v != "work" {
		t.Fatalf("GetSetting = %q, %v", v, err)
	}
	if err := db.DeleteSetting(ctx, "active-lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetSetting(ctx, "active-lab"); !errdefs.IsNotFound(err) {
		t.Fatalf("after delete err = %v", err)
	}
}

func TestWriteTxRollsBackOnErrorAndPanic(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	ctx := t.Context()
	insert := func(tx *sql.Tx, k string) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO settings (key, value, updated_at) VALUES (?, 'v', 0)", k)
		return err
	}
	boom := errors.New("boom")
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := insert(tx, "a"); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = db.WriteTx(ctx, func(tx *sql.Tx) error {
			_ = insert(tx, "b")
			panic("kaboom")
		})
	}()
	for _, k := range []string{"a", "b"} {
		if _, err := db.GetSetting(ctx, k); !errdefs.IsNotFound(err) {
			t.Fatalf("setting %q should have been rolled back: %v", k, err)
		}
	}
	// The single write connection must still be usable afterwards.
	if err := db.PutSetting(ctx, "c", "v"); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentWritersAndReaders(t *testing.T) {
	t.Parallel()
	db := openTestDB(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 16 {
		wg.Go(func() {
			for j := range 10 {
				if err := db.PutSetting(ctx, fmt.Sprintf("k%d-%d", i, j), "v"); err != nil {
					errs <- err
					return
				}
				if _, err := db.GetSetting(ctx, fmt.Sprintf("k%d-%d", i, j)); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	var n int
	if err := db.Reader().QueryRowContext(ctx, "SELECT COUNT(*) FROM settings").Scan(&n); err != nil || n != 160 {
		t.Fatalf("count = %d, %v", n, err)
	}
}

func TestMigrateRefusesNewerSchema(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "hangar.db")
	db, err := Open(t.Context(), file, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().ExecContext(t.Context(), "INSERT INTO schema_migrations VALUES (999, 'future', 0)"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	_, err = Open(t.Context(), file, Options{})
	if !errdefs.Is(err, errdefs.KindFailedPrecondition) || len(errdefs.Hints(err)) == 0 {
		t.Fatalf("err = %v, want failed precondition with hint", err)
	}
}

func TestLoadMigrationsValidation(t *testing.T) {
	t.Parallel()
	bad := fstest.MapFS{"migrations/init.sql": {Data: []byte("SELECT 1;")}}
	if _, err := loadMigrations(bad); err == nil {
		t.Fatal("expected naming error")
	}
	dup := fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte("SELECT 1;")},
		"migrations/0001_b.sql": {Data: []byte("SELECT 1;")},
	}
	if _, err := loadMigrations(dup); err == nil {
		t.Fatal("expected duplicate version error")
	}
}

func TestFailedMigrationLeavesNoTrace(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "hangar.db")
	db, err := Open(t.Context(), file, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	broken := fstest.MapFS{
		"migrations/0001_core.sql":  {Data: []byte("SELECT 1;")},
		"migrations/0500_half.sql":  {Data: []byte("CREATE TABLE half_done (x INTEGER); THIS IS NOT SQL;")},
		"migrations/0600_after.sql": {Data: []byte("CREATE TABLE after (x INTEGER);")},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := migrate(ctx, db.Writer(), broken); err == nil {
		t.Fatal("expected migration failure")
	}
	var n int
	_ = db.Writer().QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE name IN ('half_done', 'after')").Scan(&n)
	if n != 0 {
		t.Fatal("a failed migration must be rolled back atomically")
	}
}

func TestTimeHelpers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 15, 10, 0, 0, 123_000_000, time.UTC)
	if got := FromMillis(Millis(now)); !got.Equal(now) {
		t.Fatalf("round trip = %v", got)
	}
	if NullMillis(time.Time{}).Valid || !FromNullMillis(sql.NullInt64{}).IsZero() {
		t.Fatal("zero time must map to NULL and back")
	}
}
