package aiops

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/idgen"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/store"
)

// Status is a problem's lifecycle state.
type Status string

// Problem states. Active problems are open, analyzing or rca-ready;
// problems resolve on their own when their findings disappear and are
// closed by the user.
const (
	StatusOpen      Status = "open"
	StatusAnalyzing Status = "analyzing"
	StatusRCAReady  Status = "rca-ready"
	StatusResolved  Status = "resolved"
	StatusClosed    Status = "closed"
)

// Active reports whether the problem is still ongoing.
func (s Status) Active() bool { return s == StatusOpen || s == StatusAnalyzing || s == StatusRCAReady }

// Problem groups the findings attributed to one workload or object.
type Problem struct {
	ID         string     `json:"id"`
	Target     string     `json:"target"`
	Key        string     `json:"key"`
	Namespace  string     `json:"namespace,omitempty"`
	Title      string     `json:"title"`
	Severity   Severity   `json:"severity"`
	Status     Status     `json:"status"`
	Findings   []Finding  `json:"findings"`
	FirstSeen  time.Time  `json:"firstSeen"`
	LastSeen   time.Time  `json:"lastSeen"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// Group is a set of findings that belong to one problem.
type Group struct {
	Key       string
	Namespace string
	Title     string
	Severity  Severity
	Findings  []Finding
}

// Correlate groups findings by the workload they are attributed to.
// Detection already attributes Service and route findings to the workload
// behind them, so a crash-looping Deployment and its endpoint-less Service
// form one problem.
func Correlate(findings []Finding) []Group {
	byKey := map[string]*Group{}
	var order []string
	for i := range findings {
		f := &findings[i]
		k := f.Workload.String()
		g, ok := byKey[k]
		if !ok {
			g = &Group{Key: k, Namespace: f.Workload.Namespace}
			byKey[k] = g
			order = append(order, k)
		}
		g.Findings = append(g.Findings, *f)
	}
	out := make([]Group, 0, len(order))
	for _, k := range order {
		g := byKey[k]
		slices.SortStableFunc(g.Findings, func(a, b Finding) int {
			if d := b.Severity.Rank() - a.Severity.Rank(); d != 0 {
				return d
			}
			return specificity(a.Rule) - specificity(b.Rule)
		})
		g.Severity = g.Findings[0].Severity
		g.Title = g.Findings[0].Title
		if n := distinctRules(g.Findings); n > 1 {
			g.Title += fmt.Sprintf(" (+%d related)", n-1)
		}
		out = append(out, *g)
	}
	slices.SortStableFunc(out, func(a, b Group) int { return b.Severity.Rank() - a.Severity.Rank() })
	return out
}

// causeOrder ranks rules from specific causes to generic symptoms, so a
// problem is titled by what is wrong ("crash-looping") rather than by its
// consequence ("no available replicas").
var causeOrder = []string{
	RuleOOMKilled, RuleImagePull, RuleContainerConfig, RuleCrashLoop, RuleUnschedulable, RulePodsRejected, RuleMountFailed, RulePVCPending,
	RuleNodeNotReady, RuleNodePressure, RuleCertNotReady, RuleRouteNotAccepted, RuleRouteUnresolved, RuleRolloutDegraded, RuleNewLogErrors,
	RuleJobFailed, RuleEvicted, RuleMemoryLeak, RuleAnomalyErrors, RuleAnomalyLatency, RuleAnomalyMemory, RuleAnomalyCPU,
	RuleAnomalyThrottled, RuleAnomalyTraffic, RuleNotReady, RuleArgoDegraded, RuleArgoOutOfSync, RuleRolloutStuck, RuleWorkloadDown, RuleNoEndpoints,
}

func specificity(rule string) int {
	if i := slices.Index(causeOrder, rule); i >= 0 {
		return i
	}
	return len(causeOrder)
}

func distinctRules(fs []Finding) int {
	seen := map[string]bool{}
	for i := range fs {
		seen[fs[i].Rule+fs[i].Object.String()] = true
	}
	return len(seen)
}

// Problem lifecycle timing.
const (
	// ResolveGrace keeps a problem open briefly after its findings vanish,
	// riding out restarts that momentarily look healthy.
	ResolveGrace = 90 * time.Second
	// ReopenWithin reopens a resolved problem that comes back soon, rather
	// than opening a duplicate.
	ReopenWithin = 15 * time.Minute
)

// SyncResult reports what a scan changed.
type SyncResult struct {
	// Opened holds new problems and resolved ones that came back.
	Opened  []Problem `json:"opened"`
	Updated []Problem `json:"updated"`
	// Escalated holds updated problems whose severity rose.
	Escalated []Problem `json:"escalated,omitempty"`
	Resolved  []Problem `json:"resolved"`
}

// Problems persists problems.
type Problems struct {
	db  *store.DB
	now func() time.Time
}

// NewProblems returns a problem store.
func NewProblems(db *store.DB) *Problems { return &Problems{db: db, now: time.Now} }

const problemColumns = `id, target, key, namespace, title, severity, status, findings, first_seen, last_seen, resolved_at, updated_at`

// Sync applies a scan's findings to a target's problems in one transaction.
func (ps *Problems) Sync(ctx context.Context, target string, findings []Finding, at time.Time) (SyncResult, error) {
	var res SyncResult
	groups := Correlate(findings)
	err := ps.db.WriteTx(ctx, func(tx *sql.Tx) error {
		existing, err := syncCandidates(ctx, tx, target, at)
		if err != nil {
			return err
		}

		seen := map[string]bool{}
		for _, g := range groups {
			seen[g.Key] = true
			var p Problem
			prev, ok := existing[g.Key]
			if ok {
				p = *prev
			}
			switch {
			case !ok:
				p = Problem{ID: idgen.NewAt(at), Target: target, Key: g.Key, Namespace: g.Namespace, Status: StatusOpen, FirstSeen: at}
				fill(&p, g, at)
				res.Opened = append(res.Opened, p)
				err = insertProblem(ctx, tx, p)
			case !p.Status.Active():
				p.Status, p.ResolvedAt = StatusOpen, nil
				fill(&p, g, at)
				res.Opened = append(res.Opened, p)
				err = updateProblem(ctx, tx, p)
			default:
				was := p.Severity
				fill(&p, g, at)
				res.Updated = append(res.Updated, p)
				if p.Severity.Rank() > was.Rank() {
					res.Escalated = append(res.Escalated, p)
				}
				err = updateProblem(ctx, tx, p)
			}
			if err != nil {
				return err
			}
		}
		for k, p := range existing {
			if seen[k] || !p.Status.Active() || at.Sub(p.LastSeen) < ResolveGrace {
				continue
			}
			resolved := at
			p.Status, p.ResolvedAt, p.UpdatedAt = StatusResolved, &resolved, at
			if err := updateProblem(ctx, tx, *p); err != nil {
				return err
			}
			res.Resolved = append(res.Resolved, *p)
		}
		return nil
	})
	return res, err
}

// syncCandidates loads the problems a scan may update: active ones, and
// ones resolved recently enough to reopen. Per key it keeps the active
// problem, else the most recently seen one.
func syncCandidates(ctx context.Context, tx *sql.Tx, target string, at time.Time) (map[string]*Problem, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+problemColumns+` FROM problems WHERE target = ? AND
		(status IN ('open', 'analyzing', 'rca-ready') OR (status = 'resolved' AND resolved_at >= ?))`,
		target, store.Millis(at.Add(-ReopenWithin)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	existing := map[string]*Problem{}
	for rows.Next() {
		p, err := scanProblem(rows)
		if err != nil {
			return nil, err
		}
		cur, ok := existing[p.Key]
		switch {
		case !ok, p.Status.Active() && !cur.Status.Active():
			existing[p.Key] = &p
		case p.Status.Active() == cur.Status.Active() && p.LastSeen.After(cur.LastSeen):
			existing[p.Key] = &p
		}
	}
	return existing, rows.Err()
}

func fill(p *Problem, g Group, at time.Time) {
	p.Title, p.Severity, p.Findings, p.LastSeen, p.UpdatedAt = g.Title, g.Severity, g.Findings, at, at
	if p.Namespace == "" {
		p.Namespace = g.Namespace
	}
}

func insertProblem(ctx context.Context, tx *sql.Tx, p Problem) error {
	findings, err := json.Marshal(p.Findings)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO problems (`+problemColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Target, p.Key, p.Namespace, p.Title, string(p.Severity), string(p.Status), string(findings),
		store.Millis(p.FirstSeen), store.Millis(p.LastSeen), nullTime(p.ResolvedAt), store.Millis(p.UpdatedAt))
	return err
}

