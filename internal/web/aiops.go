package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm/providers"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// problemRef is the job reference of an investigation.
const problemRef = "problem/"

func toProblemRow(p *aiops.Problem) views.ProblemRow {
	row := views.ProblemRow{
		ID: p.ID, ShortID: aiops.ShortID(p.ID), Target: p.Target, Title: p.Title, Severity: string(p.Severity),
		Status: string(p.Status), FirstSeen: p.FirstSeen, LastSeen: p.LastSeen, Findings: len(p.Findings),
	}
	for i := range p.Findings {
		if r := p.Findings[i].Rule; !slices.Contains(row.Rules, r) && len(row.Rules) < 3 {
			row.Rules = append(row.Rules, r)
		}
	}
	return row
}

func (s *Server) problemRows(ctx context.Context, o aiops.ListOptions) ([]views.ProblemRow, error) {
	ps, _, err := s.app.AIOpsStores(ctx)
	if err != nil {
		return nil, err
	}
	list, err := ps.List(ctx, o)
	if err != nil {
		return nil, err
	}
	rows := make([]views.ProblemRow, 0, len(list))
	for i := range list {
		rows = append(rows, toProblemRow(&list[i]))
	}
	return rows, nil
}

func (s *Server) problemsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	v := views.ProblemsView{Target: q.Get("target"), Status: q.Get("status"), Severity: q.Get("severity"), Query: strings.TrimSpace(q.Get("q"))}
	if q.Get("all") != "" {
		v.Status = "all"
	}
	rows, err := s.problemRows(ctx, aiops.ListOptions{Target: v.Target, Active: v.Status != "all", Limit: 300})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	needle := strings.ToLower(v.Query)
	for i := range rows {
		row := &rows[i]
		if v.Severity != "" && row.Severity != v.Severity {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(row.Title+" "+row.Target+" "+strings.Join(row.Rules, " ")+" "+row.ShortID), needle) {
			continue
		}
		v.Rows = append(v.Rows, *row)
	}
	v.Counts, v.Trend = s.severityCounts(ctx)
	v.Targets = s.scanTargets(ctx)
	s.render(w, r, http.StatusOK, views.ProblemsPage(s.page(r, "Problems", "problems"), v))
}

// severityCounts counts active problems by severity and how many opened
// in each of the last 24 hours.
func (s *Server) severityCounts(ctx context.Context) (views.SeverityCounts, []float64) {
	var c views.SeverityCounts
	trend := make([]float64, 24)
	db, err := s.app.DB(ctx)
	if err != nil {
		return c, trend
	}
	_ = db.Reader().QueryRowContext(ctx, `SELECT COALESCE(SUM(severity = 'critical'), 0), COALESCE(SUM(severity = 'warning'), 0), COALESCE(SUM(severity = 'info'), 0)
		FROM problems WHERE status IN ('open', 'analyzing', 'rca-ready')`).Scan(&c.Critical, &c.Warning, &c.Info)
	now := time.Now()
	rows, err := db.Reader().QueryContext(ctx, `SELECT first_seen FROM problems WHERE first_seen >= ?`, now.Add(-24*time.Hour).UnixMilli())
	if err != nil {
		return c, trend
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var at int64
		if rows.Scan(&at) == nil {
			h := int(now.Sub(time.UnixMilli(at)).Hours())
			if h >= 0 && h < 24 {
				trend[23-h]++
			}
		}
	}
	return c, trend
}

// scanTargets lists running labs and attached clusters.
func (s *Server) scanTargets(ctx context.Context) []views.TargetOption {
	var out []views.TargetOption
	labList := s.labs(ctx)
	for i := range labList {
		l := &labList[i]
		if l.Status == lab.StatusReady || l.Status == lab.StatusDegraded {
			out = append(out, views.TargetOption{ID: app.LabTargetPrefix + l.Name, Label: "lab " + l.Name, Lab: true})
		}
	}
	for _, n := range sortedKeys(s.app.Config().Targets) {
		out = append(out, views.TargetOption{ID: app.ClusterTargetPrefix + n, Label: n + " (attached)"})
	}
	return out
}

