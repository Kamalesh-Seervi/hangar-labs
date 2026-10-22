// Package app wires hangar's long-lived services. Services are created lazily
// so lightweight commands (version, help, completion) stay instant and never
// touch the state directory.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/catalog"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/bus"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/config"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/container"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/doctor"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/engine"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/module"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/pki"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/provider/kind"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/registry"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/secrets"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/store"
)

// App holds configuration and lazily constructed services.
type App struct {
	Paths  config.Paths
	Log    *slog.Logger
	Getenv func(string) string

	cfg *ConfigStore

	mu         sync.Mutex
	db         *store.DB
	events     *bus.Bus[jobs.Event]
	runner     *jobs.Runner
	engineInfo *container.Info
	closed     bool

	egressOnce sync.Once
	egress     string

	modelsMu sync.Mutex
	models   map[string]modelsEntry // AI provider name -> cached model list

	forwards gcpForwards

	run execx.Runner // nil: execx.OS
}

// Option customizes New.
type Option func(*options)

type options struct {
	configFile string
	run        execx.Runner
}

// WithConfigFile sets the configuration file cfg was loaded from (default:
// the one in the configuration directory).
func WithConfigFile(path string) Option { return func(o *options) { o.configFile = path } }

// WithExec replaces the runner of external commands (keychain, security,
// container engine), for tests.
func WithExec(r execx.Runner) Option { return func(o *options) { o.run = r } }

// New returns an App. Nothing is opened until first use.
func New(paths config.Paths, cfg config.Config, log *slog.Logger, getenv func(string) string, opts ...Option) *App {
	if getenv == nil {
		getenv = os.Getenv
	}
	o := options{configFile: paths.ConfigFile()}
	for _, opt := range opts {
		opt(&o)
	}
	store := NewConfigStore(o.configFile, filepath.Join(paths.StateDir, "backups", "config"), cfg, getenv, log)
	return &App{Paths: paths, Log: log, Getenv: getenv, cfg: store, run: o.run}
}

// Config returns the current global configuration. It reflects changes made
// through ConfigStore and by other processes; callers must not modify its
// maps.
func (a *App) Config() config.Config { return a.cfg.Get() }

// ConfigStore returns the store that changes the global configuration.
func (a *App) ConfigStore() *ConfigStore { return a.cfg }

// Exec returns the runner for external commands.
func (a *App) Exec() execx.Runner {
	if a.run != nil {
		return a.run
	}
	return execx.OS{}
}

// Catalog returns the built-in module catalog.
func (a *App) Catalog() (*module.Catalog, error) { return loadCatalog() }

var loadCatalog = sync.OnceValues(func() (*module.Catalog, error) {
	c, err := module.Load(catalog.FS)
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindInternal, fmt.Errorf("built-in catalog is invalid (this is a bug): %w", err))
	}
	return c, nil
})

// CA loads (or on first use creates) the local certificate authority.
func (a *App) CA() (*pki.CA, error) {
	ca, created, err := pki.LoadOrCreate(filepath.Join(a.Paths.StateDir, "ca"), time.Now())
	if created {
		a.Log.Info("created the hangar CA", "path", ca.CertPath())
	}
	return ca, err
}

// Containers returns a detector for the local container engine.
func (a *App) Containers() *container.Detector {
	return &container.Detector{Run: a.Exec(), Getenv: a.Getenv, GOOS: goruntime.GOOS}
}

// containerEngine detects the running container engine once per process.
func (a *App) containerEngine(ctx context.Context) (container.Info, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.engineInfo != nil {
		return *a.engineInfo, nil
	}
	info, err := a.Containers().Require(ctx)
	if err != nil {
		return container.Info{}, err
	}
	if info.Engine == container.EnginePodman {
		a.isolatePodmanAuth()
	}
	a.engineInfo = &info
	return info, nil
}

// applyEgress decides (once per process) whether lab traffic should bypass a
// configured HTTP proxy. In direct mode hangar also stops inheriting the
// proxy for its own downloads and for the cluster nodes it creates.
func (a *App) applyEgress(ctx context.Context) string {
	a.egressOnce.Do(func() {
		mode, reason := registry.DetectEgress(ctx, a.Getenv, nil)
		a.egress = mode
		if mode == registry.EgressDirect && registry.ProxyConfigured(a.Getenv) {
			for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
				_ = os.Unsetenv(k)
			}
		}
		a.Log.Info("lab egress", "mode", mode, "reason", reason)
	})
	return a.egress
}

// isolatePodmanAuth points hangar's own podman pulls (node and registry
// images, all public) at an empty auth file. The podman remote client runs
// every credential helper in ~/.docker/config.json on each pull, so a single
// broken helper (say, gcloud without a login) makes all pulls fail. In-cluster
// pulls are unaffected, and a user-set REGISTRY_AUTH_FILE is respected.
func (a *App) isolatePodmanAuth() {
	if a.Getenv("REGISTRY_AUTH_FILE") != "" {
		return
	}
	path := filepath.Join(a.Paths.StateDir, "podman-auth.json")
	if _, err := os.Stat(path); err != nil {
		if err := fsutil.WriteFileAtomic(path, []byte("{}\n"), 0o600); err != nil {
			a.Log.Warn("could not create an isolated podman auth file", "err", err)
			return
		}
	}
	_ = os.Setenv("REGISTRY_AUTH_FILE", path)
	a.Log.Debug("isolated podman registry auth", "file", path)
}

// Secrets resolves secret references and manages keychain entries.
func (a *App) Secrets() *secrets.Store {
	return &secrets.Store{GOOS: goruntime.GOOS, Run: a.Exec(), Getenv: a.Getenv}
}

