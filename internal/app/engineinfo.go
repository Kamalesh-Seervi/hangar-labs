package app

import (
	"context"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/container"
)

// EngineInfo returns the container engine's details (detected once per
// process): engine, provider, CPUs and memory.
func (a *App) EngineInfo(ctx context.Context) (container.Info, error) { return a.containerEngine(ctx) }
