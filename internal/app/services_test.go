package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/config"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/telemetry"
)

func serviceApp(t *testing.T, env map[string]string) (*App, *fakeKeychain) {
	t.Helper()
	root := t.TempDir()
	paths := config.Paths{ConfigDir: root, StateDir: filepath.Join(root, "state"), CacheDir: filepath.Join(root, "cache")}
	if err := paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	kc := newFakeKeychain()
	a := New(paths, config.Default(), telemetry.Discard(), func(k string) string { return env[k] }, WithExec(kc))
	return a, kc
}

func TestProviderServices(t *testing.T) {
	t.Parallel()
	a, kc := serviceApp(t, nil)
	ctx := t.Context()

	if _, err := a.SaveProvider("claude", ProviderInput{Model: "x"}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("new provider without type = %v", err)
	}
	if _, err := a.SaveProvider("Bad Name", ProviderInput{Type: config.ProviderOllama}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("bad name = %v", err)
	}
	ch, err := a.SaveProvider("claude", ProviderInput{Type: config.ProviderAnthropic, Model: "claude-sonnet-4-5"})
	if err != nil || !ch.Created || !ch.Default {
		t.Fatalf("first provider = %+v, %v (it becomes the default)", ch, err)
	}
	if _, err := a.SaveProvider("local", ProviderInput{Type: config.ProviderOllama, Model: "llama3.2", MakeDefault: true}); err != nil {
		t.Fatal(err)
	}
	if a.Config().AI.Default != "local" {
		t.Fatalf("default = %q", a.Config().AI.Default)
	}
	// Partial updates keep other fields; Replace clears them.
	if _, err := a.SaveProvider("claude", ProviderInput{BaseURL: "https://proxy.example.com"}); err != nil {
		t.Fatal(err)
	}
	if p := a.Config().AI.Providers["claude"]; p.Model != "claude-sonnet-4-5" || p.BaseURL != "https://proxy.example.com" {
		t.Fatalf("partial update = %+v", p)
	}
	if _, err := a.SaveProvider("claude", ProviderInput{Model: "claude-opus-4-1", Replace: true}); err != nil {
		t.Fatal(err)
	}
	if p := a.Config().AI.Providers["claude"]; p.Model != "claude-opus-4-1" || p.BaseURL != "" || p.Type != config.ProviderAnthropic {
		t.Fatalf("replace = %+v", p)
	}
	// Vertex on and off.
	if _, err := a.SaveProvider("vertex", ProviderInput{Type: config.ProviderGemini, Model: "gemini-2.5-flash", VertexProject: "acme"}); err != nil {
		t.Fatal(err)
	}
	if v := a.Config().AI.Providers["vertex"].Vertex; v == nil || v.Project != "acme" || v.Location != "us-central1" {
		t.Fatalf("vertex = %+v", v)
	}
	if _, err := a.SaveProvider("vertex", ProviderInput{NoVertex: true}); err != nil || a.Config().AI.Providers["vertex"].Vertex != nil {
		t.Fatalf("no-vertex = %+v, %v", a.Config().AI.Providers["vertex"], err)
	}

	// Keys go to the keychain, never the config file.
	ref, err := a.ProviderLogin(ctx, "claude", "  sk-secret-123  ")
	if err != nil || ref != "keychain:ai-claude" {
		t.Fatalf("login = %q, %v", ref, err)
	}
	if v, _ := kc.get("ai-claude"); v != "sk-secret-123" {
		t.Fatalf("keychain = %q", v)
	}
	if data, _ := os.ReadFile(a.ConfigStore().Path()); strings.Contains(string(data), "sk-secret") {
		t.Fatal("the key must never be written to the config file")
	}
	if !a.SecretStatus(ctx, ref) || a.SecretStatus(ctx, "keychain:nope") || a.SecretStatus(ctx, "") {
		t.Fatal("SecretStatus")
	}
	if _, err := a.ProviderLogin(ctx, "ghost", "k"); !errdefs.IsNotFound(err) {
		t.Fatalf("login unknown = %v", err)
	}
	if _, err := a.ProviderLogin(ctx, "claude", "   "); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("empty key = %v", err)
	}

	if err := a.SetDefaultProvider("ghost"); !errdefs.IsNotFound(err) {
		t.Fatalf("default unknown = %v", err)
	}
	if err := a.SetDefaultProvider("claude"); err != nil || a.Config().AI.Default != "claude" {
		t.Fatalf("default = %v", err)
	}
	if err := a.RemoveProvider(ctx, "claude"); err != nil {
		t.Fatal(err)
	}
	if _, ok := kc.get("ai-claude"); ok {
		t.Fatal("removing a provider must delete its keychain entry")
	}
	if a.Config().AI.Default != "" {
		t.Fatalf("default after removal = %q", a.Config().AI.Default)
	}
	if err := a.RemoveProvider(ctx, "claude"); !errdefs.IsNotFound(err) {
		t.Fatalf("remove twice = %v", err)
	}
}

