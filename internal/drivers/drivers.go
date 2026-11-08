package drivers

import (
	"context"
	"io"
	"os"
)

// LabelEnv is the container label that ties a container to its env id.
const LabelEnv = "spwn.env"

// ServiceState is a service's observed state.
type ServiceState string

// Service states as a driver reports them.
const (
	ServiceStopped  ServiceState = "stopped"
	ServiceStarting ServiceState = "starting"
	ServiceRunning  ServiceState = "running"
	ServicePaused   ServiceState = "paused"
	ServiceFailed   ServiceState = "failed"
)

// Service is a fully resolved service: templates rendered, ports assigned,
// environment built from the caller's request. Drivers take it as-is.
type Service struct {
	Name  string
	EnvID string
	// Run is the command line for process services.
	Run []string
	// Image is the container image for container services.
	Image string
	Dir   string
	Env   []string
	// Ports maps the service's declared port names to host ports.
	Ports map[string]int
	// Stdout and Stderr are the opened log files for process services.
	Stdout *os.File
	Stderr *os.File
}

// Status is a driver's view of one service.
type Status struct {
	State ServiceState
	// PGID is set for process services.
	PGID int
	// ContainerID is set for container and compose services.
	ContainerID string
	Message     string
}

// ExecRequest runs a command inside a service's context.
type ExecRequest struct {
	Argv   []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Driver runs services of one kind. The engine holds one Driver per kind and
// calls it only with services of that kind.
type Driver interface {
	Start(ctx context.Context, svc Service) (Status, error)
	Stop(ctx context.Context, svc Service) error
	Pause(ctx context.Context, svc Service) error
	Resume(ctx context.Context, svc Service) error
	Status(ctx context.Context, svc Service) (Status, error)
	Exec(ctx context.Context, svc Service, req ExecRequest) (exitCode int, err error)
}

// Runtime runs the docker (or Podman) CLI. Tests substitute a fake that
// records argv.
type Runtime interface {
	// Run executes the CLI with args and returns its stdout.
	Run(ctx context.Context, args ...string) ([]byte, error)
}
