// Package version exposes build metadata for the running hangar binary.
package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"sync"
)

// Populated at link time by GoReleaser / the Makefile, e.g.
// -X github.com/Kamalesh-Seervi/hanger-labs/internal/version.version=v0.1.0
var (
	version = ""
	commit  = ""
	date    = ""
)

// Info describes the running binary.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Date      string `json:"date"`
	GoVersion string `json:"goVersion"`
	Platform  string `json:"platform"`
	Modified  bool   `json:"modified,omitempty"`
}

var cached = sync.OnceValue(func() Info {
	return resolve(version, commit, date, debug.ReadBuildInfo)
})

// Get returns build information, falling back to the module build info that
// the Go toolchain embeds when hangar is installed with `go install`.
func Get() Info { return cached() }

// ShortCommit returns an abbreviated commit hash suitable for display.
func (i Info) ShortCommit() string {
	const n = 12
	if len(i.Commit) > n {
		return i.Commit[:n]
	}
	return i.Commit
}

func (i Info) String() string {
	dirty := ""
	if i.Modified {
		dirty = ", modified"
	}
	return fmt.Sprintf("hangar %s (commit %s%s, built %s, %s, %s)",
		i.Version, i.ShortCommit(), dirty, i.Date, i.GoVersion, i.Platform)
}

func resolve(v, c, d string, read func() (*debug.BuildInfo, bool)) Info {
	info := Info{
		Version:   v,
		Commit:    c,
		Date:      d,
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}
	if bi, ok := read(); ok && bi != nil {
		if info.Version == "" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			info.Version = bi.Main.Version
		}
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if info.Commit == "" {
					info.Commit = s.Value
				}
			case "vcs.time":
				if info.Date == "" {
					info.Date = s.Value
				}
			case "vcs.modified":
				info.Modified = s.Value == "true"
			}
		}
	}
	if info.Version == "" {
		info.Version = "dev"
	}
	if info.Commit == "" {
		info.Commit = "unknown"
	}
	if info.Date == "" {
		info.Date = "unknown"
	}
	return info
}
