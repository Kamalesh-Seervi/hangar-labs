package app

import (
	"context"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/agent"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops/signals"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/kube"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm/providers"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/redact"
)

// AITarget is a cluster AIOps works on: a lab (read-write with approvals)
// or an attached cluster (read-only).
type AITarget struct {
	ID      string // "lab/NAME" or "cluster/NAME", as stored with problems
	Name    string
	Lab     bool
	Policy  config.DataPolicy
	Clients *kube.Clients
}

// Target ID prefixes.
const (
	LabTargetPrefix     = "lab/"
	ClusterTargetPrefix = "cluster/"
)

// LabTarget connects to a lab.
func (a *App) LabTarget(ctx context.Context, name string) (*AITarget, error) {
	db, err := a.DB(ctx)
	if err != nil {
		return nil, err
	}
	rec, err := lab.NewStore(db).Get(ctx, name)
	if err != nil {
		return nil, err
	}
	if rec.Status == lab.StatusStopped {
		return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "lab %s is stopped", name), "start it with 'hangar resume'")
	}
	eng, err := a.Engine(ctx)
	if err != nil {
		return nil, err
	}
	kubeconfig, err := eng.Kubeconfig(ctx, rec)
	if err != nil {
		return nil, err
	}
	clients, err := kube.Connect(kube.Target{Name: name, Kubeconfig: kubeconfig})
	if err != nil {
		return nil, err
	}
	return &AITarget{ID: LabTargetPrefix + name, Name: name, Lab: true, Clients: clients}, nil
}

