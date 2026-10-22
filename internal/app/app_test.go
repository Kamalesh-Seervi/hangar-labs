package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/telemetry"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	root := t.TempDir()
	paths := config.Paths{ConfigDir: root, StateDir: filepath.Join(root, "state"), CacheDir: filepath.Join(root, "cache")}
	return New(paths, config.Default(), telemetry.Discard(), func(string) string { return "" })
}

func TestServicesAreLazyAndShared(t *testing.T) {
	t.Parallel()
	a := newTestApp(t)
	if _, err := os.Stat(a.Paths.StateDir); !os.IsNotExist(err) {
		t.Fatal("nothing may be created before first use")
	}
	ctx := t.Context()
	r1, err := a.Jobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := a.Jobs(ctx)
	db1, _ := a.DB(ctx)
	db2, _ := a.DB(ctx)
	if r1 != r2 || db1 != db2 {
		t.Fatal("services must be singletons")
	}
	job, err := r1.Run(ctx, jobs.Spec{Kind: "noop"}, func(context.Context, *jobs.Reporter) error { return nil })
	if err != nil || job.Status != jobs.StatusSucceeded {
		t.Fatalf("job = %+v, %v", job, err)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal("Close must be idempotent")
	}
	if _, err := a.DB(ctx); err == nil {
		t.Fatal("DB after Close must fail")
	}
}

func TestCloseWithoutUseIsNoop(t *testing.T) {
	t.Parallel()
	a := newTestApp(t)
	if err := a.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}
