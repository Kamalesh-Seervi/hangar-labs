package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/app"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// testTimeout bounds a provider or channel check from the dashboard.
const testTimeout = 2 * time.Minute

/* ---------- AI providers ---------- */

var providerTypeLabels = []views.KV{
	{Key: "copilot", Value: "GitHub Copilot (your Copilot sign-in)"},
	{Key: "anthropic", Value: "Anthropic Claude"},
	{Key: "gemini", Value: "Google Gemini (API key or Vertex AI)"},
	{Key: "ollama", Value: "Ollama (local models)"},
	{Key: "openai-compatible", Value: "OpenAI-compatible (OpenAI, LiteLLM, GitHub Models, vLLM…)"},
}

func (s *Server) providersPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.app.Config()
	v := views.ProvidersView{Default: cfg.AI.Default}
	for _, name := range sortedKeys(cfg.AI.Providers) {
		p := cfg.AI.Providers[name]
		pv := views.ProviderView{
			Name: name, Type: string(p.Type), Model: p.Model, Endpoint: or(p.BaseURL, "default"), KeyRef: p.APIKeyRef, BaseURL: p.BaseURL,
			Default: cfg.AI.Default == name || (cfg.AI.Default == "" && len(cfg.AI.Providers) == 1), NeedsKey: app.NeedsKey(p),
			Local: p.Type == config.ProviderOllama,
		}
		switch {
		case p.Vertex != nil:
			pv.Endpoint, pv.Auth = "Vertex AI · "+p.Vertex.Project+" / "+p.Vertex.Location, "gcloud application-default credentials"
			pv.VertexProject, pv.VertexLocation = p.Vertex.Project, p.Vertex.Location
		case p.Type == config.ProviderCopilot:
			pv.Endpoint, pv.Auth = "GitHub Copilot CLI", "your Copilot sign-in"
		case p.Type == config.ProviderOllama:
			pv.Auth = "none (local)"
		}
		if pv.NeedsKey {
			pv.KeyStored = s.app.SecretStatus(ctx, p.APIKeyRef)
		}
		v.Providers = append(v.Providers, pv)
	}
	s.render(w, r, http.StatusOK, views.ProvidersPage(s.page(r, "AI providers", "ai"), v))
}

// providerForm renders the add/edit form (also when switching types).
func (s *Server) providerForm(w http.ResponseWriter, r *http.Request) {
	f := views.ProviderForm{Types: providerTypeLabels, Type: or(r.FormValue("type"), "copilot")}
	if name := r.PathValue("name"); name != "" {
		p, ok := s.app.Config().AI.Providers[name]
		if !ok {
			s.fail(w, r, errdefs.Newf(errdefs.KindNotFound, "AI provider %q is not configured", name))
			return
		}
		f = views.ProviderForm{
			Types: providerTypeLabels, Edit: true, Name: name, Type: string(p.Type), Model: p.Model, BaseURL: p.BaseURL, KeyRef: p.APIKeyRef,
			Default: s.app.Config().AI.Default == name, UseVertex: p.Vertex != nil,
		}
		if p.Vertex != nil {
			f.VertexProject, f.VertexLocation = p.Vertex.Project, p.Vertex.Location
		}
	} else if r.FormValue("name") != "" || r.FormValue("edit") != "" {
		// A type switch inside the open form keeps what was typed.
		f.Edit = r.FormValue("edit") == "true"
		f.Name, f.Model, f.BaseURL, f.KeyRef = r.FormValue("name"), r.FormValue("model"), r.FormValue("baseURL"), r.FormValue("keyRef")
		f.VertexProject, f.VertexLocation = r.FormValue("vertexProject"), r.FormValue("vertexLocation")
		f.UseVertex, f.Default = r.FormValue("vertex") == "true", r.FormValue("default") == "true"
	}
	if f.Name == "" && !f.Edit && len(s.app.Config().AI.Providers) == 0 {
		f.Name, f.Default = f.Type, true
	}
	s.render(w, r, http.StatusOK, views.ProviderFormModal(f))
}

