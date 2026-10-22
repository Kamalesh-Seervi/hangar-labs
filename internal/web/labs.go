package web

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/engine"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// labCards summarizes labs from their records (no cluster calls, so the
// list stays fast with stopped or missing clusters).
func (s *Server) labCards(ctx context.Context, labs []lab.Record, current string) []views.LabCard {
	st, err := s.labStore(ctx)
	if err != nil {
		return nil
	}
	eng, _ := s.app.Engine(ctx)
	problems := s.activeProblemsByTarget(ctx)
	cards := make([]views.LabCard, 0, len(labs))
	for i := range labs {
		l := &labs[i]
		mods, _ := st.Modules(ctx, l.Name)
		c := views.LabCard{
			Name: l.Name, Status: string(l.Status), Provider: l.Provider, Profiles: l.Spec.Spec.Profiles,
			Gateway: engine.URL("*", l.Spec.Spec.Domain, l.HTTPSPort), Message: l.Message, Created: l.CreatedAt,
			Problems: problems[app.LabTargetPrefix+l.Name], Current: l.Name == current,
		}
		for _, m := range mods {
			c.Modules++
			if m.Status != lab.ModuleInstalled {
				c.Failed++
			}
		}
		if eng != nil {
			c.Endpoints = len(eng.Endpoints(*l, mods))
		}
		cards = append(cards, c)
	}
	return cards
}

func (s *Server) activeProblemsByTarget(ctx context.Context) map[string]int {
	out := map[string]int{}
	db, err := s.app.DB(ctx)
	if err != nil {
		return out
	}
	rows, err := db.Reader().QueryContext(ctx, `SELECT target, COUNT(*) FROM problems WHERE status IN ('open', 'analyzing', 'rca-ready') GROUP BY target`)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var t string
		var n int
		if rows.Scan(&t, &n) == nil {
			out[t] = n
		}
	}
	return out
}

func (s *Server) labsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	labs := s.labs(ctx)
	cards := s.labCards(ctx, labs, s.currentLabName(r, labs))
	s.render(w, r, http.StatusOK, views.LabsPage(s.page(r, "Labs", "labs"), cards))
}

var labTabIDs = []string{"overview", "endpoints", "modules", "topology", "blueprint", "problems", "jobs", "settings"}

