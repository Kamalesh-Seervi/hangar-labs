package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
)

var placeholder = regexp.MustCompile(`\{[a-z]+\}`)

// TestCLIParityIsServed checks that every page and request in CLIParity is
// routed, and that every page renders. internal/cli checks the other half:
// that every command is in the table.
func TestCLIParityIsServed(t *testing.T) {
	t.Parallel()
	s, a := newTestServer(t, Options{})
	h := s.Handler()
	c := signIn(t, s, h)
	db, err := a.DB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := lab.NewStore(db).Put(t.Context(), lab.Record{Name: "dev", Spec: blueprint.New("dev", "gitops"), Provider: "kind", ClusterName: "hangar-dev", HTTPSPort: 8443, Status: lab.StatusReady}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	s.routes(mux)
	pattern := func(method, path string) string {
		_, p := mux.Handler(httptest.NewRequest(method, placeholder.ReplaceAllString(path, "x1"), nil))
		return p
	}

	rendered := map[string]bool{}
	for cmd, f := range CLIParity {
		if f.Exempt != "" {
			if f.Page != "" || len(f.Routes) > 0 {
				t.Errorf("%s: an exempt command has no page or routes", cmd)
			}
			continue
		}
		if f.Page == "" {
			t.Errorf("%s: needs a page or an exemption", cmd)
			continue
		}
		if placeholder.MatchString(strings.ReplaceAll(f.Page, "{lab}", "")) {
			t.Errorf("%s: page %s may only use the {lab} placeholder", cmd, f.Page)
		}
		if got := f.PageFor(""); f.LabScoped() && got != "/labs" {
			t.Errorf("%s: without a lab the page is %s, want /labs", cmd, got)
		}
		page := f.PageFor("dev")
		if p := pattern(http.MethodGet, page); !strings.HasPrefix(p, "GET ") {
			t.Errorf("%s: page %s is not routed (matched %q)", cmd, page, p)
		}
		if !rendered[page] {
			rendered[page] = true
			if rec := do(t, h, http.MethodGet, page, c, nil); rec.Code != http.StatusOK {
				t.Errorf("%s: GET %s = %d", cmd, page, rec.Code)
			}
		}
		for _, rt := range f.Routes {
			method, path, ok := strings.Cut(rt, " ")
			if !ok || (method != http.MethodGet && method != http.MethodPost) || !strings.HasPrefix(path, "/") {
				t.Errorf("%s: malformed route %q", cmd, rt)
				continue
			}
			if p := pattern(method, path); !strings.HasPrefix(p, method+" ") {
				t.Errorf("%s: %s is not routed (matched %q)", cmd, rt, p)
			}
		}
	}

	// Actions are routed one by one, so unknown ones never reach a handler.
	for _, path := range []string{
		"/labs/dev/bogus", "/approvals/x1/bogus", "/gcp/forward/bogus", "/iac/bogus",
		"/settings/ai/x1/bogus", "/settings/notifications/x1/bogus", "/settings/clusters/x1/bogus",
		"/mcp/servers/x1/bogus", "/certificates/bogus", "/server/bogus",
	} {
		if p := pattern(http.MethodPost, path); p != "/" {
			t.Errorf("POST %s matched %q, want the not-found handler", path, p)
		}
		// Plain requests get a 404; htmx ones get the same error as a toast.
		if rec := do(t, h, http.MethodPost, path, c, map[string]string{"Sec-Fetch-Site": "same-origin"}); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rec.Code)
		}
		if rec := postForm(t, h, path, nil, c); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(toastOf(t, rec).Message, "nothing at") {
			t.Errorf("htmx POST %s = %d %v", path, rec.Code, rec.Header())
		}
	}
}

func TestPaletteFindsCLICommands(t *testing.T) {
	t.Parallel()
	s, _ := newTestServer(t, Options{Commands: []Command{{Path: "ai add", Short: "Add or update an AI provider", Runnable: true}}})
	h := s.Handler()
	c := signIn(t, s, h)
	rec := do(t, h, http.MethodGet, "/api/v1/palette", c, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("palette = %d %s", rec.Code, rec.Body)
	}
	var items []paletteItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	cli := map[string]paletteItem{}
	for _, it := range items {
		if it.Group == "CLI commands" {
			cli[it.Title] = it
		}
	}
	if it := cli["hangar ai add"]; it.Href != "/settings/ai" || it.Keywords != "Add or update an AI provider" || !it.SearchOnly {
		t.Errorf("ai add = %+v", it)
	}
	if it := cli["hangar down"]; it.Href != "/labs" { // no lab yet, so the labs list
		t.Errorf("down = %+v", it)
	}
	for _, exempt := range []string{"hangar ui", "hangar completion zsh", "hangar daemon run"} {
		if _, ok := cli[exempt]; ok {
			t.Errorf("palette lists %s, which has no page", exempt)
		}
	}
	want := 0
	for _, f := range CLIParity {
		if f.Exempt == "" {
			want++
		}
	}
	if len(cli) != want {
		t.Errorf("palette has %d CLI commands, want %d", len(cli), want)
	}
}
