// Package helmx wraps the Helm v4 SDK for hangar's module installers. It adds
// what a long-lived local lab needs on top of plain Helm: idempotent
// install-or-upgrade that skips unchanged releases, automatic recovery from
// releases stuck in pending or failed states, a local cache for pinned charts,
// and errors classified into hangar's taxonomy.
package helmx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart"
	"helm.sh/helm/v4/pkg/chart/loader"
	"helm.sh/helm/v4/pkg/cli"
	helmkube "helm.sh/helm/v4/pkg/kube"
	"helm.sh/helm/v4/pkg/registry"
	"helm.sh/helm/v4/pkg/release"
	rcommon "helm.sh/helm/v4/pkg/release/common"
	"helm.sh/helm/v4/pkg/storage/driver"
	"k8s.io/cli-runtime/pkg/genericclioptions"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/kube"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/telemetry"
)

// LabelConfigHash is a release label holding the hash of the chart reference
// and values that produced the release; equal hashes mean "nothing to do".
const LabelConfigHash = "hangar.dev/config-hash"

// DefaultTimeout bounds one install or upgrade including waiting.
const DefaultTimeout = 10 * time.Minute

const maxHistory = 5

// Chart identifies a chart.
type Chart struct {
	// Repo is an HTTP(S) chart repository URL. Leave empty for oci:// references and local paths.
	Repo string `json:"repo,omitempty"`
	// Name is the chart name within Repo, an oci:// reference, or a local path.
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

func (c Chart) String() string {
	ref := c.Name
	if c.Repo != "" {
		ref = strings.TrimSuffix(c.Repo, "/") + "/" + c.Name
	}
	if c.Version != "" {
		ref += "@" + c.Version
	}
	return ref
}

func (c Chart) isRemote() bool { return c.Repo != "" || registry.IsOCI(c.Name) }

// Request describes the desired state of one release.
type Request struct {
	ReleaseName string
	Namespace   string
	Chart       Chart
	Values      map[string]any
	// Wait blocks until all resources are ready (kstatus).
	Wait    bool
	Timeout time.Duration
}

// Release summarizes a release.
type Release struct {
	Name         string    `json:"name"`
	Namespace    string    `json:"namespace"`
	Revision     int       `json:"revision"`
	Status       string    `json:"status"`
	Chart        string    `json:"chart"`
	ChartVersion string    `json:"chartVersion"`
	AppVersion   string    `json:"appVersion,omitempty"`
	DeployedAt   time.Time `json:"deployedAt,omitzero"`
	ConfigHash   string    `json:"configHash,omitempty"`
}

// Outcome says what Apply did.
type Outcome string

// Apply outcomes.
const (
	OutcomeInstalled   Outcome = "installed"
	OutcomeUpgraded    Outcome = "upgraded"
	OutcomeUnchanged   Outcome = "unchanged"
	OutcomeReinstalled Outcome = "reinstalled"
)

// Options configures New.
type Options struct {
	Kubeconfig string
	Context    string
	// CacheDir holds downloaded charts and discovery caches.
	CacheDir string
	Log      *slog.Logger
}

// Client runs Helm actions against one cluster. It is safe for concurrent use
// on different releases.
type Client struct {
	newConfig func(namespace string) (*action.Configuration, error)
	cacheDir  string
	log       *slog.Logger

	locks sync.Map // chart cache key -> *sync.Mutex
}

// New returns a client for the cluster in the given kubeconfig.
func New(o Options) (*Client, error) {
	if o.CacheDir == "" {
		return nil, errors.New("helmx: Options.CacheDir is required")
	}
	if o.Log == nil {
		o.Log = telemetry.Discard()
	}
	rc, err := registry.NewClient(
		registry.ClientOptWriter(io.Discard),
		registry.ClientOptCredentialsFile(filepath.Join(o.CacheDir, "helm", "registry.json")),
	)
	if err != nil {
		return nil, fmt.Errorf("creating OCI registry client: %w", err)
	}
	kubeCache := filepath.Join(o.CacheDir, "kube")
	c := &Client{cacheDir: o.CacheDir, log: o.Log}
	c.newConfig = func(namespace string) (*action.Configuration, error) {
		flags := genericclioptions.NewConfigFlags(true)
		flags.KubeConfig = &o.Kubeconfig
		flags.Context = &o.Context
		flags.Namespace = &namespace
		flags.CacheDir = &kubeCache
		cfg := action.NewConfiguration(action.ConfigurationSetLogger(o.Log.Handler()))
		if err := cfg.Init(flags, namespace, "secret"); err != nil {
			return nil, fmt.Errorf("initializing Helm: %w", err)
		}
		cfg.RegistryClient = rc
		return cfg, nil
	}
	return c, nil
}

// NewWithConfig returns a client using a custom configuration factory (tests).
func NewWithConfig(newConfig func(namespace string) (*action.Configuration, error), cacheDir string, log *slog.Logger) *Client {
	if log == nil {
		log = telemetry.Discard()
	}
	return &Client{newConfig: newConfig, cacheDir: cacheDir, log: log}
}

// ConfigHash fingerprints a chart reference and values. Map key order does
// not matter (encoding/json sorts keys). The result fits a label value.
func ConfigHash(c Chart, values map[string]any) (string, error) {
	b, err := json.Marshal(struct {
		Chart  Chart          `json:"chart"`
		Values map[string]any `json:"values"`
	}{c, values})
	if err != nil {
		return "", fmt.Errorf("hashing values: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16]), nil
}

// Apply installs or upgrades a release so that it matches req. Unchanged
// releases are left alone; stuck or failed releases are repaired first.
func (c *Client) Apply(ctx context.Context, req Request) (Release, Outcome, error) {
	if req.ReleaseName == "" || req.Namespace == "" || req.Chart.Name == "" {
		return Release{}, "", errdefs.New(errdefs.KindInvalidArgument, "helm release name, namespace and chart are required")
	}
	if req.Timeout <= 0 {
		req.Timeout = DefaultTimeout
	}
	hash, err := ConfigHash(req.Chart, req.Values)
	if err != nil {
		return Release{}, "", err
	}
	cfg, err := c.newConfig(req.Namespace)
	if err != nil {
		return Release{}, "", classify(err)
	}

	latest, hasDeployed, err := history(cfg, req.ReleaseName)
	if err != nil {
		return Release{}, "", err
	}
	if latest == nil {
		return c.install(ctx, cfg, req, hash, OutcomeInstalled)
	}

	status := latest.Status
	switch {
	case status == string(rcommon.StatusDeployed) && latest.ConfigHash == hash:
		return *latest, OutcomeUnchanged, nil
	case !hasDeployed:
		// A first install failed or was interrupted: nothing worth keeping.
		c.log.Info("reinstalling release without a deployed revision", "release", req.ReleaseName, "status", status)
		if err := c.uninstall(cfg, req.ReleaseName, req.Timeout); err != nil {
			return Release{}, "", err
		}
		return c.install(ctx, cfg, req, hash, OutcomeReinstalled)
	case status == string(rcommon.StatusPendingUpgrade) || status == string(rcommon.StatusPendingRollback):
		// An upgrade was interrupted; return to the last deployed revision first.
		c.log.Info("rolling back interrupted release", "release", req.ReleaseName, "status", status)
		rb := action.NewRollback(cfg)
		rb.Timeout = req.Timeout
		rb.MaxHistory = maxHistory
		rb.ServerSideApply = "auto"
		if err := rb.Run(req.ReleaseName); err != nil {
			return Release{}, "", classify(fmt.Errorf("rolling back %s: %w", req.ReleaseName, err))
		}
	}
	return c.upgrade(ctx, cfg, req, hash)
}

func (c *Client) install(ctx context.Context, cfg *action.Configuration, req Request, hash string, outcome Outcome) (Release, Outcome, error) {
	inst := action.NewInstall(cfg)
	inst.ReleaseName = req.ReleaseName
	inst.Namespace = req.Namespace
	inst.CreateNamespace = true
	inst.Timeout = req.Timeout
	inst.WaitStrategy = waitStrategy(req.Wait)
	inst.RollbackOnFailure = true
	inst.ServerSideApply = true
	inst.ForceConflicts = true
	inst.TakeOwnership = true // adopt leftovers of an earlier, interrupted attempt
	inst.Labels = map[string]string{LabelConfigHash: hash}
	inst.Version = req.Chart.Version
	inst.RepoURL = req.Chart.Repo

	ch, err := c.loadChart(&inst.ChartPathOptions, req.Chart)
	if err != nil {
		return Release{}, "", err
	}
	rel, err := inst.RunWithContext(ctx, ch, req.Values)
	if err != nil {
		return Release{}, "", classify(fmt.Errorf("installing %s (%s): %w", req.ReleaseName, req.Chart, err))
	}
	r, err := summarize(rel)
	return r, outcome, err
}

func (c *Client) upgrade(ctx context.Context, cfg *action.Configuration, req Request, hash string) (Release, Outcome, error) {
	up := action.NewUpgrade(cfg)
	up.Namespace = req.Namespace
	up.Timeout = req.Timeout
	up.WaitStrategy = waitStrategy(req.Wait)
	up.RollbackOnFailure = true
	up.CleanupOnFail = true
	up.ServerSideApply = "true"
	up.ForceConflicts = true
	up.TakeOwnership = true
	up.ResetValues = true // values are always fully specified by hangar
	up.MaxHistory = maxHistory
	up.Labels = map[string]string{LabelConfigHash: hash}
	up.Version = req.Chart.Version
	up.RepoURL = req.Chart.Repo

	ch, err := c.loadChart(&up.ChartPathOptions, req.Chart)
	if err != nil {
		return Release{}, "", err
	}
	rel, err := up.RunWithContext(ctx, req.ReleaseName, ch, req.Values)
	if err != nil {
		return Release{}, "", classify(fmt.Errorf("upgrading %s (%s): %w", req.ReleaseName, req.Chart, err))
	}
	r, err := summarize(rel)
	return r, OutcomeUpgraded, err
}

// Status returns the latest revision of a release, or a KindNotFound error.
func (c *Client) Status(_ context.Context, name, namespace string) (Release, error) {
	cfg, err := c.newConfig(namespace)
	if err != nil {
		return Release{}, classify(err)
	}
	latest, _, err := history(cfg, name)
	if err != nil {
		return Release{}, err
	}
	if latest == nil {
		return Release{}, errdefs.Newf(errdefs.KindNotFound, "helm release %s/%s not found", namespace, name)
	}
	return *latest, nil
}

// Uninstall removes a release and waits for its resources to be deleted.
// Uninstalling a missing release is not an error.
func (c *Client) Uninstall(_ context.Context, name, namespace string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	cfg, err := c.newConfig(namespace)
	if err != nil {
		return classify(err)
	}
	return c.uninstall(cfg, name, timeout)
}

func (c *Client) uninstall(cfg *action.Configuration, name string, timeout time.Duration) error {
	un := action.NewUninstall(cfg)
	un.IgnoreNotFound = true
	un.KeepHistory = false
	un.Timeout = timeout
	un.WaitStrategy = helmkube.StatusWatcherStrategy
	un.DeletionPropagation = "background"
	if _, err := un.Run(name); err != nil && !errors.Is(err, driver.ErrReleaseNotFound) {
		return classify(fmt.Errorf("uninstalling %s: %w", name, err))
	}
	return nil
}

// history returns the latest revision and whether any revision is deployed.
func history(cfg *action.Configuration, name string) (*Release, bool, error) {
	revs, err := cfg.Releases.History(name)
	if errors.Is(err, driver.ErrReleaseNotFound) || (err == nil && len(revs) == 0) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, classify(fmt.Errorf("reading history of %s: %w", name, err))
	}
	var latest *Release
	deployed := false
	for _, rel := range revs {
		r, err := summarize(rel)
		if err != nil {
			return nil, false, err
		}
		if r.Status == string(rcommon.StatusDeployed) {
			deployed = true
		}
		if latest == nil || r.Revision > latest.Revision {
			latest = &r
		}
	}
	return latest, deployed, nil
}

func summarize(rel release.Releaser) (Release, error) {
	acc, err := release.NewAccessor(rel)
	if err != nil {
		return Release{}, fmt.Errorf("reading release: %w", err)
	}
	r := Release{
		Name: acc.Name(), Namespace: acc.Namespace(), Revision: acc.Version(),
		Status: acc.Status(), DeployedAt: acc.DeployedAt(), ConfigHash: acc.Labels()[LabelConfigHash],
	}
	if ch := acc.Chart(); ch != nil {
		if ca, err := chart.NewAccessor(ch); err == nil {
			meta := ca.MetadataAsMap() // keyed by Go field name
			r.Chart, _ = meta["Name"].(string)
			r.ChartVersion, _ = meta["Version"].(string)
			r.AppVersion, _ = meta["AppVersion"].(string)
		}
	}
	return r, nil
}

func waitStrategy(wait bool) helmkube.WaitStrategy {
	if wait {
		return helmkube.StatusWatcherStrategy
	}
	return helmkube.HookOnlyStrategy
}

// maxChartSize bounds chart archives copied into the cache.
const maxChartSize = 64 << 20

// loadChart loads a chart, serving pinned remote charts from the local cache.
func (c *Client) loadChart(opts *action.ChartPathOptions, ref Chart) (chart.Charter, error) {
	if !ref.isRemote() || ref.Version == "" {
		path, err := c.locate(opts, ref)
		if err != nil {
			return nil, err
		}
		return load(path, ref)
	}
	cached := filepath.Join(c.cacheDir, "helm", "charts", cacheKey(ref), filepath.Base(ref.Name)+"-"+ref.Version+".tgz")

	mu, _ := c.locks.LoadOrStore(cached, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()

	if _, err := os.Stat(cached); err == nil {
		ch, err := load(cached, ref)
		if err == nil {
			return ch, nil
		}
		c.log.Warn("discarding unreadable cached chart", "path", cached, "err", err)
		_ = os.Remove(cached)
	}
	path, err := c.locate(opts, ref)
	if err != nil {
		return nil, err
	}
	ch, err := load(path, ref)
	if err != nil {
		return nil, err
	}
	if err := copyToCache(path, cached); err != nil {
		c.log.Warn("could not cache chart", "chart", ref.String(), "err", err) // only an optimization
	}
	return ch, nil
}

func (c *Client) locate(opts *action.ChartPathOptions, ref Chart) (string, error) {
	settings := cli.New()
	helmDir := filepath.Join(c.cacheDir, "helm")
	settings.RepositoryConfig = filepath.Join(helmDir, "repositories.yaml")
	settings.RepositoryCache = filepath.Join(helmDir, "repository")
	settings.ContentCache = filepath.Join(helmDir, "content")
	settings.RegistryConfig = filepath.Join(helmDir, "registry.json")
	if err := os.MkdirAll(settings.RepositoryCache, 0o750); err != nil {
		return "", err
	}
	path, err := opts.LocateChart(ref.Name, settings)
	if err != nil {
		return "", errdefs.WithHint(classify(fmt.Errorf("locating chart %s: %w", ref, err)),
			"check network access to the chart repository; charts are cached after the first download")
	}
	return path, nil
}

func load(path string, ref Chart) (chart.Charter, error) {
	ch, err := loader.Load(path)
	if err != nil {
		return nil, errdefs.Wrap(errdefs.KindInvalidArgument, fmt.Errorf("loading chart %s: %w", ref, err))
	}
	return ch, nil
}

func copyToCache(src, dst string) error {
	f, err := os.Open(src) //nolint:gosec // a chart archive Helm just downloaded
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxChartSize+1))
	if err != nil {
		return err
	}
	if len(data) > maxChartSize {
		return fmt.Errorf("chart archive larger than %d bytes", maxChartSize)
	}
	return fsutil.WriteFileAtomic(dst, data, 0o644) //nolint:gosec // charts are public artifacts
}

func cacheKey(ref Chart) string {
	src := ref.Repo
	if src == "" {
		src = ref.Name
	}
	sum := sha256.Sum256([]byte(src))
	return hex.EncodeToString(sum[:8])
}

// classify maps Helm errors onto hangar's error kinds.
func classify(err error) error {
	if err == nil {
		return nil
	}
	err = kube.Classify(err)
	if errdefs.KindOf(err) != errdefs.KindUnknown {
		return err
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "another operation (install/upgrade/rollback) is in progress"):
		return errdefs.Wrap(errdefs.KindConflict, err)
	case containsAny(msg, "not found in", "no chart version found", "chart not found"):
		return errdefs.Wrap(errdefs.KindNotFound, err)
	case containsAny(msg, "context deadline exceeded", "timed out waiting"):
		return errdefs.Wrap(errdefs.KindDeadlineExceeded, err)
	default:
		return err
	}
}

func containsAny(s string, subs ...string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}