func (s *Server) labPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name, tab := r.PathValue("name"), r.PathValue("tab")
	if tab == "" {
		tab = "overview"
	}
	if !slices.Contains(labTabIDs, tab) {
		s.fail(w, r, errdefs.Newf(errdefs.KindNotFound, "no lab section %q", tab))
		return
	}
	st, engineErr, err := s.labStatus(ctx, name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	l := st.Lab
	v := views.LabView{
		Name: l.Name, Status: string(l.Status), Message: l.Message, Provider: l.Provider, Cluster: l.ClusterName,
		Gateway: engine.URL("*", l.Spec.Spec.Domain, l.HTTPSPort), Kubeconfig: l.Kubeconfig, BlueprintPath: l.BlueprintPath,
		Domain: l.Spec.Spec.Domain, Tab: tab, Stopped: l.Status == lab.StatusStopped || st.Cluster.Stopped(),
		ClusterMissing: st.ClusterMissing, ClockWarning: st.ClockWarning, Missing: st.Missing, Profiles: l.Spec.Spec.Profiles,
		Created: l.CreatedAt,
	}
	if engineErr != nil {
		v.EngineError, v.EngineHints = engineErr.Error(), errdefs.Hints(engineErr)
	}
	for _, n := range st.Cluster.Nodes {
		v.Nodes = append(v.Nodes, views.NodeView{Name: strings.TrimPrefix(n.Name, l.ClusterName+"-"), Role: n.Role, State: string(n.State)})
	}
	for _, e := range st.Endpoints {
		v.Endpoints = append(v.Endpoints, views.EndpointView{
			ID: e.Module + "-" + e.Name, Module: e.Module, Name: e.Name, Title: e.Title, URL: e.URL, HasCredentials: e.HasCredentials, Ready: e.Ready,
		})
	}
	cat, _ := s.app.Catalog()
	status := map[string]string{}
	for _, m := range st.Modules {
		row := views.ModuleRow{Name: m.Module, Status: string(m.Status), Version: m.Version, Updated: m.UpdatedAt, Message: m.Message}
		if cat != nil {
			if mod, err := cat.Module(m.Module); err == nil {
				row.Title, row.Category = mod.Metadata.Title, mod.Metadata.Category
			}
		}
		v.Modules = append(v.Modules, row)
		status[m.Module] = string(m.Status)
		if m.Status == lab.ModuleInstalled {
			v.Installed++
		} else {
			v.Failed++
		}
	}
	if est, err := s.app.EstimateBlueprint(&l.Spec); err == nil {
		v.CPUMillis, v.MemoryBytes = est.CPUMillis, est.MemoryBytes
		if cat != nil {
			v.Graph = moduleGraph(cat, est.Modules, status)
		}
	}
	if info, err := s.app.EngineInfo(ctx); err == nil {
		v.EngineCPUs, v.EngineMemory = info.CPUs, info.MemoryBytes
	}
	if rows, err := s.problemRows(ctx, aiops.ListOptions{Target: app.LabTargetPrefix + name, Active: true, Limit: 50}); err == nil {
		v.Problems = rows
	}
	if tab == "jobs" {
		v.Jobs = s.jobRows(ctx, jobs.ListOptions{Lab: name, Limit: 50})
	}
	if tab == "blueprint" && l.BlueprintPath != "" {
		v.Editor = s.blueprintEditor(name, l.BlueprintPath)
	}
	title := name
	if tab != "overview" {
		title += " · " + tab
	}
	s.render(w, r, http.StatusOK, views.LabPage(s.page(r, title, "labs", views.Crumb{Label: "Labs", Href: "/labs"}, views.Crumb{Label: name}), v))
}

// labStatus reads a lab's state from the engine. When the container engine
// is unavailable it falls back to what hangar recorded, so the lab's pages
// still work; engineErr then says why the live state is missing.
func (s *Server) labStatus(ctx context.Context, name string) (st engine.LabStatus, engineErr, err error) {
	eng, err := s.app.Engine(ctx)
	if err == nil {
		st, err = eng.Status(ctx, name)
		if err == nil || errdefs.IsNotFound(err) {
			return st, nil, err
		}
	}
	engineErr = err
	store, err := s.labStore(ctx)
	if err != nil {
		return st, nil, err
	}
	rec, err := store.Get(ctx, name)
	if err != nil {
		return st, nil, err
	}
	mods, err := store.Modules(ctx, name)
	if err != nil {
		return st, nil, err
	}
	st = engine.LabStatus{Lab: rec}
	for _, n := range sortedKeys(mods) {
		st.Modules = append(st.Modules, mods[n])
	}
	return st, engineErr, nil
}

// moduleGraph builds the dependency graph of a lab's modules.
func moduleGraph(cat *module.Catalog, names []string, status map[string]string) []views.DAGNode {
	out := make([]views.DAGNode, 0, len(names))
	for _, n := range names {
		m, err := cat.Module(n)
		if err != nil {
			continue
		}
		st := "pending"
		switch status[n] {
		case string(lab.ModuleInstalled):
			st = "ok"
		case "":
		default:
			st = "bad"
		}
		out = append(out, views.DAGNode{ID: n, Label: m.Metadata.Title, Sub: n + " " + m.Version(), Status: st, Deps: m.Spec.DependsOn})
	}
	return out
}

