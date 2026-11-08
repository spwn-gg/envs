package compose

import (
	"context"

	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Driver runs services through docker compose with a per-env override file.
type Driver struct {
	rt drivers.Runtime
}

// New returns a compose Driver over rt.
func New(rt drivers.Runtime) *Driver {
	return &Driver{rt: rt}
}

// Start implements drivers.Driver.
func (d *Driver) Start(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	return drivers.Status{}, spwnerr.NotImplemented("compose.Start")
}

// Stop implements drivers.Driver.
func (d *Driver) Stop(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("compose.Stop")
}

// Pause implements drivers.Driver.
func (d *Driver) Pause(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("compose.Pause")
}

// Resume implements drivers.Driver.
func (d *Driver) Resume(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("compose.Resume")
}

// Status implements drivers.Driver.
func (d *Driver) Status(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	return drivers.Status{}, spwnerr.NotImplemented("compose.Status")
}

// Exec implements drivers.Driver.
func (d *Driver) Exec(ctx context.Context, svc drivers.Service, req drivers.ExecRequest) (int, error) {
	return 0, spwnerr.NotImplemented("compose.Exec")
}

var _ drivers.Driver = (*Driver)(nil)
