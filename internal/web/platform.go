package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/cloudrun"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/gcpemu"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/iac"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// labHas reports whether a lab installed a module.
func (s *Server) labHas(ctx context.Context, labName, module string) bool {
	st, err := s.labStore(ctx)
	if err != nil {
		return false
	}
	mods, err := st.Modules(ctx, labName)
	if err != nil {
		return false
	}
	m, ok := mods[module]
	return ok && m.Status == lab.ModuleInstalled
}

/* ---------- Cloud Run ---------- */

func (s *Server) cloudRunPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	labName, err := s.currentLab(r)
	if err != nil {
		s.render(w, r, http.StatusOK, views.NoLab(s.page(r, "Cloud Run", "cloudrun"), views.Head{Eyebrow: "Platform", Icon: "cloud", Title: "Cloud Run"}))
		return
	}
	v := views.CloudRunView{Lab: labName, Available: s.labHas(ctx, labName, "knative-serving")}
	if v.Available {
		lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		list, err := s.app.CloudRunList(lctx, labName, "")
		if err != nil {
			v.Error = err.Error()
		}
		for _, sv := range list {
			v.Services = append(v.Services, views.CloudRunService{
				Name: sv.Name, Namespace: sv.Namespace, URL: sv.URL, Revision: sv.LatestRevision, Image: sv.Image, Reason: sv.Reason, Ready: sv.Ready,
			})
		}
	}
	s.render(w, r, http.StatusOK, views.CloudRunPage(s.page(r, "Cloud Run", "cloudrun"), v))
}

func cloudRunForm(r *http.Request, labName string) views.CloudRunForm {
	atoi := func(k string) int {
		n, _ := strconv.Atoi(strings.TrimSpace(r.FormValue(k)))
		return n
	}
	f := views.CloudRunForm{
		Lab: labName, Name: strings.TrimSpace(r.FormValue("name")), Namespace: strings.TrimSpace(r.FormValue("namespace")),
		Image: strings.TrimSpace(r.FormValue("image")), Env: r.FormValue("env"), Args: r.FormValue("args"),
		CPU: strings.TrimSpace(r.FormValue("cpu")), Memory: strings.TrimSpace(r.FormValue("memory")), YAML: r.FormValue("yaml"),
		Port: atoi("port"), Concurrency: atoi("concurrency"), MinInstances: atoi("minInstances"), MaxInstances: atoi("maxInstances"),
		Mode: r.FormValue("mode"),
	}
	if f.Namespace == "" {
		f.Namespace = cloudrun.DefaultNamespace
	}
	return f
}

func (s *Server) cloudRunDeployModal(w http.ResponseWriter, r *http.Request) {
	labName, err := s.currentLab(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, views.CloudRunDeployModal(cloudRunForm(r, labName)))
}

func (s *Server) cloudRunDeploy(w http.ResponseWriter, r *http.Request) {
	labName, err := s.currentLab(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f := cloudRunForm(r, labName)
	svc, err := buildCloudRunService(f)
	if err != nil {
		f.Error, f.Hints = err.Error(), errdefs.Hints(err)
		s.render(w, r, http.StatusOK, views.CloudRunDeployModal(f))
		return
	}
	s.startJob(w, r, jobs.Spec{Kind: "cloudrun.deploy", Lab: labName, Ref: "cloudrun/" + svc.GetNamespace() + "/" + svc.GetName()}, func(ctx context.Context, rep *jobs.Reporter) error {
		rep.Infof("deploy", "deploying %s to lab %s", svc.GetName(), labName)
		sum, err := s.app.CloudRunDeploy(ctx, labName, svc, 5*time.Minute, func(msg string) { rep.Info("deploy", msg) })
		if err != nil {
			return err
		}
		rep.Infof("deploy", "%s is ready at %s (revision %s)", sum.Name, sum.URL, sum.LatestRevision)
		return nil
	})
}

// buildCloudRunService turns the deploy form (or pasted YAML) into a Knative
// service, like `hangar cloudrun deploy` does with flags or --file.
func buildCloudRunService(f views.CloudRunForm) (*unstructured.Unstructured, error) {
	if f.Mode == "yaml" {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(f.YAML), &obj); err != nil || len(obj) == 0 {
			return nil, errdefs.Newf(errdefs.KindInvalidArgument, "the YAML is not a Cloud Run service: %v", err)
		}
		u, _, err := cloudrun.ToLab(obj, f.Namespace)
		if err != nil {
			return nil, err
		}
		if f.Image != "" {
			if err := cloudrun.SetFirstImage(u.Object, f.Image); err != nil {
				return nil, err
			}
		}
		return u, nil
	}
	env := map[string]string{}
	for line := range strings.SplitSeq(f.Env, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, errdefs.Newf(errdefs.KindInvalidArgument, "environment line %q must be NAME=VALUE", line)
		}
		env[strings.TrimSpace(k)] = v
	}
	args, err := splitArgs(f.Args)
	if err != nil {
		return nil, err
	}
	return cloudrun.FromOptions(cloudrun.Options{
		Name: f.Name, Namespace: f.Namespace, Image: f.Image, Port: f.Port, Env: env, Args: args,
		MinInstances: f.MinInstances, MaxInstances: f.MaxInstances, Concurrency: f.Concurrency, CPU: f.CPU, Memory: f.Memory,
	})
}

