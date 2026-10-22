package daemon

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/execx"
)

// Service manages hangar's per-user service unit.
type Service interface {
	// Manager names the service manager: "launchd" or "systemd".
	Manager() string
	// UnitPath is the unit file hangar writes.
	UnitPath() string
	// Install writes the unit and (re)starts the service.
	Install(ctx context.Context, spec Spec) error
	// Uninstall stops the service and removes the unit. Missing units are fine.
	Uninstall(ctx context.Context) error
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Status(ctx context.Context) (ServiceStatus, error)
}

// Spec is what the service runs.
type Spec struct {
	Executable string
	Args       []string
	Env        map[string]string
	// OutputFile receives stdout and stderr (launchd only; systemd uses the journal).
	OutputFile string
}

// ServiceStatus is the service manager's view of the unit.
type ServiceStatus struct {
	Manager   string `json:"manager"`
	Unit      string `json:"unit"`
	Installed bool   `json:"installed"`
	Loaded    bool   `json:"loaded"`
	Running   bool   `json:"running"`
	PID       int    `json:"pid,omitempty"`
	State     string `json:"state,omitempty"`
}

// Unit identifiers.
const (
	LaunchdLabel = "dev.hangar.daemon"
	SystemdUnit  = "hangar.service"
)

// ServiceOptions locate the unit files.
type ServiceOptions struct {
	GOOS string
	Home string
	// ConfigHome is $XDG_CONFIG_HOME (default ~/.config); systemd only.
	ConfigHome string
	UID        int
	Run        execx.Runner
}

// NewService returns the service manager of the operating system.
func NewService(o ServiceOptions) (Service, error) {
	switch o.GOOS {
	case "darwin":
		return &launchd{home: o.Home, uid: o.UID, run: o.Run}, nil
	case "linux":
		dir := o.ConfigHome
		if dir == "" {
			dir = filepath.Join(o.Home, ".config")
		}
		return &systemd{dir: filepath.Join(dir, "systemd", "user"), run: o.Run}, nil
	default:
		return nil, errdefs.Newf(errdefs.KindNotImplemented, "running hangar as a service is not supported on %s", o.GOOS)
	}
}

// capturedEnv are variables a service needs but would not inherit: they
// decide where hangar keeps state and how it reaches the container engine,
// the network and clusters. Any HANGAR_* variable is kept as well.
var capturedEnv = []string{
	"PATH",
	"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
	"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY",
	"CONTAINER_HOST", "CONTAINER_CONNECTION", "CONTAINERS_CONF", "REGISTRY_AUTH_FILE", "KIND_EXPERIMENTAL_PROVIDER",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "KUBECONFIG", "CLOUDSDK_CONFIG",
}

// CaptureEnv picks the variables to record in the unit from environ (as
// returned by os.Environ). Variables that look like secrets are never
// written to unit files, and neither are values that span lines.
func CaptureEnv(environ []string) map[string]string {
	out := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || v == "" || strings.ContainsAny(v, "\r\n\x00") {
			continue
		}
		if (slices.Contains(capturedEnv, k) || strings.HasPrefix(k, "HANGAR_")) && !looksSecret(k) {
			out[k] = v
		}
	}
	return out
}

func looksSecret(key string) bool {
	k := strings.ToUpper(key)
	for _, s := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "APIKEY", "API_KEY", "CREDENTIAL", "PRIVATE"} {
		if strings.Contains(k, s) {
			return true
		}
	}
	return strings.HasSuffix(k, "_KEY")
}

// Executable returns the hangar binary a unit should run. It prefers the
// PATH entry when that is the running binary (Homebrew's bin/hangar symlink
// survives upgrades; the versioned path it points to does not). Binaries
// built by `go run` are refused: they are deleted when the command exits.
func Executable(lookPath func(string) (string, error)) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe := self
	if p, err := lookPath("hangar"); err == nil {
		if abs, err := filepath.Abs(p); err == nil && sameFile(abs, self) {
			exe = abs
		}
	}
	if strings.Contains(exe, string(filepath.Separator)+"go-build") {
		return "", errdefs.WithHint(errdefs.Newf(errdefs.KindFailedPrecondition, "%s is a temporary 'go run' build", exe),
			"install hangar first (brew install, or go install) and run that binary")
	}
	return exe, nil
}

func sameFile(a, b string) bool {
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	return err == nil && os.SameFile(sa, sb)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func notInstalled(s Service) error {
	return errdefs.WithHint(errdefs.Newf(errdefs.KindNotFound, "the hangar service is not installed (%s)", s.UnitPath()),
		"run 'hangar daemon install'")
}