func (s *Server) scan(w http.ResponseWriter, r *http.Request) {
	target := r.PostFormValue("target")
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	var res aiops.SyncResult
	err := s.scans.do("scan:"+target, func() error {
		t, err := s.app.TargetByID(ctx, target)
		if err != nil {
			return err
		}
		_, res, err = s.app.Scan(ctx, t)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	msg := fmt.Sprintf("%d new, %d resolved", len(res.Opened), len(res.Resolved))
	s.done(w, r, toast{Title: "Scanned " + strings.TrimPrefix(strings.TrimPrefix(target, app.LabTargetPrefix), app.ClusterTargetPrefix), Message: msg}, "")
}

func (s *Server) problemPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ps, as, err := s.app.AIOpsStores(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := ps.Get(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	analyses, err := as.Analyses(ctx, p.ID, 10)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v := views.ProblemView{
		ID: p.ID, ShortID: aiops.ShortID(p.ID), Target: p.Target, Title: p.Title, Severity: string(p.Severity),
		Status: string(p.Status), FirstSeen: p.FirstSeen, LastSeen: p.LastSeen, Active: p.Status.Active(),
	}
	for j := range p.Findings {
		f := &p.Findings[j]
		fv := views.FindingView{Rule: f.Rule, Severity: string(f.Severity), Object: f.Object.String(), Detail: f.Detail, Evidence: f.Evidence, Since: f.Since}
		if rb := agent.Runbooks().ForRule(f.Rule); rb != nil {
			fv.Runbook = rb.Title
		}
		v.Findings = append(v.Findings, fv)
	}
	for i := range analyses {
		a := &analyses[i]
		if a.Report != nil && v.Report == nil {
			v.Report = s.reportView(ctx, as, a)
		}
		v.Analyses = append(v.Analyses, views.AnalysisRow{
			ID: a.ID, ShortID: aiops.ShortID(a.ID), Model: a.Model, Status: a.Status, Created: a.CreatedAt,
			Tokens: fmt.Sprintf("%s in / %s out", kilo(a.Usage.InputTokens), kilo(a.Usage.OutputTokens)), Error: a.Error,
		})
	}
	if name, pc, err := providers.Resolve(s.app.Config().AI, ""); err == nil {
		v.CanInvestigate, v.Provider = true, name+" ("+pc.Model+")"
	}
	if runner, err := s.app.Jobs(ctx); err == nil {
		if list, err := runner.List(ctx, jobs.ListOptions{Kind: "ai.investigate", Status: jobs.StatusRunning, Limit: 20}); err == nil {
			for i := range list {
				j := &list[i]
				if j.Ref == problemRef+p.ID {
					v.Running = j.ID
				}
			}
		}
	}
	s.render(w, r, http.StatusOK, views.ProblemPage(s.page(r, p.Title, "problems", views.Crumb{Label: "Problems", Href: "/problems"}, views.Crumb{Label: v.ShortID}), v))
}

func kilo(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	return strconv.FormatFloat(float64(n)/1000, 'f', 1, 64) + "k"
}

func (s *Server) reportView(ctx context.Context, as *agent.Store, a *agent.Analysis) *views.ReportView {
	r := a.Report
	rv := &views.ReportView{
		AnalysisID: a.ID, Model: a.Model, Created: a.CreatedAt, Confidence: r.Confidence, Summary: r.Summary,
		RootCause: r.RootCause, Impact: r.Impact, Prevention: r.Prevention,
	}
	uncited := map[string]bool{}
	if v := r.Validation; v != nil {
		rv.Uncited, rv.Downgraded = len(v.Uncited), v.Downgraded
		for _, c := range v.Uncited {
			uncited[c] = true
		}
	}
	for _, e := range r.Evidence {
		rv.Evidence = append(rv.Evidence, views.EvidenceView{Claim: e.Claim, Calls: strings.Join(e.ToolCallIDs, ", "), Cited: !uncited[e.Claim]})
	}
	for _, m := range r.Remediation {
		mv := views.RemediationView{Title: m.Title, Risk: m.Risk, Steps: m.Steps, ApprovalID: m.ApprovalID}
		if m.ApprovalID != "" {
			if ap, err := as.Approval(ctx, m.ApprovalID); err == nil {
				mv.ApprovalShort, mv.ApprovalStatus = aiops.ShortID(ap.ID), ap.Status
			}
		}
		rv.Remediation = append(rv.Remediation, mv)
	}
	return rv
}

func (s *Server) closeProblem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ps, _, err := s.app.AIOpsStores(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := ps.Get(ctx, r.PathValue("id"))
	if err == nil {
		err = ps.SetStatus(ctx, p.ID, aiops.StatusClosed)
	}
	s.audit(ctx, p.Target, "problem.close", map[string]any{"problem": r.PathValue("id")}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Problem closed", Message: "It reopens if hangar detects it again."}, "refresh")
}

// providerOptions lists AI providers for selects.
func (s *Server) providerOptions() ([]views.ProviderOption, string) {
	cfg := s.app.Config()
	def, _, _ := providers.Resolve(cfg.AI, "")
	out := make([]views.ProviderOption, 0, len(cfg.AI.Providers))
	for _, name := range sortedKeys(cfg.AI.Providers) {
		pc := cfg.AI.Providers[name]
		label := name + " · " + string(pc.Type)
		if pc.Model != "" {
			label += " · " + pc.Model
		}
		out = append(out, views.ProviderOption{Name: name, Label: label, Local: pc.Type == config.ProviderOllama})
	}
	return out, def
}

func (s *Server) investigateModal(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ps, _, err := s.app.AIOpsStores(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := ps.Get(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	opts, def := s.providerOptions()
	if len(opts) == 0 {
		s.fail(w, r, errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "no AI provider is configured"), "add one under AI providers"))
		return
	}
	s.render(w, r, http.StatusOK, views.InvestigateModal(views.InvestigateView{ProblemID: p.ID, Title: p.Title, Providers: opts, Default: def, MaxSteps: agent.DefaultBudget.MaxSteps}))
}

// investigate starts an AI investigation as a job and shows its live log.
func (s *Server) investigate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	provider := r.PostFormValue("provider")
	if _, _, err := providers.Resolve(s.app.Config().AI, provider); err != nil {
		s.fail(w, r, err)
		return
	}
	maxSteps, _ := strconv.Atoi(r.PostFormValue("maxSteps"))
	if maxSteps < 0 || maxSteps > 60 {
		s.fail(w, r, errdefs.New(errdefs.KindInvalidArgument, "maximum model calls must be between 2 and 60"))
		return
	}
	ps, _, err := s.app.AIOpsStores(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := ps.Get(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	labName, _ := strings.CutPrefix(p.Target, app.LabTargetPrefix)
	if strings.HasPrefix(p.Target, app.ClusterTargetPrefix) {
		labName = ""
	}
	s.startJob(w, r, jobs.Spec{Kind: "ai.investigate", Lab: labName, Ref: problemRef + p.ID}, func(ctx context.Context, rep *jobs.Reporter) error {
		rep.Info("problem", p.Title)
		run, _, _, err := s.app.Investigate(ctx, p.ID, app.InvestigateOptions{
			Provider: provider, MaxSteps: maxSteps,
			OnStart: func(prov llm.Provider) { rep.Infof("ai", "investigating with %s (%s)", prov.Name(), prov.Model()) },
			OnEvent: func(e agent.Event) {
				switch e.Kind {
				case "tool_call":
					rep.Info("tool", strings.TrimSpace(e.Tool+" "+compactArgs(e.Args)))
				case "tool_result":
					switch {
					case e.IsError:
						rep.Warn("tool", e.Tool+": "+firstLine(e.Text))
					case strings.HasPrefix(e.Text, "Proposed change"):
						rep.Warn("approval", "a change was proposed: review it under Approvals")
					}
				}
			},
		})
		if err != nil {
			return err
		}
		rep.Infof("report", "root cause (%s confidence): %s", run.Report.Confidence, run.Report.RootCause)
		return nil
	})
}

// postmortem downloads the latest analysis of a problem as Markdown.
func (s *Server) postmortem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ps, as, err := s.app.AIOpsStores(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := ps.Get(ctx, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	analyses, err := as.Analyses(ctx, p.ID, 10)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for i := range analyses {
		if a := &analyses[i]; a.Report != nil {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="postmortem-`+aiops.ShortID(p.ID)+`.md"`)
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(a.Report.Markdown(&p, a.Model, a.CreatedAt)))
			return
		}
	}
	s.fail(w, r, errdefs.WithHint(errdefs.New(errdefs.KindNotFound, "this problem has no AI analysis yet"), "investigate it first"))
}

func compactArgs(raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return ""
	}
	keys := sortedKeys(m)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, m[k]))
	}
	out := strings.Join(parts, " ")
	if len(out) > 160 {
		out = out[:160] + "…"
	}
	return out
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if len(line) > 200 {
		line = line[:200] + "…"
	}
	return line
}

func (s *Server) approvalsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, as, err := s.app.AIOpsStores(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	all := r.URL.Query().Get("all") != ""
	status := agent.ApprovalPending
	if all {
		status = ""
	}
	list, err := as.Approvals(ctx, status, 200)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v := views.ApprovalsView{All: all}
	for i := range list {
		a := &list[i]
		if a.Status == agent.ApprovalPending {
			v.Pending++
		}
		v.Rows = append(v.Rows, views.ApprovalView{
			ID: a.ID, ShortID: aiops.ShortID(a.ID), Target: a.Target, Tool: a.Tool, Summary: a.Summary, Diff: a.Diff, Rollback: a.Rollback,
			Status: a.Status, Created: a.CreatedAt, Result: a.Result, DecidedBy: a.DecidedBy, Pending: a.Status == agent.ApprovalPending,
		})
	}
	s.render(w, r, http.StatusOK, views.ApprovalsPage(s.page(r, "Approvals", "approvals"), v))
}

func (s *Server) approvalAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, by := r.PathValue("id"), actor()
	var err error
	var result string
	switch r.PathValue("action") {
	case "approve":
		_, result, err = s.app.ApplyApproval(ctx, id, by)
	case "deny":
		_, err = s.app.DenyApproval(ctx, id, by)
		result = "Denied"
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if isHTMX(r) {
		setToast(w, toast{Level: "ok", Title: result})
	}
	s.redirect(w, r, "/approvals")
}

func (s *Server) auditPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, as, err := s.app.AIOpsStores(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q := r.URL.Query()
	v := views.AuditView{Actor: q.Get("actor"), Tool: q.Get("tool"), Target: q.Get("target"), Outcome: q.Get("outcome"), Query: strings.TrimSpace(q.Get("q")), Limit: 500}
	entries, err := as.Audit(ctx, 2000)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	actors, tools := map[string]bool{}, map[string]bool{}
	needle := strings.ToLower(v.Query)
	for i := range entries {
		e := &entries[i]
		actors[actorGroup(e.Actor)], tools[e.Tool] = true, true
		if (v.Actor != "" && actorGroup(e.Actor) != v.Actor) || (v.Tool != "" && e.Tool != v.Tool) ||
			(v.Target != "" && e.Target != v.Target) || (v.Outcome != "" && e.Outcome != v.Outcome) {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(e.Detail+" "+string(e.Arguments)+" "+e.Tool+" "+e.Actor), needle) {
			continue
		}
		if len(v.Rows) < v.Limit {
			v.Rows = append(v.Rows, views.AuditRow{At: e.At, Actor: e.Actor, Target: e.Target, Tool: e.Tool, Outcome: e.Outcome, Detail: e.Detail, Arguments: string(e.Arguments)})
		}
	}
	v.Actors, v.Tools = sortedKeys(actors), sortedKeys(tools)
	s.render(w, r, http.StatusOK, views.AuditPage(s.page(r, "Audit log", "audit"), v))
}

// actorGroup drops the per-run suffix of actors ("agent:01J…" → "agent").
func actorGroup(a string) string {
	if g, _, ok := strings.Cut(a, ":"); ok && (g == "agent" || g == "mcp") {
		return g
	}
	return a
}

func (s *Server) apiProblems(w http.ResponseWriter, r *http.Request) {
	ps, _, err := s.app.AIOpsStores(r.Context())
	if err != nil {
		s.writeJSON(w, r, nil, err)
		return
	}
	list, err := ps.List(r.Context(), aiops.ListOptions{Target: r.URL.Query().Get("target"), Active: r.URL.Query().Get("all") == "", Limit: 200})
	if list == nil {
		list = []aiops.Problem{}
	}
	s.writeJSON(w, r, list, err)
}
