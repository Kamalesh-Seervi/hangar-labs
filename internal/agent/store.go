package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/idgen"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/store"
)

// Store persists analyses, approvals and the audit log.
type Store struct {
	db  *store.DB
	now func() time.Time
}

// NewStore returns a store on db.
func NewStore(db *store.DB) *Store { return &Store{db: db, now: time.Now} }

// Analysis statuses.
const (
	AnalysisRunning   = "running"
	AnalysisSucceeded = "succeeded"
	AnalysisFailed    = "failed"
)

// Analysis is a stored AI run.
type Analysis struct {
	ID         string        `json:"id"`
	ProblemID  string        `json:"problemId,omitempty"`
	Target     string        `json:"target"`
	Question   string        `json:"question,omitempty"`
	Provider   string        `json:"provider"`
	Model      string        `json:"model"`
	Status     string        `json:"status"`
	Report     *Report       `json:"report,omitempty"`
	Answer     string        `json:"answer,omitempty"`
	Transcript []llm.Message `json:"transcript,omitempty"`
	Usage      llm.Usage     `json:"usage"`
	Error      string        `json:"error,omitempty"`
	CreatedAt  time.Time     `json:"createdAt"`
	FinishedAt *time.Time    `json:"finishedAt,omitempty"`
}

// StartAnalysis records a running analysis and returns its ID.
func (s *Store) StartAnalysis(ctx context.Context, a Analysis) (string, error) {
	now := s.now()
	a.ID = idgen.NewAt(now)
	var problem sql.NullString
	if a.ProblemID != "" {
		problem = sql.NullString{String: a.ProblemID, Valid: true}
	}
	_, err := s.db.Writer().ExecContext(ctx, `INSERT INTO analyses (id, problem_id, target, question, provider, model, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, 'running', ?)`, a.ID, problem, a.Target, a.Question, a.Provider, a.Model, store.Millis(now))
	return a.ID, err
}

// SetAnalysisProvider records which provider and model run an analysis.
func (s *Store) SetAnalysisProvider(ctx context.Context, id, provider, model string) error {
	_, err := s.db.Writer().ExecContext(ctx, `UPDATE analyses SET provider = ?, model = ? WHERE id = ?`, provider, model, id)
	return err
}

// stored is what an analysis keeps as its "report" column: the report or
// the free-form answer.
type stored struct {
	Report *Report `json:"report,omitempty"`
	Answer string  `json:"answer,omitempty"`
}

// FinishAnalysis records a run's outcome.
func (s *Store) FinishAnalysis(ctx context.Context, id string, run *Run, runErr error) error {
	status, msg := AnalysisSucceeded, ""
	if runErr != nil {
		status, msg = AnalysisFailed, runErr.Error()
	}
	var report, transcript []byte
	var usage llm.Usage
	if run != nil {
		var err error
		if report, err = json.Marshal(stored{Report: run.Report, Answer: run.Answer}); err != nil {
			return err
		}
		if transcript, err = json.Marshal(run.Transcript); err != nil {
			return err
		}
		usage = run.Usage
	}
	model := ""
	if run != nil {
		model = run.Model // the model that answered, which may differ from the one requested
	}
	_, err := s.db.Writer().ExecContext(context.WithoutCancel(ctx), `UPDATE analyses SET status = ?, report = ?, transcript = ?,
		input_tokens = ?, output_tokens = ?, error = ?, finished_at = ?, model = CASE WHEN ? = '' THEN model ELSE ? END WHERE id = ?`,
		status, nullBytes(report), nullBytes(transcript), usage.InputTokens, usage.OutputTokens, msg, store.Millis(s.now()), model, model, id)
	return err
}

func nullBytes(b []byte) sql.NullString {
	if b == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: string(b), Valid: true}
}

const analysisColumns = `id, COALESCE(problem_id, ''), target, question, provider, model, status, report, transcript,
	input_tokens, output_tokens, error, created_at, finished_at`

// Analysis returns one analysis with its transcript.
func (s *Store) Analysis(ctx context.Context, id string) (Analysis, error) {
	row := s.db.Reader().QueryRowContext(ctx, `SELECT `+analysisColumns+` FROM analyses WHERE id = ?`, strings.ToUpper(id))
	a, err := scanAnalysis(row, true)
	if errors.Is(err, sql.ErrNoRows) {
		return Analysis{}, errdefs.Newf(errdefs.KindNotFound, "analysis %q not found", id)
	}
	return a, err
}