// AttachedTarget connects read-only to an attached cluster.
func (a *App) AttachedTarget(name string) (*AITarget, error) {
	t, ok := a.Config().Targets[name]
	if !ok {
		return nil, errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "attached cluster %q not found", name),
			"attach one with 'hangar attach NAME --context CONTEXT'")
	}
	clients, err := kube.Connect(kube.Target{Name: name, Kubeconfig: t.Kubeconfig, Context: t.Context, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return &AITarget{ID: ClusterTargetPrefix + name, Name: name, Policy: t.DataPolicy, Clients: clients}, nil
}

// TargetByID reconnects to the target a problem or approval belongs to.
func (a *App) TargetByID(ctx context.Context, id string) (*AITarget, error) {
	if name, ok := strings.CutPrefix(id, ClusterTargetPrefix); ok {
		return a.AttachedTarget(name)
	}
	return a.LabTarget(ctx, strings.TrimPrefix(id, LabTargetPrefix))
}

// AIOpsStores returns the problem and agent stores.
func (a *App) AIOpsStores(ctx context.Context) (*aiops.Problems, *agent.Store, error) {
	db, err := a.DB(ctx)
	if err != nil {
		return nil, nil, err
	}
	return aiops.NewProblems(db), agent.NewStore(db), nil
}

// Scan detects problems in a target and records them. Detection measures
// ages on the cluster's clock; the lifecycle records when hangar observed
// things, on this machine's clock.
func (a *App) Scan(ctx context.Context, t *AITarget) (*aiops.Snapshot, aiops.SyncResult, error) {
	serverNow := t.Clients.ServerTime(ctx)
	snap, err := (&aiops.Collector{Target: t.ID, Kube: t.Clients.Kube, Dynamic: t.Clients.Dynamic, Now: func() time.Time { return serverNow }}).Collect(ctx)
	if err != nil {
		return nil, aiops.SyncResult{}, err
	}
	findings := append(aiops.Detect(snap), a.signalFindings(ctx, t, snap, serverNow)...)
	ps, _, err := a.AIOpsStores(ctx)
	if err != nil {
		return nil, aiops.SyncResult{}, err
	}
	at := time.Now()
	res, err := ps.Sync(ctx, t.ID, findings, at)
	if err == nil {
		a.notify(ctx, a.problemEvents(t, res, at)...)
	}
	return snap, res, err
}

// signalBudget bounds the telemetry reads of one scan.
const signalBudget = 30 * time.Second

// signalFindings adds metric anomalies (when the target runs Prometheus)
// and error log patterns new in in-progress rollouts. They enrich a scan
// but never fail it: problems are recorded as snapshot warnings.
func (a *App) signalFindings(ctx context.Context, t *AITarget, snap *aiops.Snapshot, now time.Time) []aiops.Finding {
	ctx, cancel := context.WithTimeout(ctx, signalBudget)
	defer cancel()
	var out []aiops.Finding
	warn := func(what string, err error) {
		a.Log.Debug(what+" incomplete", "target", t.ID, "err", err)
		snap.Warnings = append(snap.Warnings, what+": "+err.Error())
	}
	if ep, ok := signals.Find(snap.Services, signals.Prometheus); ok {
		fs, err := aiops.DetectAnomalies(ctx, &signals.Client{Kube: t.Clients.Kube, Endpoint: ep}, snap, now, aiops.AnomalyConfig{})
		out = append(out, fs...)
		if err != nil {
			warn("anomaly detection", err)
		}
	}
	fs, err := aiops.DetectLogChanges(ctx, signals.KubeLogs{Kube: t.Clients.Kube}, snap)
	out = append(out, fs...)
	if err != nil {
		warn("log pattern detection", err)
	}
	return out
}

// Provider builds the named (or default) AI provider. allowNoModel permits
// a provider without a model, for listing models.
func (a *App) Provider(ctx context.Context, name string, allowNoModel bool) (llm.Provider, error) {
	n, pc, err := providers.Resolve(a.Config().AI, name)
	if err != nil {
		return nil, err
	}
	if allowNoModel && pc.Model == "" {
		pc.Model = "-"
	}
	return providers.New(ctx, n, pc, a.Secrets())
}

// NewAgent wires the agent for a target and enforces its data policy.
func (a *App) NewAgent(ctx context.Context, t *AITarget, providerName, actor string, approvals agent.Approver, maxSteps int) (*agent.Agent, error) {
	p, err := a.Provider(ctx, providerName, false)
	if err != nil {
		return nil, err
	}
	if err := llm.Allowed(t.Policy, p); err != nil {
		return nil, err
	}
	_, as, err := a.AIOpsStores(ctx)
	if err != nil {
		return nil, err
	}
	env := &agent.Env{
		Target: t.ID, Lab: t.Lab, Clients: t.Clients, Audit: as, Actor: actor,
		Redactor: &redact.Redactor{Pseudonymize: llm.Redacts(t.Policy)}, Git: a,
	}
	if t.Lab {
		env.Approvals = approvals
	}
	tools := agent.NewRegistry(t.Lab)
	a.addMCPTools(ctx, tools, t)
	return &agent.Agent{Provider: p, Tools: tools, Env: env, Budget: agent.Budget{MaxSteps: maxSteps}}, nil
}

// InvestigateOptions tune Investigate.
type InvestigateOptions struct {
	Provider string
	MaxSteps int
	OnEvent  func(agent.Event)
	// OnStart runs once the agent is ready, before the first model call.
	OnStart func(p llm.Provider)
}

// Investigate runs the AI agent on a problem, records the analysis and
// moves the problem to rca-ready (or back to open on failure).
func (a *App) Investigate(ctx context.Context, problemRef string, o InvestigateOptions) (*agent.Run, aiops.Problem, string, error) {
	ps, as, err := a.AIOpsStores(ctx)
	if err != nil {
		return nil, aiops.Problem{}, "", err
	}
	p, err := ps.Get(ctx, problemRef)
	if err != nil {
		return nil, aiops.Problem{}, "", err
	}
	t, err := a.TargetByID(ctx, p.Target)
	if err != nil {
		return nil, p, "", err
	}
	id, err := as.StartAnalysis(ctx, agent.Analysis{ProblemID: p.ID, Target: p.Target, Provider: o.Provider, Model: "-"})
	if err != nil {
		return nil, p, "", err
	}
	approver := as.Approver(id)
	if len(a.Config().Notify.Channels) > 0 {
		approver = &notifyingApprover{Approver: approver, app: a, target: t, severity: string(p.Severity)}
	}
	ag, err := a.NewAgent(ctx, t, o.Provider, "agent:"+id, approver, o.MaxSteps)
	if err != nil {
		_ = as.FinishAnalysis(ctx, id, nil, err)
		return nil, p, id, err
	}
	ag.OnEvent = o.OnEvent
	if err := as.SetAnalysisProvider(ctx, id, ag.Provider.Name(), ag.Provider.Model()); err != nil {
		a.Log.Warn("recording the analysis provider failed", "err", err)
	}
	if o.OnStart != nil {
		o.OnStart(ag.Provider)
	}
	_ = ps.SetStatus(ctx, p.ID, aiops.StatusAnalyzing)
	run, err := ag.Investigate(ctx, p)
	if ferr := as.FinishAnalysis(ctx, id, run, err); ferr != nil {
		a.Log.Warn("saving the analysis failed", "err", ferr)
	}
	next := aiops.StatusRCAReady
	if err != nil {
		next = aiops.StatusOpen
	} else if e, ok := a.rcaEvent(t, p, run); ok {
		a.notify(ctx, e)
	}
	_ = ps.SetStatus(context.WithoutCancel(ctx), p.ID, next)
	return run, p, id, err
}

// ApplyApproval approves a pending change and applies it to its lab.
func (a *App) ApplyApproval(ctx context.Context, ref, by string) (agent.Approval, string, error) {
	_, as, err := a.AIOpsStores(ctx)
	if err != nil {
		return agent.Approval{}, "", err
	}
	ap, err := as.Approval(ctx, ref)
	if err != nil {
		return ap, "", err
	}
	if ap.Status != agent.ApprovalPending {
		return ap, "", errdefs.Newf(errdefs.KindConflict, "change %s is %s, not pending", aiops.ShortID(ap.ID), ap.Status)
	}
	t, err := a.TargetByID(ctx, ap.Target)
	if err != nil {
		return ap, "", err
	}
	if !t.Lab {
		return ap, "", errdefs.New(errdefs.KindPermissionDenied, "changes are only applied to labs")
	}
	// Before deciding: if an external tool's server is unreachable, the
	// change stays pending.
	tools, err := a.changeRegistry(ctx, t, ap.Tool)
	if err != nil {
		return ap, "", err
	}
	if err := as.Decide(ctx, ap.ID, agent.ApprovalApproved, by); err != nil {
		return ap, "", err
	}
	env := &agent.Env{Target: t.ID, Lab: true, Clients: t.Clients, Audit: as, Actor: "user:" + by, Git: a}
	result, err := tools.ApplyApproved(ctx, env, ap.Tool, ap.Arguments)
	if cerr := as.Complete(ctx, ap.ID, err, result); cerr != nil {
		a.Log.Warn("recording the outcome failed", "err", cerr)
	}
	return ap, result, err
}

// DenyApproval rejects a pending change.
func (a *App) DenyApproval(ctx context.Context, ref, by string) (agent.Approval, error) {
	_, as, err := a.AIOpsStores(ctx)
	if err != nil {
		return agent.Approval{}, err
	}
	ap, err := as.Approval(ctx, ref)
	if err != nil {
		return ap, err
	}
	return ap, as.Decide(ctx, ap.ID, agent.ApprovalDenied, by)
}

// ScanLabs scans every running lab and returns the problems this pass
// opened. A lab that cannot be scanned is logged and skipped.
func (a *App) ScanLabs(ctx context.Context) ([]aiops.Problem, error) {
	db, err := a.DB(ctx)
	if err != nil {
		return nil, err
	}
	labs, err := lab.NewStore(db).List(ctx)
	if err != nil {
		return nil, err
	}
	var opened []aiops.Problem
	for i := range labs {
		l := &labs[i]
		if l.Status != lab.StatusReady && l.Status != lab.StatusDegraded {
			continue
		}
		t, err := a.LabTarget(ctx, l.Name)
		if err == nil {
			var res aiops.SyncResult
			_, res, err = a.Scan(ctx, t)
			opened = append(opened, res.Opened...)
		}
		if err != nil {
			a.Log.Debug("scanning lab failed", "lab", l.Name, "err", err)
		}
	}
	return opened, nil
}
