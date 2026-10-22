package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/githost"
)

// NewLabInput describes a new lab, like `hangar init` flags. Zero values
// select the defaults.
type NewLabInput struct {
	Name              string
	Description       string
	Provider          blueprint.Provider
	Profiles          []string
	ControlPlanes     int
	Workers           int
	WorkersSet        bool
	Domain            string
	HTTPPort          int
	HTTPSPort         int
	KubernetesVersion string
	Modules           map[string]blueprint.ModuleConfig
	BudgetCPUs        int
	BudgetMemory      string
	// Git chooses where Argo CD reads repositories from (default Gitea).
	Git blueprint.Git
}

// BlueprintEstimate is what a blueprint installs and requests.
type BlueprintEstimate struct {
	Modules []string `json:"modules"`
	// CPUMillis and MemoryBytes are the modules' steady-state requests.
	CPUMillis   int64 `json:"cpuMillis"`
	MemoryBytes int64 `json:"memoryBytes"`
}

// NewBlueprint builds and validates a lab blueprint from input.
func (a *App) NewBlueprint(in NewLabInput) (blueprint.Lab, BlueprintEstimate, error) {
	lab := blueprint.New(strings.TrimSpace(in.Name), in.Profiles...)
	lab.Metadata.Description = strings.TrimSpace(in.Description)
	if in.Provider != "" {
		lab.Spec.Provider = in.Provider
	}
	if in.ControlPlanes > 0 {
		lab.Spec.Nodes.ControlPlanes = in.ControlPlanes
	}
	if in.WorkersSet {
		lab.Spec.Nodes.Workers = in.Workers
	}
	if lab.Spec.Provider == blueprint.ProviderCRC {
		lab.Spec.Nodes.Workers = 0
	}
	if d := strings.TrimSpace(in.Domain); d != "" {
		lab.Spec.Domain = d
	}
	lab.Spec.Ports = blueprint.Ports{HTTP: in.HTTPPort, HTTPS: in.HTTPSPort}
	lab.Spec.KubernetesVersion = strings.TrimSpace(in.KubernetesVersion)
	if len(in.Modules) > 0 {
		lab.Spec.Modules = in.Modules
	}
	lab.Spec.Budget = blueprint.Budget{CPUs: in.BudgetCPUs, Memory: strings.TrimSpace(in.BudgetMemory)}
	lab.Spec.Git = cleanGit(in.Git)
	if err := lab.Validate(); err != nil {
		return blueprint.Lab{}, BlueprintEstimate{}, errdefs.Wrap(errdefs.KindInvalidArgument, err)
	}
	est, err := a.EstimateBlueprint(&lab)
	return lab, est, err
}

// EstimateBlueprint resolves a blueprint's modules against the catalog.
func (a *App) EstimateBlueprint(lab *blueprint.Lab) (BlueprintEstimate, error) {
	c, err := a.Catalog()
	if err != nil {
		return BlueprintEstimate{}, err
	}
	sel, err := c.Resolve(lab)
	if err != nil {
		return BlueprintEstimate{}, err
	}
	cpu, mem := sel.Requests()
	return BlueprintEstimate{Modules: sel.Names(), CPUMillis: cpu, MemoryBytes: mem}, nil
}

// ParseBlueprint parses, validates and resolves a blueprint file's content.
func (a *App) ParseBlueprint(data []byte) (blueprint.Lab, BlueprintEstimate, error) {
	lab, err := blueprint.Parse(data)
	if err != nil {
		return blueprint.Lab{}, BlueprintEstimate{}, err
	}
	est, err := a.EstimateBlueprint(&lab)
	return lab, est, err
}

// DefaultLabDir is where the dashboard puts new labs' blueprints.
func (a *App) DefaultLabDir(name string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(a.Paths.StateDir, "labs", name)
	}
	return filepath.Join(home, "hangar-labs", name)
}

// BlueprintFile reads a blueprint and identifies its content for
// optimistic concurrency.
func (a *App) BlueprintFile(path string) (data []byte, hash string, err error) {
	path, err = cleanBlueprintPath(path)
	if err != nil {
		return nil, "", err
	}
	data, err = os.ReadFile(path) //nolint:gosec // a lab blueprint the user chose
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "blueprint %s does not exist", path), "recreate it from the lab's settings or with 'hangar init'")
	}
	if err != nil {
		return nil, "", err
	}
	return data, hashBytes(data), nil
}