// Analyses lists a problem's analyses (or free-form questions when
// problemID is empty), newest first, without transcripts.
func (s *Store) Analyses(ctx context.Context, problemID string, limit int) ([]Analysis, error) {
	q := `SELECT ` + analysisColumns + ` FROM analyses WHERE problem_id IS ? ORDER BY created_at DESC LIMIT ?`
	var arg any
	if problemID != "" {
		q = strings.Replace(q, "problem_id IS ?", "problem_id = ?", 1)
		arg = problemID
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Reader().QueryContext(ctx, q, arg, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Analysis
	for rows.Next() {
		a, err := scanAnalysis(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type rowScanner interface{ Scan(dest ...any) error }

func scanAnalysis(sc rowScanner, withTranscript bool) (Analysis, error) {
	var (
		a                  Analysis
		report, transcript sql.NullString
		created            int64
		finished           sql.NullInt64
	)
	if err := sc.Scan(&a.ID, &a.ProblemID, &a.Target, &a.Question, &a.Provider, &a.Model, &a.Status, &report, &transcript,
		&a.Usage.InputTokens, &a.Usage.OutputTokens, &a.Error, &created, &finished); err != nil {
		return Analysis{}, err
	}
	if report.Valid {
		var st stored
		if err := json.Unmarshal([]byte(report.String), &st); err == nil {
			a.Report, a.Answer = st.Report, st.Answer
		}
	}
	if withTranscript && transcript.Valid {
		_ = json.Unmarshal([]byte(transcript.String), &a.Transcript)
	}
	a.CreatedAt = store.FromMillis(created)
	if finished.Valid {
		t := store.FromMillis(finished.Int64)
		a.FinishedAt = &t
	}
	return a, nil
}

// Approval statuses.
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalDenied   = "denied"
	ApprovalApplied  = "applied"
	ApprovalFailed   = "failed"
	ApprovalExpired  = "expired"
)

// ApprovalTTL is how long a proposal can be approved: the cluster changes,
// and a day-old plan should be made again rather than applied blindly.
const ApprovalTTL = 24 * time.Hour

// Approval is a proposed change.
type Approval struct {
	ID         string          `json:"id"`
	AnalysisID string          `json:"analysisId,omitempty"`
	Target     string          `json:"target"`
	Tool       string          `json:"tool"`
	Arguments  json.RawMessage `json:"arguments"`
	Proposal
	Status    string     `json:"status"`
	Result    string     `json:"result,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	DecidedAt *time.Time `json:"decidedAt,omitempty"`
	DecidedBy string     `json:"decidedBy,omitempty"`
}

// Approver returns an Approver linking proposals to an analysis.
func (s *Store) Approver(analysisID string) Approver { return &approver{s: s, analysis: analysisID} }

type approver struct {
	s        *Store
	analysis string
}

func (a *approver) Propose(ctx context.Context, target, tool string, args json.RawMessage, p Proposal) (string, error) {
	now := a.s.now()
	id := idgen.NewAt(now)
	var analysis sql.NullString
	if a.analysis != "" {
		analysis = sql.NullString{String: a.analysis, Valid: true}
	}
	_, err := a.s.db.Writer().ExecContext(ctx, `INSERT INTO approvals (id, analysis_id, target, tool, arguments, summary, diff, rollback, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`, id, analysis, target, tool, string(args), p.Summary, p.Diff, p.Rollback, store.Millis(now))
	return id, err
}

const approvalColumns = `id, COALESCE(analysis_id, ''), target, tool, arguments, summary, diff, rollback, status, result, created_at, decided_at, decided_by`

// Approvals lists proposals, pending first then newest; status filters when set.
func (s *Store) Approvals(ctx context.Context, status string, limit int) ([]Approval, error) {
	if err := s.expire(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT ` + approvalColumns + ` FROM approvals`
	var args []any
	if status != "" {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY status = 'pending' DESC, created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Approval returns a proposal by ID or by a unique suffix (as shown by
// the CLI).
func (s *Store) Approval(ctx context.Context, id string) (Approval, error) {
	if err := s.expire(ctx); err != nil {
		return Approval{}, err
	}
	id = strings.ToUpper(strings.TrimSpace(id))
	if len(id) < 4 || strings.ContainsAny(id, `%_\`) {
		return Approval{}, errdefs.New(errdefs.KindInvalidArgument, "give at least 4 characters of the approval ID")
	}
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT `+approvalColumns+` FROM approvals WHERE id = ? OR id LIKE ? LIMIT 2`, id, "%"+id)
	if err != nil {
		return Approval{}, err
	}
	defer rows.Close()
	var found []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return Approval{}, err
		}
		found = append(found, a)
	}
	switch len(found) {
	case 1:
		return found[0], rows.Err()
	case 0:
		return Approval{}, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "approval %q not found", id), "list them with 'hangar approvals'")
	default:
		return Approval{}, errdefs.Newf(errdefs.KindInvalidArgument, "%q matches several approvals; give more characters", id)
	}
}

// Decide moves a pending proposal to approved or denied. It fails if the
// proposal is no longer pending, so two people cannot both apply it.
func (s *Store) Decide(ctx context.Context, id, status, by string) error {
	res, err := s.db.Writer().ExecContext(ctx, `UPDATE approvals SET status = ?, decided_at = ?, decided_by = ? WHERE id = ? AND status = 'pending'`,
		status, store.Millis(s.now()), by, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errdefs.Newf(errdefs.KindConflict, "approval %s is no longer pending", id)
	}
	return nil
}

// Complete records the outcome of applying an approved change.
func (s *Store) Complete(ctx context.Context, id string, applyErr error, result string) error {
	status := ApprovalApplied
	if applyErr != nil {
		status, result = ApprovalFailed, applyErr.Error()
	}
	_, err := s.db.Writer().ExecContext(context.WithoutCancel(ctx), `UPDATE approvals SET status = ?, result = ? WHERE id = ?`, status, result, id)
	return err
}

func (s *Store) expire(ctx context.Context) error {
	_, err := s.db.Writer().ExecContext(ctx, `UPDATE approvals SET status = 'expired' WHERE status = 'pending' AND created_at < ?`,
		store.Millis(s.now().Add(-ApprovalTTL)))
	return err
}

func scanApproval(sc rowScanner) (Approval, error) {
	var (
		a       Approval
		args    string
		created int64
		decided sql.NullInt64
	)
	if err := sc.Scan(&a.ID, &a.AnalysisID, &a.Target, &a.Tool, &args, &a.Summary, &a.Diff, &a.Rollback, &a.Status, &a.Result,
		&created, &decided, &a.DecidedBy); err != nil {
		return Approval{}, err
	}
	a.Arguments = json.RawMessage(args)
	a.CreatedAt = store.FromMillis(created)
	if decided.Valid {
		t := store.FromMillis(decided.Int64)
		a.DecidedAt = &t
	}
	return a, nil
}

// AuditEntry is one audited action.
type AuditEntry struct {
	At        time.Time       `json:"at"`
	Actor     string          `json:"actor"`
	Target    string          `json:"target"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Outcome   string          `json:"outcome"`
	Detail    string          `json:"detail,omitempty"`
}

// Record implements Auditor. Auditing never fails the audited action.
func (s *Store) Record(ctx context.Context, actor, target, tool string, args json.RawMessage, outcome, detail string) {
	_, _ = s.db.Writer().ExecContext(ctx, `INSERT INTO audit (at, actor, target, tool, arguments, outcome, detail) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		store.Millis(s.now()), actor, target, tool, string(args), outcome, detail)
}

// Audit returns recent audit entries, newest first.
func (s *Store) Audit(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT at, actor, target, tool, arguments, outcome, detail FROM audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var (
			e    AuditEntry
			at   int64
			args string
		)
		if err := rows.Scan(&at, &e.Actor, &e.Target, &e.Tool, &args, &e.Outcome, &e.Detail); err != nil {
			return nil, err
		}
		e.At, e.Arguments = store.FromMillis(at), json.RawMessage(args)
		out = append(out, e)
	}
	return out, rows.Err()
}
