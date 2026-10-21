package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
)

// GetSetting returns the value stored under key, or a KindNotFound error.
func (db *DB) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := db.read.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errdefs.Newf(errdefs.KindNotFound, "setting %q not found", key)
	}
	return v, err
}

// PutSetting stores value under key, replacing any previous value.
func (db *DB) PutSetting(ctx context.Context, key, value string) error {
	_, err := db.write.ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, time.Now().UnixMilli())
	return err
}

// DeleteSetting removes key. Deleting a missing key is not an error.
func (db *DB) DeleteSetting(ctx context.Context, key string) error {
	_, err := db.write.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", key)
	return err
}

// Millis converts t to the INTEGER representation used in the schema.
func Millis(t time.Time) int64 { return t.UnixMilli() }

// NullMillis converts an optional time; the zero time becomes NULL.
func NullMillis(t time.Time) sql.NullInt64 {
	if t.IsZero() {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.UnixMilli(), Valid: true}
}

// FromMillis converts a stored timestamp back to time.Time (UTC).
func FromMillis(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

// FromNullMillis converts an optional stored timestamp; NULL becomes the zero time.
func FromNullMillis(ms sql.NullInt64) time.Time {
	if !ms.Valid {
		return time.Time{}
	}
	return FromMillis(ms.Int64)
}
