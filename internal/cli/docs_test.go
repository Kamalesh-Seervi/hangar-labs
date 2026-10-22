package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/catalog"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
)

func TestDocsGeneration(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HANGAR_HOME": t.TempDir()}
	dir := t.TempDir()
	stale := filepath.Join(dir, "hangar_removed.md")
	if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := runCLI(t, env, "docs", "markdown", "--dir", dir); r.code != 0 {
		t.Fatalf("docs markdown = %+v", r)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("pages of removed commands must be deleted")
	}
	for _, page := range []string{"hangar.md", "hangar_up.md", "hangar_iac_plan.md"} {
		if _, err := os.Stat(filepath.Join(dir, page)); err != nil {
			t.Errorf("missing %s: %v", page, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "hangar_docs.md")); err == nil {
		t.Error("the hidden docs command must not be documented")
	}

	if r := runCLI(t, env, "docs", "catalog", "--dir", dir); r.code != 0 {
		t.Fatalf("docs catalog = %+v", r)
	}
	b, err := os.ReadFile(filepath.Join(dir, "catalog.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	c, err := module.Load(catalog.FS)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range c.Modules() {
		if !strings.Contains(doc, "\n### "+m.Name()+"\n") {
			t.Errorf("catalog.md lacks module %s", m.Name())
		}
	}
	for _, want := range []string{"| `base` (always) |", "(login: `hangar creds grafana`)", "`https://bao.<domain>/ui/`"} {
		if !strings.Contains(doc, want) {
			t.Errorf("catalog.md lacks %q", want)
		}
	}
}
