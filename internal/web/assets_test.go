package web

import (
	"io/fs"
	"path"
	"strings"
	"testing"
)

// TestAssetBudget keeps the dashboard quick to load over a cold cache:
// what the browser fetches is measured as sent, gzipped where that helps.
func TestAssetBudget(t *testing.T) {
	t.Parallel()
	a, err := loadAssets()
	if err != nil {
		t.Fatal(err)
	}
	const (
		codeBudget = 64 << 10  // all CSS and JavaScript
		fontBudget = 200 << 10 // all WOFF2 subsets; browsers fetch only those in use
	)
	var code, fonts int
	for name, url := range a.urls {
		as := a.byURL[url]
		sent := len(as.data)
		if as.gz != nil {
			sent = len(as.gz)
		}
		switch path.Ext(name) {
		case ".css", ".js":
			code += sent
			if as.gz == nil && len(as.data) > 1024 {
				t.Errorf("%s is served uncompressed", name)
			}
		case ".woff2":
			fonts += sent
		}
	}
	if code > codeBudget {
		t.Errorf("CSS and JavaScript weigh %d KiB gzipped, over the %d KiB budget", code>>10, codeBudget>>10)
	}
	if fonts > fontBudget {
		t.Errorf("fonts weigh %d KiB, over the %d KiB budget", fonts>>10, fontBudget>>10)
	}
	t.Logf("CSS+JS %d KiB gzipped, fonts %d KiB", code>>10, fonts>>10)
}

// TestCSPAllowsWhatTheAssetsUse catches a policy that silently blocks the
// dashboard's own fonts or images.
func TestCSPAllowsWhatTheAssetsUse(t *testing.T) {
	t.Parallel()
	var css strings.Builder
	err := fs.WalkDir(staticFS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".css" {
			return err
		}
		b, err := staticFS.ReadFile(p)
		css.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for use, directive := range map[string]string{
		"@font-face":   "font-src 'self'",
		`url("data:`:   "img-src 'self' data:",
		"url(\"fonts/": "font-src 'self'",
	} {
		if strings.Contains(css.String(), use) && !strings.Contains(csp, directive) {
			t.Errorf("the stylesheets use %s but the CSP lacks %q", use, directive)
		}
	}
}
