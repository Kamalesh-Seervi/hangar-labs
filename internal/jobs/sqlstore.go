package jobs

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/store"
)

// Store persists jobs and their events.
type Store interface {
	Create(ctx context.Context, j Job) error
	Update(ctx context.Context, j Job) error
	// Finish records the final job state and its terminal event atomically, so
	// a reader that observes a terminal status is guaranteed to find the event.
	Finish(ctx context.Context, j Job, terminal Event) error
	AppendEvent(ctx context.Context, e Event) error
	SetProgress(ctx context.Context, id string, fraction float64) error
	Get(ctx context.Context, id string) (Job, error)
	List(ctx context.Context, o ListOptions) ([]Job, error)
	// Events returns events with Seq > afterSeq in order; limit <= 0 means all.
	Events(ctx context.Context, id string, afterSeq int64, limit int) ([]Event, error)
	// ActiveOwners returns owners of pending or running jobs.
	ActiveOwners(ctx context.Context) ([]string, error)
	// MarkInterrupted finalizes the active jobs of a dead owner.
	MarkInterrupted(ctx context.Context, owner string, at time.Time, reason string) (int64, error)
	// PruneFinished deletes terminal jobs (and their events) finished before t.
	PruneFinished(ctx context.Context, before time.Time) (int64, error)
}

// SQLStore implements Store on the hangar state database.
type SQLStore struct{ db *store.DB }

// NewSQLStore returns a Store backed by db.
func NewSQLStore(db *store.DB) *SQLStore { return &SQLStore{db: db} }

const jobColumns = "id, kind, lab, owner, status, error, progress, created_at, started_at, finished_at, ref"

// Create implements Store.
func (s *SQLStore) Create(ctx context.Context, j Job) error {
	_, err := s.db.Writer().ExecContext(ctx,
		"INSERT INTO jobs ("+jobColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		j.ID, j.Kind, j.Lab, j.Owner, string(j.Status), j.Error, j.Progress,
		store.Millis(j.CreatedAt), store.NullMillis(j.StartedAt), store.NullMillis(j.FinishedAt), j.Ref)
	return err
}

// Update implements Store.
func (s *SQLStore) Update(ctx context.Context, j Job) error {
	return updateJob(ctx, s.db.Writer(), j)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func updateJob(ctx context.Context, x execer, j Job) error {
	res, err := x.ExecContext(ctx,
		"UPDATE jobs SET status = ?, error = ?, progress = ?, started_at = ?, finished_at = ? WHERE id = ?",
		string(j.Status), j.Error, j.Progress, store.NullMillis(j.StartedAt), store.NullMillis(j.FinishedAt), j.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errdefs.Newf(errdefs.KindNotFound, "job %s not found", j.ID)
	}
	return nil
}

func insertEvent(ctx context.Context, x execer, e Event) error {
	var progress sql.NullFloat64
	if e.Progress != nil {
		progress = sql.NullFloat64{Float64: *e.Progress, Valid: true}
	}
	_, err := x.ExecContext(ctx,
		"INSERT INTO job_events (job_id, seq, at, level, step, message, progress, status) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		e.JobID, e.Seq, store.Millis(e.At), string(e.Level), e.Step, e.Message, progress, string(e.Status))
	return err
}

// Finish implements Store.
func (s *SQLStore) Finish(ctx context.Context, j Job, terminal Event) error {
	return s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := updateJob(ctx, tx, j); err != nil {
			return err
		}
		return insertEvent(ctx, tx, terminal)
	})
}

// AppendEvent implements Store.
func (s *SQLStore) AppendEvent(ctx context.Context, e Event) error {
	return insertEvent(ctx, s.db.Writer(), e)
}

// SetProgress implements Store.
func (s *SQLStore) SetProgress(ctx context.Context, id string, fraction float64) error {
	_, err := s.db.Writer().ExecContext(ctx, "UPDATE jobs SET progress = ? WHERE id = ?", fraction, id)
	return err
}

type scanner interface{ Scan(dest ...any) error }

func scanJob(sc scanner) (Job, error) {
	var (
		j                 Job
		status            string
		created           int64
		started, finished sql.NullInt64
	)
	if err := sc.Scan(&j.ID, &j.Kind, &j.Lab, &j.Owner, &status, &j.Error, &j.Progress, &created, &started, &finished, &j.Ref); err != nil {
		return Job{}, err
	}
	j.Status = Status(status)
	j.CreatedAt = store.FromMillis(created)
	j.StartedAt = store.FromNullMillis(started)
	j.FinishedAt = store.FromNullMillis(finished)
	return j, nil
}

// Get implements Store.
func (s *SQLStore) Get(ctx context.Context, id string) (Job, error) {
	j, err := scanJob(s.db.Reader().QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, errdefs.Newf(errdefs.KindNotFound, "job %s not found", id)
	}
	return j, err
}

// List implements Store. Results are newest first.
func (s *SQLStore) List(ctx context.Context, o ListOptions) ([]Job, error) {
	if o.Limit <= 0 {
		o.Limit = 50
	}
	rows, err := s.db.Reader().QueryContext(ctx,
		"SELECT "+jobColumns+` FROM jobs
		 WHERE (?1 = '' OR lab = ?1) AND (?2 = '' OR kind = ?2) AND (?3 = '' OR status = ?3)
		 ORDER BY created_at DESC, id DESC LIMIT ?4`,
		o.Lab, o.Kind, string(o.Status), o.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// Events implements Store.
func (s *SQLStore) Events(ctx context.Context, id string, afterSeq int64, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = -1 // SQLite: no limit
	}
	rows, err := s.db.Reader().QueryContext(ctx,
		`SELECT job_id, seq, at, level, step, message, progress, status FROM job_events
		 WHERE job_id = ? AND seq > ? ORDER BY seq LIMIT ?`, id, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var (
			e             Event
			at            int64
			level, status string
			progress      sql.NullFloat64
		)
		if err := rows.Scan(&e.JobID, &e.Seq, &at, &level, &e.Step, &e.Message, &progress, &status); err != nil {
			return nil, err
		}
		e.At = store.FromMillis(at)
		e.Level = Level(level)
		e.Status = Status(status)
		if progress.Valid {
			p := progress.Float64
			e.Progress = &p
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ActiveOwners implements Store.
func (s *SQLStore) ActiveOwners(ctx context.Context) ([]string, error) {
	rows, err := s.db.Reader().QueryContext(ctx,
		"SELECT DISTINCT owner FROM jobs WHERE status IN ('pending', 'running') ORDER BY owner")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var owners []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return nil, err
		}
		owners = append(owners, o)
	}
	return owners, rows.Err()
}

// MarkInterrupted implements Store.
func (s *SQLStore) MarkInterrupted(ctx context.Context, owner string, at time.Time, reason string) (int64, error) {
	res, err := s.db.Writer().ExecContext(ctx,
		`UPDATE jobs SET status = 'interrupted', error = ?, finished_at = ?
		 WHERE owner = ? AND status IN ('pending', 'running')`, reason, store.Millis(at), owner)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PruneFinished implements Store.
func (s *SQLStore) PruneFinished(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.Writer().ExecContext(ctx,
		`DELETE FROM jobs WHERE status IN ('succeeded', 'failed', 'canceled', 'interrupted')
		 AND finished_at IS NOT NULL AND finished_at < ?`, store.Millis(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
