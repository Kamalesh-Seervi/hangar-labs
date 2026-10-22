package lab

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/store"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "hangar.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewStore(db)
}

func TestLabRecords(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	if _, err := s.Get(ctx, "dev"); !errdefs.IsNotFound(err) {
		t.Fatalf("missing lab err = %v", err)
	}
	spec := blueprint.New("dev", "gitops")
	r := Record{Name: "dev", Spec: spec, Provider: "kind", ClusterName: "hangar-dev", Kubeconfig: "/k", HTTPPort: 8080, HTTPSPort: 8443, Status: StatusCreating}
	if err := s.Put(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, "dev", StatusReady, ""); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "dev")
	if err != nil || got.Status != StatusReady || got.HTTPSPort != 8443 || got.Spec.Spec.Profiles[0] != "gitops" || got.CreatedAt.IsZero() {
		t.Fatalf("got = %+v, %v", got, err)
	}
	created := got.CreatedAt
	r.Status = StatusDegraded
	if err := s.Put(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, "dev"); !got.CreatedAt.Equal(created) {
		t.Fatal("updates must keep the creation time")
	}

	if err := s.PutModule(ctx, "dev", ModuleRecord{Module: "argocd", Version: "10.10.5", ConfigHash: "abc", Status: ModuleInstalled}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutModule(ctx, "dev", ModuleRecord{Module: "argocd", Version: "10.10.6", ConfigHash: "def", Status: ModuleFailed, Message: "timeout"}); err != nil {
		t.Fatal(err)
	}
	mods, err := s.Modules(ctx, "dev")
	if err != nil || len(mods) != 1 || mods["argocd"].ConfigHash != "def" || mods["argocd"].Status != ModuleFailed {
		t.Fatalf("modules = %+v, %v", mods, err)
	}
	labs, _ := s.List(ctx)
	if len(labs) != 1 {
		t.Fatalf("list = %d", len(labs))
	}
	if err := s.Delete(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if mods, _ := s.Modules(ctx, "dev"); len(mods) != 0 {
		t.Fatal("module records must be deleted with their lab")
	}
	if err := s.SetStatus(ctx, "dev", StatusReady, ""); !errdefs.IsNotFound(err) {
		t.Fatalf("SetStatus on missing lab = %v", err)
	}
}

func TestFilesSeed(t *testing.T) {
	t.Parallel()
	f := Files{Dir: filepath.Join(t.TempDir(), "dev")}
	a, err := f.Seed()
	if err != nil || len(a) != 32 {
		t.Fatalf("seed = %d bytes, %v", len(a), err)
	}
	b, _ := f.Seed()
	if !bytes.Equal(a, b) {
		t.Fatal("the seed must be stable")
	}
	st, _ := os.Stat(filepath.Join(f.Dir, "seed"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("seed permissions = %v", st.Mode().Perm())
	}
	if f.Kubeconfig() != filepath.Join(f.Dir, "kubeconfig") {
		t.Fatal(f.Kubeconfig())
	}
	if err := f.Remove(); err != nil {
		t.Fatal(err)
	}
}