// WriteBlueprint writes a new blueprint file. An existing file is
// overwritten only with overwrite set, after a backup.
func (a *App) WriteBlueprint(path string, lab blueprint.Lab, overwrite bool) error {
	path, err := cleanBlueprintPath(path)
	if err != nil {
		return err
	}
	data, err := blueprint.Marshal(lab)
	if err != nil {
		return err
	}
	old, err := os.ReadFile(path) //nolint:gosec // a lab blueprint the user chose
	switch {
	case err == nil && !overwrite:
		return errdefs.WithHint(errdefs.Newf(errdefs.KindAlreadyExists, "%s already exists", path), "choose another directory, or overwrite it")
	case err == nil:
		if err := a.blueprintBackups(lab.Metadata.Name).save(old); err != nil {
			return fmt.Errorf("backing up %s: %w", path, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // a project directory, like 'hangar init' creates
		return err
	}
	return fsutil.WriteFileAtomic(path, data, 0o644) //nolint:gosec // blueprints hold no secrets and are meant to be committed
}

// SaveBlueprintFile replaces a lab's blueprint with data after validating
// it, if the file still has the content identified by expectHash. Comments
// and formatting are kept; the previous file is backed up.
func (a *App) SaveBlueprintFile(path string, data []byte, expectHash string) (blueprint.Lab, error) {
	path, err := cleanBlueprintPath(path)
	if err != nil {
		return blueprint.Lab{}, err
	}
	lab, _, err := a.ParseBlueprint(data)
	if err != nil {
		return blueprint.Lab{}, err
	}
	cur, err := os.ReadFile(path) //nolint:gosec // a lab blueprint the user chose
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return blueprint.Lab{}, err
	}
	if err == nil && hashBytes(cur) != expectHash {
		return blueprint.Lab{}, errdefs.WithHint(errdefs.Wrap(errdefs.KindConflict, ErrBlueprintConflict),
			"reload to see the current file, then apply your change again")
	}
	if !bytes.HasSuffix(data, []byte("\n")) {
		data = append(slices.Clone(data), '\n')
	}
	if err == nil && !bytes.Equal(cur, data) {
		if err := a.blueprintBackups(lab.Metadata.Name).save(cur); err != nil {
			return blueprint.Lab{}, fmt.Errorf("backing up %s: %w", path, err)
		}
	}
	if err := fsutil.WriteFileAtomic(path, data, 0o644); err != nil { //nolint:gosec // blueprints hold no secrets
		return blueprint.Lab{}, err
	}
	return lab, nil
}

// ErrBlueprintConflict reports that a blueprint changed since it was opened.
var ErrBlueprintConflict = errors.New("the blueprint changed since you opened it")

// BlueprintBackups lists saved copies of a lab's blueprint, newest first.
func (a *App) BlueprintBackups(lab string) ([]Backup, error) { return a.blueprintBackups(lab).list() }

// BlueprintBackup returns a saved copy of a lab's blueprint.
func (a *App) BlueprintBackup(lab, name string) ([]byte, error) {
	return a.blueprintBackups(lab).read(name)
}

func (a *App) blueprintBackups(lab string) backups {
	return backups{dir: filepath.Join(a.Paths.StateDir, "backups", "labs", filepath.Base(lab)), prefix: "hangar-", suffix: ".yaml", keep: 20, now: time.Now}
}

// cleanBlueprintPath makes a blueprint path absolute and checks that it
// names a YAML file.
func cleanBlueprintPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errdefs.New(errdefs.KindInvalidArgument, "a blueprint path is required")
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[2:])
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if ext := filepath.Ext(abs); ext != ".yaml" && ext != ".yml" {
		return "", errdefs.WithHint(errdefs.Newf(errdefs.KindInvalidArgument, "%s is not a YAML file", abs), "blueprints are named like hangar.yaml")
	}
	return abs, nil
}

func hashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// cleanGit keeps a new blueprint's Git source minimal: Gitea, the default,
// is omitted, as is github.com's URL; blank repository lines are dropped.
func cleanGit(g blueprint.Git) blueprint.Git {
	switch g.Provider {
	case blueprint.GitGitHub:
	case "", blueprint.GitGitea:
		// url and repos stay, so validation explains they need GitHub.
		return blueprint.Git{URL: strings.TrimSpace(g.URL), Repos: nonEmpty(g.Repos)}
	default:
		return g
	}
	out := blueprint.Git{Provider: blueprint.GitGitHub, URL: strings.TrimSpace(g.URL), Repos: nonEmpty(g.Repos)}
	if web, err := githost.NormalizeWeb(out.URL); err == nil {
		out.URL = web
		if web == githost.DefaultWeb {
			out.URL = ""
		}
	}
	return out
}

// nonEmpty drops blank entries; nil when none are left, so an empty list
// is omitted from YAML.
func nonEmpty(list []string) []string {
	var out []string
	for _, s := range list {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
