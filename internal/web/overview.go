package web

import (
	"context"
	"net/http"
	"os/user"
	"strings"
	"time"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/aiops"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/jobs"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/lab"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/llm/providers"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/web/views"
)

// overviewPage is mission control: labs, problems, jobs and integrations
// at a glance.
func (s *Server) overviewPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := s.page(r, "Overview", "overview")
	cfg := s.app.Config()
	labs := s.labs(ctx)
	v := views.OverviewView{
		Greeting: greeting(time.Now()), Labs: s.labCards(ctx, labs, p.Ctx.Current), Approvals: p.Counts.Approvals,
		Notify: len(cfg.Notify.Channels), Targets: len(cfg.Targets), MCPServers: len(cfg.MCP.Servers),
	}
	v.Severity, v.Trend = s.severityCounts(ctx)
	if rows, err := s.problemRows(ctx, aiops.ListOptions{Active: true, Limit: 40}); err == nil {
		for i := range rows {
			row := &rows[i]
			v.Blips = append(v.Blips, views.Blip{ID: row.ID, Severity: row.Severity})
		}
		v.Problems = rows[:min(len(rows), 6)]
	}
	v.Jobs = s.jobRows(ctx, jobs.ListOptions{Limit: 8})
	if def, _, err := providers.Resolve(cfg.AI, ""); err == nil {
		v.DefaultProvider = def
	}
	for _, name := range sortedKeys(cfg.AI.Providers) {
		pc := cfg.AI.Providers[name]
		v.Providers = append(v.Providers, views.ProviderBadge{Name: name, Type: string(pc.Type), Model: pc.Model, Default: name == v.DefaultProvider})
	}
	for i := range labs {
		l := &labs[i]
		if l.Status != lab.StatusReady && l.Status != lab.StatusDegraded && l.Status != lab.StatusCreating {
			continue
		}
		v.Running++
		if est, err := s.app.EstimateBlueprint(&l.Spec); err == nil {
			v.Requested += est.MemoryBytes
		}
	}
	ectx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if info, err := s.app.EngineInfo(ectx); err == nil {
		v.Engine = strings.TrimSpace(string(info.Engine) + " " + info.ServerVersion)
		if info.Provider != "" && string(info.Provider) != string(info.Engine) {
			v.Engine += " · " + string(info.Provider)
		}
		v.EngineCPUs, v.EngineMemory = info.EffectiveResources()
	}
	s.render(w, r, http.StatusOK, views.OverviewPage(p, v))
}

func greeting(now time.Time) string {
	g := "Good evening"
	switch h := now.Hour(); {
	case h < 5:
		g = "Burning the midnight oil"
	case h < 12:
		g = "Good morning"
	case h < 18:
		g = "Good afternoon"
	}
	if u, err := user.Current(); err == nil {
		name := u.Name
		if name == "" {
			name = u.Username
		}
		if first, _, _ := strings.Cut(name, " "); first != "" {
			return g + ", " + first
		}
	}
	return g
}