func (s *Server) blueprintEditor(labName, path string) *views.EditorView {
	e := &views.EditorView{
		ID: "bp", Path: path,
		Validate:   "/labs/" + labName + "/blueprint/validate",
		Save:       "/labs/" + labName + "/blueprint",
		Plan:       "/labs/" + labName + "/plan",
		BackupURL:  "/labs/" + labName + "/blueprint/backups/",
		RestoreURL: "/labs/" + labName + "/blueprint/restore",
		Note:       "Save validates the blueprint against hangar's schema and catalog. Apply then converges the lab.",
	}
	data, hash, err := s.app.BlueprintFile(path)
	if err != nil {
		e.Content, e.Note = "", err.Error()
		return e
	}
	e.Content, e.Hash = string(data), hash
	if backups, err := s.app.BlueprintBackups(labName); err == nil {
		for _, b := range backups {
			e.Backups = append(e.Backups, views.BackupRow{Name: b.Name, Size: b.Size, Saved: b.SavedAt})
		}
	}
	return e
}

// labAction starts up, down or resume as a background job and sends the
// browser to the job's live log.
func (s *Server) labAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name, action := r.PathValue("name"), r.PathValue("action")
	st, err := s.labStore(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rec, err := st.Get(ctx, name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	eng, err := s.app.Engine(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var fn jobs.Func
	switch action {
	case "up":
		if rec.BlueprintPath == "" {
			s.fail(w, r, errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "this lab has no recorded blueprint file"), "run 'hangar up' from the lab's directory once"))
			return
		}
		bp, err := blueprint.Load(rec.BlueprintPath)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		force := r.FormValue("force") == "true"
		fn = func(ctx context.Context, rep *jobs.Reporter) error {
			_, err := eng.Up(ctx, &bp, engine.UpOptions{BlueprintPath: rec.BlueprintPath, Force: force}, rep)
			return err
		}
	case "down":
		fn = func(ctx context.Context, rep *jobs.Reporter) error { return eng.Stop(ctx, name, rep) }
	case "resume":
		fn = func(ctx context.Context, rep *jobs.Reporter) error { return eng.Resume(ctx, name, rep) }
	default:
		s.fail(w, r, errdefs.Newf(errdefs.KindNotFound, "unknown action %q", action))
		return
	}
	s.startJob(w, r, jobs.Spec{Kind: "lab." + action, Lab: name}, fn)
}