func TestProviderModelsAreCached(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/models") {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "zeta"}, {"id": "alpha"}, {"id": "alpha"}}})
	}))
	t.Cleanup(srv.Close)
	a, _ := serviceApp(t, map[string]string{"KEY": "k"})
	if _, err := a.SaveProvider("gw", ProviderInput{Type: config.ProviderOpenAICompatible, BaseURL: srv.URL, KeyRef: "env:KEY", Model: "alpha"}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for range 3 {
		models, err := a.ProviderModels(ctx, "gw", false)
		if err != nil || !slices.Equal(models, []string{"alpha", "zeta"}) {
			t.Fatalf("models = %v, %v", models, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("model lists must be cached: %d requests", calls.Load())
	}
	if _, err := a.ProviderModels(ctx, "gw", true); err != nil || calls.Load() != 2 {
		t.Fatalf("refresh: %d requests, %v", calls.Load(), err)
	}
	// Changing the provider drops its cached list.
	if _, err := a.SaveProvider("gw", ProviderInput{Model: "zeta"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ProviderModels(ctx, "", false); err != nil || calls.Load() != 3 {
		t.Fatalf("after change: %d requests, %v", calls.Load(), err)
	}
}

func TestChannelServices(t *testing.T) {
	t.Parallel()
	var got atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		got.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(hook.Close)
	a, kc := serviceApp(t, map[string]string{"HOOK": hook.URL})
	ctx := t.Context()

	ch, err := a.SaveChannel(ctx, "team", ChannelInput{Type: config.ChannelSlack, MinSeverity: "critical"})
	if err != nil || ch.Channel.URLRef != "keychain:notify-team" || !ch.NeedsLogin || !ch.Created {
		t.Fatalf("slack channel = %+v, %v", ch, err)
	}
	if _, err := a.ChannelLogin(ctx, "team", "not a url"); err == nil {
		t.Fatal("invalid webhook URLs must be rejected")
	}
	if ref, err := a.ChannelLogin(ctx, "team", " https://hooks.slack.com/services/T0/B0/abc "); err != nil || ref != "keychain:notify-team" {
		t.Fatalf("login = %q, %v", ref, err)
	}
	if v, _ := kc.get("notify-team"); v != "https://hooks.slack.com/services/T0/B0/abc" {
		t.Fatalf("keychain = %q", v)
	}
	ch, err = a.SaveChannel(ctx, "team", ChannelInput{Events: []string{"opened"}, EventsSet: true})
	if err != nil || ch.NeedsLogin || ch.Channel.MinSeverity != "critical" || !slices.Equal(ch.Channel.Events, []string{"opened"}) {
		t.Fatalf("update = %+v, %v", ch, err)
	}
	if ch, err := a.SaveChannel(ctx, "team", ChannelInput{Replace: true}); err != nil || ch.Channel.MinSeverity != "" || ch.Channel.Events != nil {
		t.Fatalf("replace = %+v, %v", ch, err)
	}
	desk, err := a.SaveChannel(ctx, "desk", ChannelInput{Type: config.ChannelDesktop, URLRef: "env:IGNORED"})
	if err != nil || desk.Channel.URLRef != "" || desk.NeedsLogin {
		t.Fatalf("desktop = %+v, %v", desk, err)
	}
	if _, err := a.ChannelLogin(ctx, "desk", "https://example.com"); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("desktop login = %v", err)
	}
	if _, err := a.SaveChannel(ctx, "hook", ChannelInput{Type: config.ChannelWebhook, URLRef: "env:HOOK", MinSeverity: "info"}); err != nil {
		t.Fatal(err)
	}
	res, err := a.TestChannels(ctx, "hook")
	if err != nil || len(res) != 1 || !res[0].OK || got.Load() != 1 {
		t.Fatalf("test = %+v, %v (%d requests)", res, err, got.Load())
	}
	if _, err := a.TestChannels(ctx, "ghost"); !errdefs.IsNotFound(err) {
		t.Fatalf("test unknown = %v", err)
	}
	if err := a.RemoveChannel(ctx, "team"); err != nil {
		t.Fatal(err)
	}
	if _, ok := kc.get("notify-team"); ok {
		t.Fatal("removing a channel must delete its stored URL")
	}
	if _, err := a.SaveChannel(ctx, "x", ChannelInput{Type: "pager"}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("unknown type = %v", err)
	}
}

func TestKubeContexts(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "kubeconfig")
	kubeconfig := `apiVersion: v1
kind: Config
current-context: work
clusters:
- {name: c1, cluster: {server: "https://127.0.0.1:6443"}}
contexts:
- {name: work, context: {cluster: c1, user: u1, namespace: shop}}
- {name: lab, context: {cluster: c1, user: u2}}
users:
- {name: u1, user: {token: t}}
- {name: u2, user: {token: t}}
`
	if err := os.WriteFile(file, []byte(kubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := KubeContexts(file)
	if err != nil {
		t.Fatal(err)
	}
	want := []KubeContext{{Name: "lab", Cluster: "c1", User: "u2"}, {Name: "work", Cluster: "c1", User: "u1", Namespace: "shop", Current: true}}
	if !slices.Equal(got, want) {
		t.Fatalf("contexts = %+v", got)
	}
	if _, err := KubeContexts(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a missing explicit kubeconfig must fail")
	}
}

func TestTargetServicesValidate(t *testing.T) {
	t.Parallel()
	a, _ := serviceApp(t, nil)
	ctx := t.Context()
	if _, err := a.Attach(ctx, "prod", AttachInput{}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("attach without context = %v", err)
	}
	if _, err := a.Attach(ctx, "Prod!", AttachInput{Context: "x"}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("attach bad name = %v", err)
	}
	if err := a.Detach("prod"); !errdefs.IsNotFound(err) {
		t.Fatalf("detach unknown = %v", err)
	}
	a.ConfigStore().Set(config.Config{Log: config.Default().Log, UI: config.Default().UI, Targets: map[string]config.TargetConfig{"prod": {Context: "p"}}})
	if _, err := a.ConfigStore().Update(func(c *config.Config) error {
		c.Targets = map[string]config.TargetConfig{"prod": {Context: "p", DataPolicy: config.DataPolicyLocalOnly}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.SetTargetPolicy("prod", config.DataPolicyRedactedCloud); err != nil || a.Config().Targets["prod"].DataPolicy != config.DataPolicyRedactedCloud {
		t.Fatalf("policy = %+v, %v", a.Config().Targets["prod"], err)
	}
	if err := a.SetTargetPolicy("prod", "everywhere"); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("bad policy = %v", err)
	}
	if err := a.Detach("prod"); err != nil || len(a.Config().Targets) != 0 {
		t.Fatalf("detach = %v", err)
	}
}

func TestBlueprintServices(t *testing.T) {
	t.Parallel()
	a, _ := serviceApp(t, nil)
	if _, _, err := a.NewBlueprint(NewLabInput{Name: "Bad_Name"}); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("bad name = %v", err)
	}
	lab, est, err := a.NewBlueprint(NewLabInput{Name: "work", Profiles: []string{"gitops"}, Workers: 2, WorkersSet: true, Domain: "work.localhost"})
	if err != nil {
		t.Fatal(err)
	}
	if lab.Spec.Nodes.Workers != 2 || lab.Spec.Domain != "work.localhost" || !slices.Contains(est.Modules, "argocd") || est.MemoryBytes <= 0 {
		t.Fatalf("lab = %+v, estimate = %+v", lab.Spec, est)
	}
	crc, _, err := a.NewBlueprint(NewLabInput{Name: "ocp", Provider: blueprint.ProviderCRC, Workers: 3, WorkersSet: true})
	if err != nil || crc.Spec.Nodes.Workers != 0 {
		t.Fatalf("crc = %+v, %v", crc.Spec.Nodes, err)
	}
	if _, _, err := a.NewBlueprint(NewLabInput{Name: "x", Profiles: []string{"nope"}}); err == nil {
		t.Fatal("unknown profiles must fail")
	}

	path := filepath.Join(t.TempDir(), "work", "hangar.yaml")
	if err := a.WriteBlueprint(path, lab, false); err != nil {
		t.Fatal(err)
	}
	if err := a.WriteBlueprint(path, lab, false); !errdefs.Is(err, errdefs.KindAlreadyExists) {
		t.Fatalf("second write = %v", err)
	}
	if err := a.WriteBlueprint(filepath.Join(t.TempDir(), "lab.json"), lab, false); !errdefs.Is(err, errdefs.KindInvalidArgument) {
		t.Fatalf("non-YAML path = %v", err)
	}
	data, hash, err := a.BlueprintFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := "# my lab\n" + strings.Replace(string(data), "workers: 2", "workers: 1", 1)
	saved, err := a.SaveBlueprintFile(path, []byte(edited), hash)
	if err != nil || saved.Spec.Nodes.Workers != 1 {
		t.Fatalf("save = %+v, %v", saved.Spec.Nodes, err)
	}
	if got, _ := os.ReadFile(path); string(got) != edited {
		t.Fatalf("comments must be kept:\n%s", got)
	}
	if _, err := a.SaveBlueprintFile(path, []byte(edited), hash); !errdefs.Is(err, errdefs.KindConflict) {
		t.Fatalf("stale save = %v", err)
	}
	_, hash, _ = a.BlueprintFile(path)
	for _, bad := range []string{"spec: [", "apiVersion: hangar/v1alpha1\nkind: Lab\nmetadata: {name: work}\nspec: {profiles: [nope]}\n"} {
		if _, err := a.SaveBlueprintFile(path, []byte(bad), hash); err == nil {
			t.Errorf("SaveBlueprintFile(%q) must fail", bad)
		}
	}
	backups, err := a.BlueprintBackups("work")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, %v", backups, err)
	}
	if b, err := a.BlueprintBackup("work", backups[0].Name); err != nil || !bytes.Equal(b, data) {
		t.Fatalf("backup = %q, %v", b, err)
	}
	if err := a.WriteBlueprint(path, lab, true); err != nil {
		t.Fatal(err)
	}
	if backups, _ := a.BlueprintBackups("work"); len(backups) != 2 {
		t.Fatalf("overwriting must back up the file: %v", backups)
	}
	if _, _, err := a.BlueprintFile(filepath.Join(t.TempDir(), "gone.yaml")); !errdefs.IsNotFound(err) {
		t.Fatalf("missing blueprint = %v", err)
	}
	if !strings.HasSuffix(a.DefaultLabDir("work"), filepath.Join("hangar-labs", "work")) {
		t.Fatalf("default dir = %s", a.DefaultLabDir("work"))
	}
}

func TestCATrustStatus(t *testing.T) {
	t.Parallel()
	a, _ := serviceApp(t, nil)
	st, err := a.CATrustStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.Trusted || st.Fingerprint == "" || !slices.Contains(st.Permitted, "localhost") {
		t.Fatalf("status = %+v (a brand-new CA cannot be trusted yet)", st)
	}
	if _, err := os.Stat(st.CertPath); err != nil {
		t.Fatal(err)
	}
}

func TestGCPForwardUnknownLab(t *testing.T) {
	t.Parallel()
	a, _ := serviceApp(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := a.StartGCPForward(ctx, "ghost"); err == nil {
		t.Fatal("forwarding an unknown lab must fail")
	}
	fw := a.GCPForwards()
	if len(fw) != 1 || fw[0].State != ForwardFailed || fw[0].Error == "" {
		t.Fatalf("forwards = %+v", fw)
	}
	if !a.StopGCPForward("ghost") || a.StopGCPForward("other") {
		t.Fatal("StopGCPForward")
	}
	a.stopForwards()
	if _, err := a.StartGCPForward(ctx, "ghost"); !errdefs.Is(err, errdefs.KindUnavailable) {
		t.Fatalf("after shutdown = %v", err)
	}
}
