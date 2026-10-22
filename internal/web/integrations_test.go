package web

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
)

func TestIntegrationPages(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if strings.HasSuffix(r.URL.Path, "/broken") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "no_service")
		}
	}))
	t.Cleanup(hook.Close)
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"model":"m1","choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"c1","type":"function","function":{"name":"report_status","arguments":"{\"ok\":true}"}}]}}]}`)
	}))
	t.Cleanup(llm.Close)

	s, a := newTestServer(t, Options{})
	cfg := a.Config()
	cfg.AI = config.AIConfig{Providers: map[string]config.ProviderConfig{
		"local":  {Type: config.ProviderOpenAICompatible, BaseURL: llm.URL, Model: "m1"},
		"vertex": {Type: config.ProviderGemini, Model: "gemini-2.5-flash", Vertex: &config.VertexConfig{Project: "acme", Location: "us-central1"}},
	}, Default: "local"}
	cfg.Notify.Channels = map[string]config.ChannelConfig{
		"team":   {Type: config.ChannelSlack, URLRef: "env:HOOK_OK", Events: []string{"opened"}},
		"broken": {Type: config.ChannelDiscord, URLRef: "env:HOOK_BROKEN"},
		"nokey":  {Type: config.ChannelTeams, URLRef: "env:HOOK_MISSING"},
	}
	cfg.Targets = map[string]config.TargetConfig{"prod": {Context: "ocp-prod", DataPolicy: config.DataPolicyRedactedCloud}}
	a.ConfigStore().Set(cfg)
	env := map[string]string{"HOOK_OK": hook.URL + "/ok", "HOOK_BROKEN": hook.URL + "/broken"}
	a.Getenv = func(k string) string { return env[k] }

	h := s.Handler()
	c := signIn(t, s, h)
	pages := map[string][]string{
		"/settings/ai":                {"local", "vertex", "Vertex AI · acme / us-central1", "gcloud application-default credentials", "/settings/ai/local/test", "/settings/ai/vertex/models", "default"},
		"/settings/notifications":     {"team", "/settings/notifications/team/test", "opened", "/settings/notifications/nokey/login"},
		"/settings/clusters":          {"prod", "ocp-prod", "redacted-cloud", "/settings/clusters/prod/detach"},
		"/settings/ai/local/edit":     {"provider-form", "local", "openai-compatible"},
		"/settings/ai/new":            {"provider-form", "GitHub Copilot"},
		"/settings/notifications/new": {"Slack"},
	}
	for path, want := range pages {
		rec := do(t, h, http.MethodGet, path, c, nil)
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Errorf("%s = %d", path, rec.Code)
		}
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q", path, w)
			}
		}
		if strings.Contains(body, hook.URL) {
			t.Fatalf("%s reveals a webhook URL", path)
		}
	}

	rec := postForm(t, h, "/settings/ai/local/test", nil, c)
	if !strings.Contains(rec.Body.String(), "tool calling works") {
		t.Errorf("provider test = %d %s", rec.Code, rec.Body)
	}
	rec = postForm(t, h, "/settings/notifications/team/test", nil, c)
	if !strings.Contains(rec.Body.String(), "sent") || hits.Load() != 1 {
		t.Errorf("channel test = %s (hits %d)", rec.Body, hits.Load())
	}
	rec = postForm(t, h, "/settings/notifications/broken/test", nil, c)
	if !strings.Contains(rec.Body.String(), "HTTP 404: no_service") || strings.Contains(rec.Body.String(), hook.URL) {
		t.Errorf("broken channel = %s", rec.Body)
	}
	rec = postForm(t, h, "/settings/notifications/nokey/test", nil, c)
	if !strings.Contains(rec.Body.String(), "nokey") || !strings.Contains(rec.Body.String(), "badge bad") {
		t.Errorf("unresolved channel = %s", rec.Body)
	}
	if rec := postForm(t, h, "/settings/ai/nope/test", nil, c); rec.Code != http.StatusNotFound {
		t.Errorf("unknown provider = %d", rec.Code)
	}
	rec = do(t, h, http.MethodPost, "/settings/notifications/team/test", c, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden || hits.Load() != 2 {
		t.Errorf("cross-site test = %d (hits %d)", rec.Code, hits.Load())
	}
}

func TestProviderForms(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)

	// Switching the type re-renders the form and keeps what was typed.
	rec := do(t, h, http.MethodGet, "/settings/ai/new?type=ollama&name=mine&model=llama3.2", c, map[string]string{"HX-Request": "true"})
	if body := rec.Body.String(); !strings.Contains(body, `value="mine"`) || !strings.Contains(body, "Prompts stay on this machine") {
		t.Fatalf("type switch = %s", body)
	}
	// Add, then see it saved (with the default flag) in config.yaml.
	rec = postForm(t, h, "/settings/ai", url.Values{"name": {"mine"}, "type": {"ollama"}, "model": {"llama3.2"}, "default": {"true"}}, c)
	if rec.Header().Get("HX-Refresh") != "true" || toastOf(t, rec).Level != "ok" {
		t.Fatalf("save = %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if p := a.Config().AI.Providers["mine"]; p.Model != "llama3.2" || a.Config().AI.Default != "mine" {
		t.Fatalf("saved = %+v (default %q)", p, a.Config().AI.Default)
	}
	// A second add with the same name is refused in the form.
	rec = postForm(t, h, "/settings/ai", url.Values{"name": {"mine"}, "type": {"ollama"}}, c)
	if !strings.Contains(rec.Body.String(), "exists") || !strings.Contains(rec.Body.String(), "provider-form") {
		t.Fatalf("duplicate = %s", rec.Body)
	}
	// Quick model switch and removal.
	if rec := postForm(t, h, "/settings/ai/mine/model", url.Values{"model": {"qwen3"}}, c); rec.Code != http.StatusOK || a.Config().AI.Providers["mine"].Model != "qwen3" {
		t.Fatalf("model = %d %s", rec.Code, rec.Body)
	}
	if rec := postForm(t, h, "/settings/ai/mine/remove", nil, c); rec.Code != http.StatusOK || len(a.Config().AI.Providers) != 0 {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body)
	}
	wantFailure(t, postForm(t, h, "/settings/ai/mine/default", nil, c), "mine")

	// Channels: add with events and targets, then remove.
	rec = postForm(t, h, "/settings/notifications", url.Values{"name": {"ops"}, "type": {"desktop"}, "events": {"opened", "rca"}, "minSeverity": {"critical"}}, c)
	if rec.Header().Get("HX-Refresh") != "true" {
		t.Fatalf("channel save = %d %s", rec.Code, rec.Body)
	}
	if ch := a.Config().Notify.Channels["ops"]; ch.Type != config.ChannelDesktop || len(ch.Events) != 2 || ch.MinSeverity != "critical" {
		t.Fatalf("channel = %+v", ch)
	}
	if rec := postForm(t, h, "/settings/notifications/ops/remove", nil, c); rec.Code != http.StatusOK || len(a.Config().Notify.Channels) != 0 {
		t.Fatalf("channel remove = %d %s", rec.Code, rec.Body)
	}
	// Attaching an unreachable context re-renders the form with the error.
	rec = postForm(t, h, "/settings/clusters", url.Values{"name": {"prod"}, "context": {"missing"}, "kubeconfig": {"/nonexistent/kubeconfig"}}, c)
	if !strings.Contains(rec.Body.String(), "form-error") && !strings.Contains(rec.Body.String(), "alert bad") {
		t.Fatalf("attach error = %s", rec.Body)
	}
	if len(a.Config().Targets) != 0 {
		t.Fatal("a failed attach must not save the target")
	}
}

// TestAttachFormWithManyContexts covers OpenShift kubeconfigs, where oc adds
// a context per project: the list gets a filter, scrolls on its own and
// starts with the current context.
func TestAttachFormWithManyContexts(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)

	var kc strings.Builder
	kc.WriteString("apiVersion: v1\nkind: Config\nclusters:\n- name: ocp\n  cluster: {server: 'https://api.ocp.example.com:6443'}\n")
	kc.WriteString("users:\n- name: dev\n  user: {token: not-a-token}\ncontexts:\n")
	for i := range 40 {
		fmt.Fprintf(&kc, "- name: ns-%02d/ocp/dev\n  context: {cluster: ocp, user: dev, namespace: ns-%02d}\n", i, i)
	}
	kc.WriteString("- name: kind-hangar-dev\n  context: {cluster: ocp, user: dev}\ncurrent-context: ns-27/ocp/dev\n")
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(kc.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	rec := do(t, h, http.MethodGet, "/settings/clusters/new?kubeconfig="+url.QueryEscape(path), c, map[string]string{"HX-Request": "true"})
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("attach form = %d %s", rec.Code, body)
	}
	for _, want := range []string{`data-filter="#af-contexts .choice"`, `Filter 40 contexts`, `class="choices picker"`, `namespace ns-03`, `any of them will do`} {
		if !strings.Contains(body, want) {
			t.Errorf("attach form is missing %q", want)
		}
	}
	if strings.Count(body, `name="context"`) != 40 || strings.Contains(body, "kind-hangar-dev") {
		t.Errorf("want the 40 contexts without hangar's own labs")
	}
	if first := strings.Index(body, `value="ns-`); first < 0 || !strings.HasPrefix(body[first:], `value="ns-27/ocp/dev" checked`) {
		t.Errorf("the current context must come first, checked")
	}
	checkMarkup(t, "/settings/clusters/new (40 contexts)", body)
}