func (s *Server) saveProvider(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	in := app.ProviderInput{
		Type: config.ProviderType(r.PostFormValue("type")), Model: r.PostFormValue("model"), BaseURL: r.PostFormValue("baseURL"),
		KeyRef: r.PostFormValue("keyRef"), MakeDefault: r.PostFormValue("default") == "true", Replace: true,
	}
	if r.PostFormValue("vertex") == "true" {
		in.VertexProject, in.VertexLocation = strings.TrimSpace(r.PostFormValue("vertexProject")), strings.TrimSpace(r.PostFormValue("vertexLocation"))
		if in.VertexProject == "" {
			s.providerFormError(w, r, errdefs.New(errdefs.KindInvalidArgument, "a Google Cloud project is required for Vertex AI"))
			return
		}
	}
	_, exists := s.app.Config().AI.Providers[name]
	if r.PostFormValue("edit") != "true" && exists {
		s.providerFormError(w, r, errdefs.WithHint(errdefs.Newf(errdefs.KindAlreadyExists, "a provider named %q exists", name), "choose another name, or edit it"))
		return
	}
	ch, err := s.app.SaveProvider(name, in)
	s.audit(r.Context(), "", "ai.provider.save", map[string]any{"provider": name, "type": in.Type, "model": in.Model}, err)
	if err != nil {
		s.providerFormError(w, r, err)
		return
	}
	msg := ""
	switch {
	case ch.Provider.Model == "":
		msg = "Next: pick a model."
	case app.NeedsKey(ch.Provider) && ch.Provider.APIKeyRef == "":
		msg = "Next: set its API key."
	}
	if isHTMX(r) {
		setToast(w, toast{Level: "ok", Title: "Saved AI provider " + name, Message: msg})
		w.Header().Set("HX-Refresh", "true")
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "/settings/ai", http.StatusSeeOther)
}

// providerFormError re-renders the form with the error, keeping the input.
func (s *Server) providerFormError(w http.ResponseWriter, r *http.Request, err error) {
	f := views.ProviderForm{
		Types: providerTypeLabels, Edit: r.PostFormValue("edit") == "true", Name: r.PostFormValue("name"), Type: r.PostFormValue("type"),
		Model: r.PostFormValue("model"), BaseURL: r.PostFormValue("baseURL"), KeyRef: r.PostFormValue("keyRef"),
		VertexProject: r.PostFormValue("vertexProject"), VertexLocation: r.PostFormValue("vertexLocation"),
		UseVertex: r.PostFormValue("vertex") == "true", Default: r.PostFormValue("default") == "true",
		Error: err.Error(), Hints: errdefs.Hints(err),
	}
	s.render(w, r, http.StatusOK, views.ProviderFormModal(f))
}

func (s *Server) providerAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.PathValue("name")
	var err error
	t := toast{}
	switch r.PathValue("action") {
	case "default":
		err, t.Title = s.app.SetDefaultProvider(name), name+" is the default provider"
	case "remove":
		err, t.Title = s.app.RemoveProvider(ctx, name), "Removed "+name
	case "model":
		model := strings.TrimSpace(r.PostFormValue("model"))
		if model == "" {
			s.fail(w, r, errdefs.New(errdefs.KindInvalidArgument, "choose a model"))
			return
		}
		_, err = s.app.SaveProvider(name, app.ProviderInput{Model: model})
		t.Title = name + " now uses " + model
	case "login":
		_, err = s.app.ProviderLogin(ctx, name, r.PostFormValue("secret"))
		t.Title, t.Message = "Stored the API key", "It is in the OS keychain. Test the provider to check it."
	default:
		http.NotFound(w, r)
		return
	}
	s.audit(ctx, "", "ai.provider."+r.PathValue("action"), map[string]any{"provider": name, "model": r.PostFormValue("model")}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, t, "refresh")
}

