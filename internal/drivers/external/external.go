package external

import (
	"context"

	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Driver represents services that run outside spwn's control.
type Driver struct{}

// New returns an external Driver.
func New() *Driver {
	return &Driver{}
}

// Start implements drivers.Driver. It only reports the probe result.
func (d *Driver) Start(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	return drivers.Status{}, spwnerr.NotImplemented("external.Start")
}

// Stop implements drivers.Driver and never touches the external service.
func (d *Driver) Stop(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("external.Stop")
}

// Pause implements drivers.Driver and never touches the external service.
func (d *Driver) Pause(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("external.Pause")
}

// Resume implements drivers.Driver and never touches the external service.
func (d *Driver) Resume(ctx context.Context, svc drivers.Service) error {
	return spwnerr.NotImplemented("external.Resume")
}

// Status implements drivers.Driver.
func (d *Driver) Status(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	return drivers.Status{}, spwnerr.NotImplemented("external.Status")
}

// Exec implements drivers.Driver. External services have no exec context.
func (d *Driver) Exec(ctx context.Context, svc drivers.Service, req drivers.ExecRequest) (int, error) {
	return 0, spwnerr.NotImplemented("external.Exec")
}

var _ drivers.Driver = (*Driver)(nil)
