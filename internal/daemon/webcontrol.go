package daemon

import (
	"context"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/web"
)

// webControl gives the dashboard the service controls of the CLI.
type webControl struct{ c Control }

var _ web.ServiceControl = webControl{}

func (w webControl) Status(ctx context.Context) (web.ServiceStatus, error) {
	svc, err := w.c.Service()
	if err != nil {
		return web.ServiceStatus{}, err
	}
	ss, err := svc.Status(ctx)
	if err != nil {
		return web.ServiceStatus{}, err
	}
	return web.ServiceStatus{
		Manager: ss.Manager, Unit: ss.Unit, State: ss.State, Logs: w.c.LogsLocation(svc),
		Installed: ss.Installed, Loaded: ss.Loaded, Running: ss.Running, PID: ss.PID,
	}, nil
}

func (w webControl) Install(ctx context.Context) error   { return w.c.Install(ctx, InstallOptions{}) }
func (w webControl) Uninstall(ctx context.Context) error { return w.c.Uninstall(ctx) }
func (w webControl) Start(ctx context.Context) error     { return w.c.Start(ctx) }
func (w webControl) Stop(ctx context.Context) error      { return w.c.Stop(ctx) }

func (w webControl) Tail(ctx context.Context, lines int) ([]string, error) {
	return w.c.Tail(ctx, lines)
}
