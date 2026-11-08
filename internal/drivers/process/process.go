package process

import (
	"context"

	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Driver runs services as host processes.
type Driver struct{}

// New returns a process Driver.
func New() *Driver {
	return &Driver{}
}

// Start implements drivers.Driver.
func (d *Driver) Start(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	return drivers.Status{}, spwnerr.NotImplemented("process.Start")
}

// Stop implements drivers.Driver.
func (d *Driver) Stop(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("process.Stop")
}

// Pause implements drivers.Driver.
func (d *Driver) Pause(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("process.Pause")
}

// Resume implements drivers.Driver.
func (d *Driver) Resume(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("process.Resume")
}

// Status implements drivers.Driver.
func (d *Driver) Status(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	return drivers.Status{}, spwnerr.NotImplemented("process.Status")
}

// Exec implements drivers.Driver.
func (d *Driver) Exec(ctx context.Context, svc drivers.Service, req drivers.ExecRequest) (int, error) {
	return 0, spwnerr.NotImplemented("process.Exec")
}

var _ drivers.Driver = (*Driver)(nil)