// Engine returns the lab reconciler wired to real providers and clusters.
func (a *App) Engine(ctx context.Context) (*engine.Engine, error) {
	db, err := a.DB(ctx)
	if err != nil {
		return nil, err
	}
	cat, err := a.Catalog()
	if err != nil {
		return nil, err
	}
	return engine.New(engine.Deps{
		Store:   lab.NewStore(db),
		Catalog: cat,
		Provider: func(p blueprint.Provider) (provider.Provider, error) {
			switch p {
			case blueprint.ProviderKind:
				info, err := a.containerEngine(ctx)
				if err != nil {
					return nil, err
				}
				p := kind.New(info.Engine, a.Exec(), a.Log)
				p.DirectEgress = a.applyEgress(ctx) == registry.EgressDirect
				return p, nil
			case blueprint.ProviderCRC:
				return nil, errdefs.WithHint(errdefs.New(errdefs.KindNotImplemented, "the OpenShift Local (crc) provider is not available yet"),
					"use provider: kind with the ocp-like profile for now")
			default:
				return nil, errdefs.Newf(errdefs.KindInvalidArgument, "unknown provider %q", p)
			}
		},
		Registries: registriesFunc(func(ctx context.Context) ([]provider.Mirror, error) {
			info, err := a.containerEngine(ctx)
			if err != nil {
				return nil, err
			}
			m := registry.New(info.Engine, a.Exec(), a.Log, a.Getenv)
			m.Egress = a.applyEgress(ctx)
			return m.Ensure(ctx)
		}),
		Connect:  engine.ConnectKube(a.Paths.CacheDir, a.Log),
		Fetcher:  &module.Fetcher{CacheDir: a.Paths.CacheDir},
		CA:       a.CA,
		Capacity: a.containerEngine,
		Paths:    a.Paths,
		Log:      a.Log,
		NoProxy:  noProxyHosts(),
		GitToken: func(ctx context.Context, host string) (string, error) {
			token, _, err := a.GitToken(ctx, host)
			return token, err
		},
	}), nil
}

// noProxyHosts are cluster-internal names that must never go through a proxy.
func noProxyHosts() []string {
	comps := registry.New(container.EngineDocker, nil, nil, nil).Components()
	hosts := make([]string, 0, 4+len(comps))
	hosts = append(hosts, ".svc", ".svc.cluster.local", ".cluster.local", ".localhost")
	for _, c := range comps {
		hosts = append(hosts, c.Name)
	}
	return hosts
}

type registriesFunc func(ctx context.Context) ([]provider.Mirror, error)

func (f registriesFunc) Ensure(ctx context.Context) ([]provider.Mirror, error) { return f(ctx) }

// Doctor returns a host checker wired to real services.
func (a *App) Doctor() *doctor.Doctor {
	return &doctor.Doctor{
		Detector:  a.Containers(),
		Exec:      a.Exec(),
		Paths:     a.Paths,
		UIAddress: a.Config().UI.Address,
		Getenv:    a.Getenv,
		StoreCheck: func(ctx context.Context) (int, error) {
			db, err := a.DB(ctx)
			if err != nil {
				return 0, err
			}
			return db.SchemaVersion(ctx)
		},
	}
}

var errClosed = errors.New("app is closed")

// DB opens the state database on first use.
func (a *App) DB(ctx context.Context) (*store.DB, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dbLocked(ctx)
}

func (a *App) dbLocked(ctx context.Context) (*store.DB, error) {
	if a.closed {
		return nil, errClosed
	}
	if a.db != nil {
		return a.db, nil
	}
	if err := a.Paths.Ensure(); err != nil {
		return nil, fmt.Errorf("creating hangar directories: %w", err)
	}
	db, err := store.Open(ctx, a.Paths.DBFile(), store.Options{})
	if err != nil {
		return nil, err
	}
	a.db = db
	return db, nil
}

// Events returns the in-process job event bus.
func (a *App) Events() *bus.Bus[jobs.Event] {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.events == nil {
		a.events = bus.New[jobs.Event]()
	}
	return a.events
}

// Jobs returns the job runner, recovering jobs orphaned by crashed processes
// the first time it is created.
func (a *App) Jobs(ctx context.Context) (*jobs.Runner, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runner != nil {
		return a.runner, nil
	}
	db, err := a.dbLocked(ctx)
	if err != nil {
		return nil, err
	}
	if a.events == nil {
		a.events = bus.New[jobs.Event]()
	}
	r, err := jobs.NewRunner(jobs.NewSQLStore(db), a.events, jobs.Options{RunDir: a.Paths.RunDir(), Logger: a.Log})
	if err != nil {
		return nil, err
	}
	if n, err := r.Recover(ctx); err != nil {
		a.Log.Warn("recovering interrupted jobs failed", "err", err)
	} else if n > 0 {
		a.Log.Info("marked jobs interrupted by a previous crash", "count", n)
	}
	a.runner = r
	return r, nil
}

// Close stops running jobs and releases resources. It is idempotent.
func (a *App) Close(ctx context.Context) error {
	// Before taking a.mu: forward sessions may need it to finish.
	a.stopForwards()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil
	}
	a.closed = true
	var errs []error
	if a.runner != nil {
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		errs = append(errs, a.runner.Shutdown(sctx))
		cancel()
	}
	errs = append(errs, a.closeMCPHub())
	if a.events != nil {
		a.events.Close()
	}
	if a.db != nil {
		errs = append(errs, a.db.CloseContext(ctx))
	}
	return errors.Join(errs...)
}