func updateProblem(ctx context.Context, tx *sql.Tx, p Problem) error {
	findings, err := json.Marshal(p.Findings)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE problems SET title = ?, severity = ?, status = ?, findings = ?, last_seen = ?,
		resolved_at = ?, updated_at = ? WHERE id = ?`,
		p.Title, string(p.Severity), string(p.Status), string(findings), store.Millis(p.LastSeen), nullTime(p.ResolvedAt),
		store.Millis(p.UpdatedAt), p.ID)
	return err
}

func nullTime(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return store.NullMillis(*t)
}

// ListOptions filter problem listings.
type ListOptions struct {
	Target string
	// Active limits the list to open, analyzing and rca-ready problems.
	Active bool
	Limit  int
}

// List returns problems, most severe and most recent first.
func (ps *Problems) List(ctx context.Context, o ListOptions) ([]Problem, error) {
	q := `SELECT ` + problemColumns + ` FROM problems WHERE 1 = 1`
	var args []any
	if o.Target != "" {
		q += ` AND target = ?`
		args = append(args, o.Target)
	}
	if o.Active {
		q += ` AND status IN ('open', 'analyzing', 'rca-ready')`
	}
	q += ` ORDER BY CASE WHEN status IN ('open', 'analyzing', 'rca-ready') THEN 0 ELSE 1 END,
		CASE severity WHEN 'critical' THEN 0 WHEN 'warning' THEN 1 ELSE 2 END, last_seen DESC`
	if o.Limit > 0 {
		q += fmt.Sprintf(` LIMIT %d`, o.Limit)
	}
	rows, err := ps.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Problem
	for rows.Next() {
		p, err := scanProblem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ShortID is the form of a problem ID shown to users: the random tail of
// the ULID (problems from one scan share the leading timestamp part).
func ShortID(id string) string {
	if len(id) <= 8 {
		return strings.ToLower(id)
	}
	return strings.ToLower(id[len(id)-8:])
}

// Get returns a problem by full ID, or by a unique prefix or suffix (such as
// the ShortID) of at least 4 characters, case-insensitively.
func (ps *Problems) Get(ctx context.Context, id string) (Problem, error) {
	id = strings.ToUpper(strings.TrimSpace(id))
	if len(id) < 4 || strings.ContainsAny(id, `%_\`) {
		return Problem{}, errdefs.New(errdefs.KindInvalidArgument, "give at least 4 characters of the problem ID")
	}
	rows, err := ps.db.Reader().QueryContext(ctx, `SELECT `+problemColumns+` FROM problems
		WHERE id = ? OR id LIKE ? OR id LIKE ? ORDER BY id = ? DESC LIMIT 3`, id, id+"%", "%"+id, id)
	if err != nil {
		return Problem{}, err
	}
	defer rows.Close()
	var found []Problem
	for rows.Next() {
		p, err := scanProblem(rows)
		if err != nil {
			return Problem{}, err
		}
		found = append(found, p)
	}
	if err := rows.Err(); err != nil {
		return Problem{}, err
	}
	switch {
	case len(found) > 0 && found[0].ID == id, len(found) == 1:
		return found[0], nil
	case len(found) == 0:
		return Problem{}, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "problem %q not found", id), "list problems with 'hangar problems'")
	default:
		return Problem{}, errdefs.Newf(errdefs.KindInvalidArgument, "%q matches several problems; give more characters", id)
	}
}

// SetStatus moves a problem to a new state.
func (ps *Problems) SetStatus(ctx context.Context, id string, st Status) error {
	now := ps.now()
	var resolved sql.NullInt64
	if st == StatusResolved || st == StatusClosed {
		resolved = store.NullMillis(now)
	}
	res, err := ps.db.Writer().ExecContext(ctx, `UPDATE problems SET status = ?, updated_at = ?,
		resolved_at = CASE WHEN ? IS NULL THEN resolved_at ELSE ? END WHERE id = ?`,
		string(st), store.Millis(now), resolved, resolved, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errdefs.Newf(errdefs.KindNotFound, "problem %q not found", id)
	}
	return nil
}

type scanner interface{ Scan(dest ...any) error }

func scanProblem(sc scanner) (Problem, error) {
	var (
		p                          Problem
		severity, status, findings string
		first, last, updated       int64
		resolved                   sql.NullInt64
	)
	if err := sc.Scan(&p.ID, &p.Target, &p.Key, &p.Namespace, &p.Title, &severity, &status, &findings,
		&first, &last, &resolved, &updated); err != nil {
		return Problem{}, err
	}
	p.Severity, p.Status = Severity(severity), Status(status)
	if err := json.Unmarshal([]byte(findings), &p.Findings); err != nil {
		return Problem{}, fmt.Errorf("decoding findings of problem %s: %w", p.ID, err)
	}
	p.FirstSeen, p.LastSeen, p.UpdatedAt = store.FromMillis(first), store.FromMillis(last), store.FromMillis(updated)
	if resolved.Valid {
		t := store.FromMillis(resolved.Int64)
		p.ResolvedAt = &t
	}
	return p, nil
}