func (s *Server) providerLoginModal(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.app.Config().AI.Providers[name]; !ok {
		s.fail(w, r, errdefs.Newf(errdefs.KindNotFound, "AI provider %q is not configured", name))
		return
	}
	s.render(w, r, http.StatusOK, views.SecretModal("API key for "+name, "/settings/ai/"+name+"/login", "API key", "sk-…", "Stored as keychain entry "+app.ProviderKeyEntry(name)+"."))
}

func (s *Server) providerModels(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	v := views.ModelsView{Provider: name, Current: s.app.Config().AI.Providers[name].Model}
	models, err := s.app.ProviderModels(ctx, name, r.URL.Query().Get("refresh") != "")
	if err != nil {
		v.Error, v.Hints = err.Error(), errdefs.Hints(err)
	}
	v.Models = models
	s.render(w, r, http.StatusOK, views.ModelsList(v))
}

func (s *Server) testProvider(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.app.Config().AI.Providers[name]; !ok {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), testTimeout)
	defer cancel()
	res, err := s.app.TestProvider(ctx, name)
	if err != nil {
		s.render(w, r, http.StatusOK, views.CheckResult(false, err.Error(), errdefs.Hints(err)))
		return
	}
	msg := fmt.Sprintf("answered in %s with %s", res.Latency, res.Model)
	if !res.ToolCall {
		s.render(w, r, http.StatusOK, views.CheckResult(false, msg+", but did not call the tool", []string{"investigations need a model with tool calling"}))
		return
	}
	s.render(w, r, http.StatusOK, views.CheckResult(true, msg+"; tool calling works", nil))
}

/* ---------- Notifications ---------- */

var channelTypeLabels = []views.KV{
	{Key: "slack", Value: "Slack (incoming webhook)"},
	{Key: "teams", Value: "Microsoft Teams (workflow webhook)"},
	{Key: "googlechat", Value: "Google Chat (space webhook)"},
	{Key: "discord", Value: "Discord (channel webhook)"},
	{Key: "webhook", Value: "Generic JSON webhook"},
	{Key: "desktop", Value: "Desktop notification"},
}

func (s *Server) channelsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.app.Config()
	chans := make([]views.ChannelView, 0, len(cfg.Notify.Channels))
	for _, name := range sortedKeys(cfg.Notify.Channels) {
		c := cfg.Notify.Channels[name]
		cv := views.ChannelView{
			Name: name, Type: string(c.Type), Events: joinAll(c.Events), MinSeverity: or(c.MinSeverity, "warning"), Targets: joinAll(c.Targets),
			URLRef: c.URLRef, Desktop: c.Type == config.ChannelDesktop,
		}
		if !cv.Desktop {
			cv.HasURL = s.app.SecretStatus(ctx, c.URLRef)
		}
		chans = append(chans, cv)
	}
	s.render(w, r, http.StatusOK, views.ChannelsPage(s.page(r, "Notifications", "notify"), chans))
}

func joinAll(list []string) string {
	if len(list) == 0 {
		return "all"
	}
	return strings.Join(list, ", ")
}

func (s *Server) channelTargets(ctx context.Context) []string {
	labList := s.labs(ctx)
	out := make([]string, 0, len(labList)+len(s.app.Config().Targets))
	for i := range labList {
		l := &labList[i]
		out = append(out, l.Name)
	}
	out = append(out, sortedKeys(s.app.Config().Targets)...)
	return out
}

func (s *Server) channelForm(w http.ResponseWriter, r *http.Request) {
	f := views.ChannelForm{Types: channelTypeLabels, Type: "slack", AllEvents: config.Events, AllTargets: s.channelTargets(r.Context())}
	if name := r.PathValue("name"); name != "" {
		c, ok := s.app.Config().Notify.Channels[name]
		if !ok {
			s.fail(w, r, errdefs.Newf(errdefs.KindNotFound, "notification channel %q is not configured", name))
			return
		}
		f.Edit, f.Name, f.Type, f.MinSeverity, f.URLRef, f.Events, f.Targets = true, name, string(c.Type), c.MinSeverity, c.URLRef, c.Events, c.Targets
	}
	s.render(w, r, http.StatusOK, views.ChannelFormModal(f))
}