func (s *Server) cloudRunDelete(w http.ResponseWriter, r *http.Request) {
	labName, err := s.currentLab(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	err = s.app.CloudRunDelete(ctx, labName, r.PathValue("ns"), r.PathValue("name"))
	s.audit(r.Context(), app.LabTargetPrefix+labName, "cloudrun.delete", map[string]any{"service": r.PathValue("ns") + "/" + r.PathValue("name")}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Deleted " + r.PathValue("name")}, "refresh")
}

/* ---------- GCP emulators ---------- */

func kvVars(vars []gcpemu.Var) []views.KV {
	out := make([]views.KV, 0, len(vars))
	for _, v := range vars {
		out = append(out, views.KV{Key: v.Name, Value: v.Value})
	}
	return out
}

func (s *Server) gcpPage(w http.ResponseWriter, r *http.Request) {
	labName, err := s.currentLab(r)
	if err != nil {
		s.render(w, r, http.StatusOK, views.NoLab(s.page(r, "GCP emulators", "gcp"), views.Head{Eyebrow: "Platform", Icon: "cloud-cog", Title: "GCP emulators"}))
		return
	}
	v := views.GCPView{Lab: labName, Available: s.labHas(r.Context(), labName, "gcp-emulators"), InCluster: kvVars(gcpemu.InCluster()), Local: kvVars(gcpemu.Local(nil))}
	forwardList := s.app.GCPForwards()
	for i := range forwardList {
		f := &forwardList[i]
		if f.Lab == labName {
			v.Forward = &views.ForwardView{State: f.State, Error: f.Error, Count: f.Count, Vars: kvVars(f.Vars), Skipped: f.Skipped}
		}
	}
	s.render(w, r, http.StatusOK, views.GCPPage(s.page(r, "GCP emulators", "gcp"), v))
}

func (s *Server) gcpForward(w http.ResponseWriter, r *http.Request) {
	labName, err := s.currentLab(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if r.PathValue("action") == "stop" {
		s.app.StopGCPForward(labName)
		s.audit(r.Context(), app.LabTargetPrefix+labName, "gcp.forward.stop", nil, nil)
		s.done(w, r, toast{Title: "Stopped forwarding"}, "refresh")
		return
	}
	f, err := s.app.StartGCPForward(r.Context(), labName)
	s.audit(r.Context(), app.LabTargetPrefix+labName, "gcp.forward.start", nil, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, toast{Title: "Forwarding " + strconv.Itoa(f.Count) + " emulators", Message: "Copy the variables from this page."}, "refresh")
}

/* ---------- Infrastructure as code ---------- */

func (s *Server) iacPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	labName, err := s.currentLab(r)
	if err != nil {
		s.render(w, r, http.StatusOK, views.NoLab(s.page(r, "Infrastructure as code", "iac"), views.Head{Eyebrow: "Platform", Icon: "file-code", Title: "Infrastructure as code"}))
		return
	}
	v := views.IaCView{Lab: labName, Tools: iac.Tools, Detected: iac.DetectTool(iac.LookPath), Crossplane: s.labHas(ctx, labName, "crossplane")}
	labList := s.labs(ctx)
	for i := range labList {
		l := &labList[i]
		if l.Name == labName && l.BlueprintPath != "" {
			v.Dir = filepath.Join(filepath.Dir(l.BlueprintPath), "iac")
		}
	}
	if v.Dir == "" {
		home, _ := os.UserHomeDir()
		v.Dir = filepath.Join(home, "hangar-labs", labName, "iac")
	}
	jobList := s.jobRows(ctx, jobs.ListOptions{Kind: consoleKind, Limit: 50})
	for i := range jobList {
		j := &jobList[i]
		if strings.HasPrefix(j.Command, "hangar iac ") && len(v.Runs) < 10 {
			v.Runs = append(v.Runs, *j)
		}
	}
	s.render(w, r, http.StatusOK, views.IaCPage(s.page(r, "Infrastructure as code", "iac"), v))
}

// iacRun runs `hangar iac init|plan` for the current lab: the CLI's logic,
// streamed as a job.
func (s *Server) iacRun(w http.ResponseWriter, r *http.Request) {
	labName, err := s.currentLab(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	dir := strings.TrimSpace(r.PostFormValue("dir"))
	if strings.HasPrefix(dir, "~/") {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, dir[2:])
	}
	if !filepath.IsAbs(dir) {
		s.fail(w, r, errdefs.New(errdefs.KindInvalidArgument, "use an absolute directory (or ~/…)"))
		return
	}
	var args []string
	switch r.PathValue("action") {
	case "init":
		args = []string{"iac", "init", dir}
		if n := strings.TrimSpace(r.PostFormValue("name")); n != "" {
			args = append(args, "--name", n)
		}
		if t := r.PostFormValue("tool"); t != "" {
			if !slices.Contains(iac.Tools, t) {
				s.fail(w, r, errdefs.Newf(errdefs.KindInvalidArgument, "unknown tool %q", t))
				return
			}
			args = append(args, "--tool", t)
		}
		if r.PostFormValue("force") == "true" {
			args = append(args, "--force")
		}
	case "plan":
		args = []string{"iac", "plan", dir}
		if r.PostFormValue("mode") == "drift" {
			args = append(args, "--refresh-only")
		}
	default:
		http.NotFound(w, r)
		return
	}
	job, err := s.runHangar(r.Context(), args, filepath.Dir(dir), labName, "")
	s.audit(r.Context(), app.LabTargetPrefix+labName, "iac."+r.PathValue("action"), map[string]any{"dir": dir}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirect(w, r, "/jobs/"+job.ID)
}

/* ---------- Catalog ---------- */

func (s *Server) catalogModules(ctx context.Context, r *http.Request) []views.CatalogModule {
	c, err := s.app.Catalog()
	if err != nil {
		return nil
	}
	installed := map[string]bool{}
	if labName, err := s.currentLab(r); err == nil {
		if st, err := s.labStore(ctx); err == nil {
			if mods, err := st.Modules(ctx, labName); err == nil {
				for n, m := range mods {
					installed[n] = m.Status == lab.ModuleInstalled
				}
			}
		}
	}
	var out []views.CatalogModule
	for _, m := range c.Modules() {
		cm := views.CatalogModule{
			Name: m.Name(), Title: m.Metadata.Title, Category: m.Metadata.Category, Version: m.Version(),
			Description: m.Metadata.Description, CPU: m.Spec.Resources.CPU, Memory: m.Spec.Resources.Memory,
			OpenShift: m.Metadata.Equivalents["openshift"], GCP: m.Metadata.Equivalents["gcp"], Docs: m.Metadata.Docs,
			Profiles: c.ProfilesOf(m.Name()), DependsOn: m.Spec.DependsOn, Installed: installed[m.Name()],
		}
		for _, e := range m.Spec.Endpoints {
			cm.Endpoints = append(cm.Endpoints, e.Host)
		}
		out = append(out, cm)
	}
	return out
}

func (s *Server) catalogPage(w http.ResponseWriter, r *http.Request) {
	c, err := s.app.Catalog()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v := views.CatalogView{Modules: s.catalogModules(r.Context(), r)}
	for _, p := range c.Profiles() {
		v.Profiles = append(v.Profiles, views.CatalogProfile{Name: p.Metadata.Name, Title: p.Metadata.Title, Description: p.Metadata.Description, Modules: p.Spec.Modules})
	}
	s.render(w, r, http.StatusOK, views.CatalogPage(s.page(r, "Catalog", "catalog"), v))
}

func (s *Server) moduleDrawer(w http.ResponseWriter, r *http.Request) {
	moduleList := s.catalogModules(r.Context(), r)
	for i := range moduleList {
		m := &moduleList[i]
		if m.Name == r.PathValue("module") {
			s.render(w, r, http.StatusOK, views.ModuleDrawer(*m))
			return
		}
	}
	s.fail(w, r, errdefs.Newf(errdefs.KindNotFound, "module %q is not in the catalog", r.PathValue("module")))
}
