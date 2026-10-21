package version

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestResolve(t *testing.T) {
	t.Parallel()

	buildInfo := func(mainVersion string, settings ...debug.BuildSetting) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Main: debug.Module{Version: mainVersion}, Settings: settings}, true
		}
	}
	noBuildInfo := func() (*debug.BuildInfo, bool) { return nil, false }

	tests := []struct {
		name             string
		v, c, d          string
		read             func() (*debug.BuildInfo, bool)
		wantVersion      string
		wantCommit       string
		wantDate         string
		wantModified     bool
		wantShortCommits string
	}{
		{
			name: "ldflags win over build info",
			v:    "v1.2.3", c: "0123456789abcdef0123", d: "2026-01-01T00:00:00Z",
			read:        buildInfo("v9.9.9", debug.BuildSetting{Key: "vcs.revision", Value: "ffff"}),
			wantVersion: "v1.2.3", wantCommit: "0123456789abcdef0123", wantDate: "2026-01-01T00:00:00Z",
			wantShortCommits: "0123456789ab",
		},
		{
			name: "falls back to module build info",
			read: buildInfo("v0.4.0",
				debug.BuildSetting{Key: "vcs.revision", Value: "abc"},
				debug.BuildSetting{Key: "vcs.time", Value: "2026-02-02T00:00:00Z"},
				debug.BuildSetting{Key: "vcs.modified", Value: "true"}),
			wantVersion: "v0.4.0", wantCommit: "abc", wantDate: "2026-02-02T00:00:00Z", wantModified: true,
			wantShortCommits: "abc",
		},
		{
			name:        "devel builds report dev",
			read:        buildInfo("(devel)"),
			wantVersion: "dev", wantCommit: "unknown", wantDate: "unknown", wantShortCommits: "unknown",
		},
		{
			name:        "no build info",
			read:        noBuildInfo,
			wantVersion: "dev", wantCommit: "unknown", wantDate: "unknown", wantShortCommits: "unknown",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := resolve(tt.v, tt.c, tt.d, tt.read)
			if got.Version != tt.wantVersion || got.Commit != tt.wantCommit || got.Date != tt.wantDate || got.Modified != tt.wantModified {
				t.Fatalf("resolve() = %+v", got)
			}
			if got.ShortCommit() != tt.wantShortCommits {
				t.Fatalf("ShortCommit() = %q, want %q", got.ShortCommit(), tt.wantShortCommits)
			}
			if got.GoVersion == "" || !strings.Contains(got.Platform, "/") {
				t.Fatalf("missing runtime fields: %+v", got)
			}
			if !strings.HasPrefix(got.String(), "hangar "+tt.wantVersion) {
				t.Fatalf("String() = %q", got.String())
			}
		})
	}
}