func (s *Server) saveChannel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = r.ParseForm()
	name := strings.TrimSpace(r.PostFormValue("name"))
	edit := r.PostFormValue("edit") == "true"
	in := app.ChannelInput{
		Type: config.ChannelType(r.PostFormValue("type")), URLRef: strings.TrimSpace(r.PostFormValue("urlRef")), MinSeverity: r.PostFormValue("minSeverity"),
		Events: r.PostForm["events"], EventsSet: true, Targets: r.PostForm["targets"], TargetsSet: true, Replace: true,
	}
	var err error
	if _, exists := s.app.Config().Notify.Channels[name]; exists && !edit {
		err = errdefs.WithHint(errdefs.Newf(errdefs.KindAlreadyExists, "a channel named %q exists", name), "choose another name, or edit it")
	}
	var ch app.ChannelChange
	if err == nil {
		ch, err = s.app.SaveChannel(ctx, name, in)
	}
	s.audit(ctx, "", "notify.channel.save", map[string]any{"channel": name, "type": in.Type}, err)
	if err != nil {
		f := views.ChannelForm{
			Types: channelTypeLabels, AllEvents: config.Events, AllTargets: s.channelTargets(ctx), Edit: edit, Name: name, Type: string(in.Type),
			MinSeverity: in.MinSeverity, URLRef: in.URLRef, Events: in.Events, Targets: in.Targets, Error: err.Error(), Hints: errdefs.Hints(err),
		}
		s.render(w, r, http.StatusOK, views.ChannelFormModal(f))
		return
	}
	t := toast{Level: "ok", Title: "Saved channel " + name}
	if ch.NeedsLogin {
		t.Message = "Next: set its webhook URL."
	}
	setToast(w, t)
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) channelAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.PathValue("name")
	var err error
	t := toast{}
	switch r.PathValue("action") {
	case "remove":
		err, t.Title = s.app.RemoveChannel(ctx, name), "Removed "+name
	case "login":
		_, err = s.app.ChannelLogin(ctx, name, r.PostFormValue("secret"))
		t.Title, t.Message = "Stored the webhook URL", "It is in the OS keychain. Send a test to check it."
	default:
		http.NotFound(w, r)
		return
	}
	s.audit(ctx, "", "notify.channel."+r.PathValue("action"), map[string]any{"channel": name}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.done(w, r, t, "refresh")
}

func (s *Server) channelLoginModal(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.app.Config().Notify.Channels[name]; !ok {
		s.fail(w, r, errdefs.Newf(errdefs.KindNotFound, "notification channel %q is not configured", name))
		return
	}
	s.render(w, r, http.StatusOK, views.SecretModal("Webhook URL for "+name, "/settings/notifications/"+name+"/login", "Webhook URL", "https://hooks.slack.com/services/…", "Stored as keychain entry "+app.ChannelURLEntry(name)+"."))
}

func (s *Server) testChannel(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), testTimeout)
	defer cancel()
	res, err := s.app.TestChannels(ctx, r.PathValue("name"))
	if err != nil {
		s.render(w, r, http.StatusOK, views.CheckResult(false, err.Error(), errdefs.Hints(err)))
		return
	}
	for _, x := range res {
		if !x.OK {
			s.render(w, r, http.StatusOK, views.CheckResult(false, x.Error, nil))
			return
		}
	}
	s.render(w, r, http.StatusOK, views.CheckResult(true, "sent", nil))
}

/* ---------- Attached clusters ---------- */

