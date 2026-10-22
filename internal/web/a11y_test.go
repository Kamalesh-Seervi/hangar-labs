package web

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
)

// TestRenderedMarkup renders every page and form and checks what a screen
// reader or keyboard user needs (every control, link and image has a name,
// labels point at real controls, ids are unique and dialogs are titled),
// and that htmx swaps every response a page asks for.
func TestRenderedMarkup(t *testing.T) {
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
	// Two saves leave a backup, so the config editor lists one.
	for _, level := range []string{"debug", "info"} {
		if _, err := a.ConfigStore().Update(func(c *config.Config) error { c.Log.Level = level; return nil }); err != nil {
			t.Fatal(err)
		}
	}

	pages := map[string]bool{"/": true}
	for _, f := range CLIParity {
		if f.Page != "" {
			pages[f.PageFor("dev")] = true
		}
	}
	for _, p := range []string{
		"/labs/dev/modules", "/labs/dev/topology", "/labs/dev/blueprint", "/labs/dev/problems", "/labs/dev/jobs", "/labs/dev/settings",
		"/labs/dev/destroy", "/mcp?tab=tools", "/mcp?tab=activity", "/console", "/catalog/cert-manager",
		"/settings/ai/new", "/settings/notifications/new", "/settings/clusters/new", "/mcp/servers/new", "/cloudrun/deploy", "/settings/git/new",
	} {
		pages[p] = true
	}
	for _, p := range slices.Sorted(maps.Keys(pages)) {
		rec := do(t, h, http.MethodGet, p, c, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", p, rec.Code)
			continue
		}
		checkMarkup(t, p, rec.Body.String())
	}
	rec := do(t, h, http.MethodGet, "/login", nil, nil)
	checkMarkup(t, "/login", rec.Body.String())
}

func checkMarkup(t *testing.T, page, body string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("%s: %v", page, err)
	}
	ids := map[string]int{}
	labelled := map[string]bool{}
	var all []*html.Node
	var collect func(n *html.Node)
	collect = func(n *html.Node) {
		if n.Type == html.ElementNode {
			all = append(all, n)
			if id := attr(n, "id"); id != "" {
				ids[id]++
			}
			if n.Data == "label" && attr(n, "for") != "" {
				labelled[attr(n, "for")] = true
			}
		}
		// <template> content is parsed into a separate fragment.
		for k := n.FirstChild; k != nil; k = k.NextSibling {
			collect(k)
		}
	}
	collect(doc)

	for id, n := range ids {
		if n > 1 {
			t.Errorf("%s: id %q is used %d times", page, id, n)
		}
	}
	for id := range labelled {
		if ids[id] == 0 {
			t.Errorf("%s: <label for=%q> points at nothing", page, id)
		}
	}
	for _, n := range all {
		if inTemplate(n) {
			continue
		}
		named := attr(n, "aria-label") != "" || attr(n, "aria-labelledby") != "" || attr(n, "title") != ""
		if ref := attr(n, "aria-labelledby"); ref != "" {
			for _, id := range strings.Fields(ref) {
				if ids[id] == 0 {
					t.Errorf("%s: aria-labelledby=%q points at nothing", page, id)
				}
			}
		}
		switch n.Data {
		case "input", "select", "textarea":
			switch attr(n, "type") {
			case "hidden", "submit", "button", "reset":
				continue
			}
			if !named && !labelled[attr(n, "id")] && !hasAncestor(n, "label") {
				t.Errorf("%s: %s name=%q has no label", page, n.Data, attr(n, "name"))
			}
		case "button", "summary":
			if !named && accessibleText(n) == "" {
				t.Errorf("%s: <%s class=%q> has no name", page, n.Data, attr(n, "class"))
			}
		case "a":
			if attr(n, "href") != "" && !named && accessibleText(n) == "" {
				t.Errorf("%s: link to %s has no name", page, attr(n, "href"))
			}
		case "img":
			if !hasAttr(n, "alt") {
				t.Errorf("%s: image %s has no alt", page, attr(n, "src"))
			}
		case "dialog":
			if !named {
				t.Errorf("%s: dialog id=%q has no title", page, attr(n, "id"))
			}
		}
		checkSwap(t, page, n)
		checkScrollBody(t, page, n)
	}
}

// checkScrollBody keeps long dialogs scrollable. The stylesheet limits a
// dialog's height and lets its .modal-body scroll, which only works when
// the body is a child of the dialog or of a form that is; anything else in
// between grows past the screen, as an attach form with 100 kubeconfig
// contexts once did.
func checkScrollBody(t *testing.T, page string, n *html.Node) {
	t.Helper()
	if !hasClass(n, "modal-body") {
		return
	}
	p := n.Parent
	if p != nil && p.Data == "form" {
		p = p.Parent
	}
	if p == nil || p.Data != "dialog" {
		t.Errorf("%s: a .modal-body must sit directly in its <dialog>, or in a <form> that does, to scroll", page)
	}
}

func hasClass(n *html.Node, class string) bool {
	return n.Type == html.ElementNode && slices.Contains(strings.Fields(attr(n, "class")), class)
}

// checkSwap catches a request whose response htmx would drop: an element
// inherits hx-swap="none" from its form unless it sets its own hx-swap,
// which once left the lab wizard's estimate stuck on "Estimating…".
func checkSwap(t *testing.T, page string, n *html.Node) {
	t.Helper()
	requests := false
	for _, verb := range []string{"hx-get", "hx-post", "hx-put", "hx-patch", "hx-delete"} {
		requests = requests || hasAttr(n, verb)
	}
	if !requests || hasAttr(n, "hx-swap") {
		return
	}
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Type != html.ElementNode || !hasAttr(p, "hx-swap") {
			continue
		}
		if attr(p, "hx-swap") == "none" && !strings.Contains(attr(p, "hx-disinherit"), "hx-swap") && attr(p, "hx-disinherit") != "*" {
			t.Errorf("%s: <%s class=%q> inherits hx-swap=none from <%s>; give it its own hx-swap", page, n.Data, attr(n, "class"), p.Data)
		}
		return
	}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func hasAncestor(n *html.Node, tag string) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Type == html.ElementNode && p.Data == tag {
			return true
		}
	}
	return false
}

func inTemplate(n *html.Node) bool { return hasAncestor(n, "template") }

// accessibleText is the text a screen reader reads for n: its text and
// image alternatives, skipping aria-hidden parts.
func accessibleText(n *html.Node) string {
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			b.WriteString(n.Data)
		case html.ElementNode:
			if attr(n, "aria-hidden") == "true" {
				return
			}
			if n.Data == "img" {
				b.WriteString(attr(n, "alt"))
			}
			if l := attr(n, "aria-label"); l != "" {
				b.WriteString(l)
				return
			}
		default: // comments and the like say nothing
		}
		for k := n.FirstChild; k != nil; k = k.NextSibling {
			walk(k)
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}