// startJob runs fn as a job and sends the browser to its live log.
func (s *Server) startJob(w http.ResponseWriter, r *http.Request, spec jobs.Spec, fn jobs.Func) {
	runner, err := s.app.Jobs(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	job, err := runner.Start(r.Context(), spec, fn)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.audit(r.Context(), labTarget(spec.Lab), spec.Kind, map[string]any{"job": job.ID, "ref": spec.Ref}, nil)
	s.redirect(w, r, "/jobs/"+job.ID)
}

// labTarget is the audit target of a lab ("" stays "").
func labTarget(name string) string {
	if name == "" {
		return ""
	}
	return app.LabTargetPrefix + name
}

// planLab previews `hangar up`: from the editor's unsaved content when
// posted, else from the blueprint file.
func (s *Server) planLab(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.PathValue("name")
	v := views.PlanView{Lab: name}
	render := func() {
		w.Header().Set("Cache-Control", "no-store")
		s.render(w, r, http.StatusOK, views.PlanModal(v))
	}
	st, err := s.labStore(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rec, err := st.Get(ctx, name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var bp blueprint.Lab
	switch content := r.PostFormValue("content"); {
	case content != "":
		bp, _, err = s.app.ParseBlueprint([]byte(content))
	case rec.BlueprintPath != "":
		bp, err = blueprint.Load(rec.BlueprintPath)
	default:
		bp, err = rec.Spec, nil
	}
	if err == nil && bp.Metadata.Name != name {
		err = errdefs.Newf(errdefs.KindInvalidArgument, "the blueprint describes lab %q, not %q", bp.Metadata.Name, name)
	}
	if err != nil {
		v.Error, v.Hints = err.Error(), errdefs.Hints(err)
		render()
		return
	}
	eng, err := s.app.Engine(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	plan, err := eng.Plan(pctx, &bp)
	if err != nil {
		v.Error, v.Hints = err.Error(), errdefs.Hints(err)
		render()
		return
	}
	v.Changes, v.Warnings = plan.HasChanges(), plan.Warnings
	v.CPU, v.Memory = views.CPU(plan.CPUMillis), views.Bytes(plan.MemoryBytes)
	for _, a := range plan.Actions {
		v.Actions = append(v.Actions, views.PlanAction{Kind: string(a.Kind), Target: a.Target, Reason: a.Reason})
	}
	for _, name := range sortedKeys(plan.Skipped) {
		v.Actions = append(v.Actions, views.PlanAction{Kind: "skip", Target: name, Reason: plan.Skipped[name]})
	}
	v.Summary = engine.PlanSummary(plan)
	render()
}

// destroyConfirm asks to type the lab name.
func (s *Server) destroyConfirm(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.render(w, r, http.StatusOK, views.TypedConfirm(views.Confirm{
		Title: "Destroy lab " + name, Expect: name, Action: "/labs/" + name + "/destroy", Button: "Destroy lab",
		Text: "The cluster and everything in it are deleted. The blueprint file and the image caches are kept, so you can create the lab again.",
	}))
}

func (s *Server) destroyLab(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if r.PostFormValue("confirm") != name {
		s.fail(w, r, errdefs.Newf(errdefs.KindInvalidArgument, "type %q to confirm", name))
		return
	}
	eng, err := s.app.Engine(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.startJob(w, r, jobs.Spec{Kind: "lab.destroy", Lab: name}, func(ctx context.Context, rep *jobs.Reporter) error {
		return eng.Destroy(ctx, name, rep)
	})
}

func (s *Server) creds(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.PathValue("name")
	eng, err := s.app.Engine(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	st, err := eng.Status(ctx, name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ep, err := engine.FindEndpoint(st.Endpoints, r.PathValue("module")+"/"+r.PathValue("endpoint"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	user, pass, err := eng.Credentials(ctx, name, ep)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, http.StatusOK, views.Creds(user, pass))
}

// recordedBlueprint returns a lab's blueprint path.
func (s *Server) recordedBlueprint(ctx context.Context, name string) (string, error) {
	st, err := s.labStore(ctx)
	if err != nil {
		return "", err
	}
	rec, err := st.Get(ctx, name)
	if err != nil {
		return "", err
	}
	if rec.BlueprintPath == "" {
		return "", errdefs.WithHint(errdefs.New(errdefs.KindFailedPrecondition, "this lab has no recorded blueprint file"), "run 'hangar up' from the lab's directory once")
	}
	return rec.BlueprintPath, nil
}

func (s *Server) validateBlueprint(w http.ResponseWriter, r *http.Request) {
	content := r.PostFormValue("content")
	lab, est, err := s.app.ParseBlueprint([]byte(content))
	v := views.ValidationView{OK: err == nil}
	if err != nil {
		v.Message, v.Errors = "the blueprint cannot be applied", validationErrors(content, err)
	} else {
		v.Summary = fmt.Sprintf("lab %s: %d modules, %s CPUs and %s requested", lab.Metadata.Name, len(est.Modules), views.CPU(est.CPUMillis), views.Bytes(est.MemoryBytes))
	}
	s.render(w, r, http.StatusOK, views.Validation(v))
}

func (s *Server) saveBlueprint(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.PathValue("name")
	path, err := s.recordedBlueprint(ctx, name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	saved, err := s.app.SaveBlueprintFile(path, []byte(r.PostFormValue("content")), r.PostFormValue("hash"))
	if err == nil && saved.Metadata.Name != name {
		err = errdefs.Newf(errdefs.KindInvalidArgument, "the blueprint describes lab %q; renaming a lab is not supported", saved.Metadata.Name)
	}
	s.audit(ctx, app.LabTargetPrefix+name, "blueprint.save", map[string]any{"path": path}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Blueprint saved", Message: "Apply converges the lab to it."}, "refresh")
}

func (s *Server) blueprintBackup(w http.ResponseWriter, r *http.Request) {
	data, err := s.app.BlueprintBackup(r.PathValue("name"), r.PathValue("backup"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, views.FileDrawer(r.PathValue("backup"), string(data)))
}

func (s *Server) restoreBlueprint(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.PathValue("name")
	path, err := s.recordedBlueprint(ctx, name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data, err := s.app.BlueprintBackup(name, r.PostFormValue("backup"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	_, hash, err := s.app.BlueprintFile(path)
	if err == nil {
		_, err = s.app.SaveBlueprintFile(path, data, hash)
	}
	s.audit(ctx, app.LabTargetPrefix+name, "blueprint.restore", map[string]any{"backup": r.PostFormValue("backup")}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Blueprint restored"}, "refresh")
}

/* ---------- New lab wizard ---------- */

func (s *Server) wizard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v := s.wizardView(ctx, wizardInput{Workers: blueprint.DefaultWorkers, Profiles: []string{"gitops", "observability"}})
	s.render(w, r, http.StatusOK, views.WizardPage(s.page(r, "New lab", "labs", views.Crumb{Label: "Labs", Href: "/labs"}, views.Crumb{Label: "New lab"}), v))
}

type wizardInput struct {
	Name, Description, Provider, Domain, Dir    string
	Workers, ControlPlanes, HTTPPort, HTTPSPort int
	Profiles, Modules                           []string
	Git, GitURL                                 string
	GitRepos                                    []string
}

func readWizard(r *http.Request) wizardInput {
	_ = r.ParseForm()
	atoi := func(k string) int {
		n, _ := strconv.Atoi(strings.TrimSpace(r.PostFormValue(k)))
		return n
	}
	return wizardInput{
		Name: strings.TrimSpace(r.PostFormValue("name")), Description: r.PostFormValue("description"), Provider: r.PostFormValue("provider"),
		Domain: strings.TrimSpace(r.PostFormValue("domain")), Dir: strings.TrimSpace(r.PostFormValue("dir")),
		Workers: atoi("workers"), ControlPlanes: atoi("controlPlanes"), HTTPPort: atoi("httpPort"), HTTPSPort: atoi("httpsPort"),
		Profiles: r.PostForm["profiles"], Modules: r.PostForm["modules"],
		Git: r.PostFormValue("git"), GitURL: strings.TrimSpace(r.PostFormValue("gitURL")),
		GitRepos: strings.FieldsFunc(r.PostFormValue("gitRepos"), func(c rune) bool { return c == '\n' || c == '\r' || c == ',' || c == ' ' || c == '\t' }),
	}
}

func (s *Server) wizardView(ctx context.Context, in wizardInput) views.WizardView {
	v := views.WizardView{
		Name: in.Name, Description: in.Description, Provider: in.Provider, Domain: in.Domain, Dir: in.Dir,
		Workers: in.Workers, ControlPlanes: in.ControlPlanes, HTTPPort: in.HTTPPort, HTTPSPort: in.HTTPSPort,
		Git: in.Git, GitURL: in.GitURL, GitRepos: strings.Join(in.GitRepos, "\n"),
	}
	cat, err := s.app.Catalog()
	if err != nil {
		v.Error = err.Error()
		return v
	}
	inProfile := map[string]bool{}
	for _, p := range cat.Profiles() {
		base := p.Metadata.Name == module.BaseProfile
		v.Profiles = append(v.Profiles, views.ProfileChoice{
			Name: p.Metadata.Name, Title: p.Metadata.Title, Description: p.Metadata.Description, Modules: p.Spec.Modules,
			Selected: slices.Contains(in.Profiles, p.Metadata.Name), Base: base,
		})
		for _, m := range p.Spec.Modules {
			inProfile[m] = true
		}
	}
	for _, m := range cat.Modules() {
		if inProfile[m.Name()] {
			continue
		}
		state := ""
		if slices.Contains(in.Modules, m.Name()) {
			state = "added"
		}
		v.Modules = append(v.Modules, views.ModuleChoice{Name: m.Name(), Title: m.Metadata.Title, Category: m.Metadata.Category, State: state})
	}
	if info, err := s.app.EngineInfo(ctx); err == nil {
		v.EngineCPUs, v.EngineMemory = info.CPUs, info.MemoryBytes
	}
	return v
}

func (s *Server) wizardLab(in wizardInput) (blueprint.Lab, app.BlueprintEstimate, error) {
	profiles := make([]string, 0, len(in.Profiles))
	for _, p := range in.Profiles {
		if p != module.BaseProfile && !slices.Contains(profiles, p) {
			profiles = append(profiles, p)
		}
	}
	mods := map[string]blueprint.ModuleConfig{}
	for _, m := range in.Modules {
		on := true
		mods[m] = blueprint.ModuleConfig{Enabled: &on}
	}
	name := in.Name
	if name == "" {
		name = "lab"
	}
	if name == "new" {
		return blueprint.Lab{}, app.BlueprintEstimate{}, errdefs.New(errdefs.KindInvalidArgument, `"new" is reserved; choose another lab name`)
	}
	return s.app.NewBlueprint(app.NewLabInput{
		Name: name, Description: in.Description, Provider: blueprint.Provider(in.Provider), Profiles: profiles,
		ControlPlanes: in.ControlPlanes, Workers: in.Workers, WorkersSet: true, Domain: in.Domain,
		HTTPPort: in.HTTPPort, HTTPSPort: in.HTTPSPort, Modules: mods,
		Git: blueprint.Git{Provider: blueprint.GitProvider(in.Git), URL: in.GitURL, Repos: in.GitRepos},
	})
}

func (s *Server) wizardPreview(w http.ResponseWriter, r *http.Request) {
	in := readWizard(r)
	var pv views.WizardPreview
	lab, est, err := s.wizardLab(in)
	if err != nil {
		pv.Error, pv.Hints = err.Error(), errdefs.Hints(err)
	} else {
		data, _ := blueprint.Marshal(lab)
		pv.YAML = string(data)
		pv.Modules = est.Modules
		pv.CPU, pv.Memory, pv.MemoryBytes = views.CPU(est.CPUMillis), views.Bytes(est.MemoryBytes), est.MemoryBytes
		pv.Fits = true
		if info, err := s.app.EngineInfo(r.Context()); err == nil && info.MemoryBytes > 0 {
			pv.Capacity = info.MemoryBytes
			pv.Fits = est.MemoryBytes <= info.MemoryBytes
		}
	}
	s.render(w, r, http.StatusOK, views.WizardPreviewPanel(pv))
}

func (s *Server) createLab(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	in := readWizard(r)
	if in.Name == "" {
		s.fail(w, r, errdefs.New(errdefs.KindInvalidArgument, "a lab name is required"))
		return
	}
	bp, _, err := s.wizardLab(in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if existing := s.labs(ctx); slices.ContainsFunc(existing, func(l lab.Record) bool { return l.Name == bp.Metadata.Name }) {
		s.fail(w, r, errdefs.WithHint(errdefs.Newf(errdefs.KindAlreadyExists, "lab %s already exists", bp.Metadata.Name), "open it under Labs, or choose another name"))
		return
	}
	// Check the container engine first: a blueprint written for a lab that
	// cannot start would block a retry with "file exists".
	if _, err := s.app.EngineInfo(ctx); err != nil {
		s.fail(w, r, err)
		return
	}
	eng, err := s.app.Engine(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	dir := in.Dir
	if dir == "" {
		dir = s.app.DefaultLabDir(bp.Metadata.Name)
	}
	path := filepath.Join(dir, blueprint.DefaultFile)
	if strings.HasSuffix(dir, ".yaml") || strings.HasSuffix(dir, ".yml") {
		path = dir
	}
	err = s.app.WriteBlueprint(path, bp, false)
	s.audit(ctx, app.LabTargetPrefix+bp.Metadata.Name, "lab.create", map[string]any{"blueprint": path}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	abs, _ := filepath.Abs(path)
	s.startJob(w, r, jobs.Spec{Kind: "lab.up", Lab: bp.Metadata.Name}, func(ctx context.Context, rep *jobs.Reporter) error {
		rep.Info("blueprint", "wrote "+abs)
		_, err := eng.Up(ctx, &bp, engine.UpOptions{BlueprintPath: abs}, rep)
		return err
	})
}