func (s *Server) clustersPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	problems := s.activeProblemsByTarget(ctx)
	cfg := s.app.Config()
	out := make([]views.ClusterView, 0, len(cfg.Targets))
	for _, name := range sortedKeys(cfg.Targets) {
		t := cfg.Targets[name]
		out = append(out, views.ClusterView{Name: name, Context: t.Context, Kubeconfig: t.Kubeconfig, Policy: or(string(t.DataPolicy), string(config.DataPolicyLocalOnly)), Problems: problems[app.ClusterTargetPrefix+name]})
	}
	s.render(w, r, http.StatusOK, views.ClustersPage(s.page(r, "Attached clusters", "clusters"), out))
}

func (s *Server) attachForm(w http.ResponseWriter, r *http.Request) {
	f := views.AttachForm{Name: r.FormValue("name"), Kubeconfig: strings.TrimSpace(r.FormValue("kubeconfig")), Context: r.FormValue("context"), Policy: r.FormValue("policy")}
	s.fillContexts(&f)
	s.render(w, r, http.StatusOK, views.AttachModal(f))
}

func (s *Server) fillContexts(f *views.AttachForm) {
	ctxs, err := app.KubeContexts(f.Kubeconfig)
	if err != nil {
		f.ContextsError = err.Error()
		return
	}
	attached := map[string]bool{}
	for _, t := range s.app.Config().Targets {
		attached[t.Context] = true
	}
	for _, c := range ctxs {
		f.Contexts = append(f.Contexts, views.KubeContextView{Name: c.Name, Cluster: c.Cluster, User: c.User, Namespace: c.Namespace, Current: c.Current})
	}
	// Lab contexts are managed by hangar; hide them.
	f.Contexts = slices.DeleteFunc(f.Contexts, func(c views.KubeContextView) bool { return strings.HasPrefix(c.Name, "kind-hangar-") })
	// The current context first: it is the likely pick in a long list.
	slices.SortStableFunc(f.Contexts, func(a, b views.KubeContextView) int {
		switch {
		case a.Current && !b.Current:
			return -1
		case b.Current && !a.Current:
			return 1
		}
		return 0
	})
	if len(f.Contexts) == 0 && f.ContextsError == "" {
		f.ContextsError = "no contexts found in this kubeconfig"
	}
}

func (s *Server) attach(w http.ResponseWriter, r *http.Request) {
	f := views.AttachForm{
		Name: strings.TrimSpace(r.PostFormValue("name")), Kubeconfig: strings.TrimSpace(r.PostFormValue("kubeconfig")),
		Context: r.PostFormValue("context"), Policy: r.PostFormValue("policy"),
	}
	res, err := s.app.Attach(r.Context(), f.Name, app.AttachInput{Context: f.Context, Kubeconfig: f.Kubeconfig, DataPolicy: config.DataPolicy(f.Policy)})
	s.audit(r.Context(), app.ClusterTargetPrefix+f.Name, "cluster.attach", map[string]any{"context": f.Context, "policy": f.Policy}, err)
	if err != nil {
		f.Error, f.Hints = err.Error(), errdefs.Hints(err)
		s.fillContexts(&f)
		s.render(w, r, http.StatusOK, views.AttachModal(f))
		return
	}
	msg := "Kubernetes " + res.Version + ", read-only."
	if res.Partial {
		msg += " It cannot list pods in every namespace, so scans will be partial."
	}
	setToast(w, toast{Level: "ok", Title: "Attached " + f.Name, Message: msg})
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) clusterAction(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var err error
	t := toast{}
	switch r.PathValue("action") {
	case "detach":
		err, t.Title = s.app.Detach(name), "Detached "+name
	case "policy":
		p := config.DataPolicy(r.PostFormValue("policy"))
		err, t.Title = s.app.SetTargetPolicy(name, p), name+": data policy "+string(p)
	default:
		http.NotFound(w, r)
		return
	}
	s.audit(r.Context(), app.ClusterTargetPrefix+name, "cluster."+r.PathValue("action"), map[string]any{"policy": r.PostFormValue("policy")}, err)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	redirect := ""
	if r.PathValue("action") == "detach" {
		redirect = "refresh"
	}
	s.done(w, r, t, redirect)
}
