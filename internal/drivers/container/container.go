package container

import (
	"context"

	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Driver runs single-image services as containers through a Runtime.
type Driver struct {
	rt drivers.Runtime
}

// New returns a container Driver over rt.
func New(rt drivers.Runtime) *Driver {
	return &Driver{rt: rt}
}

// Start implements drivers.Driver.
func (d *Driver) Start(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	return drivers.Status{}, spwnerr.NotImplemented("container.Start")
}

// Stop implements drivers.Driver.
func (d *Driver) Stop(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("container.Stop")
}

// Pause implements drivers.Driver.
func (d *Driver) Pause(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("container.Pause")
}

// Resume implements drivers.Driver.
func (d *Driver) Resume(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("container.Resume")
}

// Status implements drivers.Driver.
func (d *Driver) Status(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	return drivers.Status{}, spwnerr.NotImplemented("container.Status")
}

// Exec implements drivers.Driver.
func (d *Driver) Exec(ctx context.Context, svc drivers.Service, req drivers.ExecRequest) (int, error) {
	return 0, spwnerr.NotImplemented("container.Exec")
}

var _ drivers.Driver = (*Driver)(nil)
