package drivers

import (
	"context"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spwn-gg/envs/internal/osproc"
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
	// Run is the argv for process services (usually the spec's shell plus the
	// run string).
	Run []string
	// Image is the container image for container services.
	Image string
	Dir   string
	// Env is the complete environment a process service runs with. For a container service it is the
	// environment of the container CLI (so the caller's DOCKER_HOST and context apply); the container's own
	// environment is Container.Env.
	Env []string
	// Ports maps the service's declared port names to host ports.
	Ports map[string]int
	// LogPath is .spwn/logs/<service>.log; output is appended to it.
	LogPath string
	// StopSignal (default SIGTERM) and StopTimeout (default 10s) control
	// Stop.
	StopSignal  string
	StopTimeout time.Duration
	// ID identifies an already running process service, as recorded in the
	// registry, so a process other than the one that started it can check,
	// pause or stop it.
	ID osproc.Identity

	// Container is set for container services (PRD 006), and for compose services once their container exists.
	Container *ContainerSpec
	// Compose is set for compose services (PRD 010).
	Compose *ComposeSpec
}

// ContainerSpec is how a container service runs.
type ContainerSpec struct {
	// Name is the container name, spwn-<project>-<slug>-<service>.
	Name string
	// ID identifies an existing container (recorded in the registry).
	ID string
	// Network is the env's network; Alias the service's name on it.
	Network string
	Alias   string
	Image   string
	// Command overrides the image's command, already split into words.
	Command []string
	// Publish maps host ports to container ports, always on 127.0.0.1.
	Publish []PortPublish
	// Mounts are bind mounts of data entries.
	Mounts []Mount
	// Volumes pass through to -v unchanged.
	Volumes []string
	// Env is the container's environment as NAME=value pairs. Values reach the runtime on stdin as an env file,
	// never in argv or on disk (PRD 006 FR-5).
	Env    []string
	CPUs   float64
	Memory string
	Labels map[string]string
	// Log receives image pull progress.
	Log io.Writer
}

// PortPublish publishes a container port on 127.0.0.1.
type PortPublish struct {
	Host      int
	Container int
}

// Mount is a bind mount.
type Mount struct {
	Source string
	Target string
	// ReadOnly mounts the path read-only (a ":ro" volume entry).
	ReadOnly bool
}

// Status is a driver's view of one service.
type Status struct {
	State ServiceState
	// PID, PGID and StartTime are set for process services.
	PID       int
	PGID      int
	StartTime time.Time
	// ContainerID is set for container and compose services.
	ContainerID string
	Message     string
}

// ExecRequest runs a command inside a service's context.
type ExecRequest struct {
	Argv []string
	// Env adds NAME=value pairs to the command's environment (inside the container for container services).
	Env    []string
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

// Call is one invocation of the container CLI.
type Call struct {
	Args []string
	// Env is the CLI's own environment; nil means the current process's.
	Env []string
	// Stdin feeds the CLI (an env file for --env-file /dev/stdin).
	Stdin io.Reader
	// Stdout and Stderr, when set, receive the output as it comes; otherwise Run returns stdout and puts stderr in
	// its error.
	Stdout, Stderr io.Writer
}

// RuntimeError is a CLI call that exited non-zero.
type RuntimeError struct {
	Args     []string
	ExitCode int
	Stderr   string
}

func (e *RuntimeError) Error() string {
	msg := e.Stderr
	if msg == "" {
		msg = "exit status " + strconv.Itoa(e.ExitCode)
	}
	return "docker " + strings.Join(e.Args, " ") + ": " + msg
}

// Runtime runs the container CLI: docker, or a docker-compatible CLI such as Podman's (design §5).
type Runtime interface {
	Run(ctx context.Context, c Call) ([]byte, error)
}
