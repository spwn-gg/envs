package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/data/fs"
	"github.com/spwn-gg/envs/internal/drivers"
	composedrv "github.com/spwn-gg/envs/internal/drivers/compose"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/drivers/process"
	"github.com/spwn-gg/envs/internal/hooks"
	"github.com/spwn-gg/envs/internal/ports"
	"github.com/spwn-gg/envs/internal/registry"
)

// Store is the registry the engine reads and writes. registry.FileStore implements it.
type Store interface {
	Get(ctx context.Context, id string) (*registry.Env, error)
	List(ctx context.Context) ([]*registry.Env, error)
	Put(ctx context.Context, env *registry.Env) error
	Delete(ctx context.Context, id string) error
	ByWorktree(ctx context.Context, path string) (string, error)
	Index(ctx context.Context, path, id string) error
	Unindex(ctx context.Context, path string) error
	Lock(ctx context.Context) (release func() error, err error)
	// GetLock, PutLock and ListLocks read and write the env lock of a repo (PRD 013).
	GetLock(ctx context.Context, project string) (*registry.Lock, error)
	PutLock(ctx context.Context, lk *registry.Lock) error
	ListLocks(ctx context.Context) ([]*registry.Lock, error)
}

// Clock tells the engine the time; tests inject a fixed one.
type Clock interface {
	Now() time.Time
}

// SystemClock is the wall clock.
type SystemClock struct{}

// Now returns time.Now.
func (SystemClock) Now() time.Time { return time.Now() }

// Deps are the engine's collaborators. Fields marked "later" are wired in later milestones and may be nil now.
type Deps struct {
	Store   Store
	Process *process.Driver
	Hooks   *hooks.Runner
	Clock   Clock
	// PortRange is the machine-wide range envs take blocks from.
	PortRange ports.Range
	// PortProbe reports whether a port is free; nil uses the allocator's bind test.
	PortProbe func(port int) bool
	// Self identifies the process that will own envs it brings up (the foreground CLI).
	Self registry.Process
	// ProxyListen is the proxy port used to render preview URLs.
	ProxyListen int
	// DataRoot holds envs/<id>/, snapshots/<project>/ and builds/ (PRD 003 FR-1).
	DataRoot string
	// Detect picks the copy backend for a directory; nil uses fs.Detect.
	Detect func(ctx context.Context, dir string) (fs.Backend, error)

	// Runtime runs the container CLI; nil uses the docker CLI (PRD 006).
	Runtime drivers.Runtime
	// LoadSpec loads an env's spec for adoption; nil reads its worktree's spwn.toml.
	LoadSpec func(ctx context.Context, env *registry.Env) (*config.Spec, error)
	// Daemon marks the engine the daemon hosts: the only writer of env lock records (PRD 013 FR-3). Elsewhere the
	// engine reads them and leaves cleanup to the daemon's next tick.
	Daemon bool
	// NetworkPool is the IPv4 range env networks take /24 subnets from (user config network_pool); the zero value
	// leaves subnets to Docker.
	NetworkPool netip.Prefix
}

// Caller is the environment and working directory of the client that asked for an operation. Hooks and services
// are spawned with the caller's environment, never the engine's own (design §1.1).
type Caller struct {
	Environ []string
	Cwd     string
}

// Getenv returns a variable from the caller's environment.
func (c Caller) Getenv(name string) (string, bool) {
	prefix := name + "="
	for i := len(c.Environ) - 1; i >= 0; i-- {
		if strings.HasPrefix(c.Environ[i], prefix) {
			return c.Environ[i][len(prefix):], true
		}
	}
	return "", false
}

// UpOptions configures Up.
type UpOptions struct {
	Caller Caller
	// Spec is the loaded, validated spec of the worktree; Spec.Root is the worktree.
	Spec *config.Spec
	// Profiles is the profile selection the spec was loaded with (spwn up --profile, SPWN_PROFILE; PRD 014 FR-20).
	// It is recorded on the env; a later up of a live env with another selection is refused.
	Profiles []string
	// Log receives progress lines.
	Log io.Writer
	// Lock makes up take a slot of the env lock when [limits].active >= 1 (PRD 013 FR-8). The daemon sets it; the
	// foreground CLI leaves it nil and ignores the lock (FR-12).
	Lock *LockRequest
}

// Target selects an env: by id or slug, else by worktree.
type Target struct {
	ID       string
	Worktree string
}

// DownOptions configures Down.
type DownOptions struct {
	Caller Caller
	// Worktree selects the env by worktree path; ID selects it directly (id or slug). One must be set.
	Worktree string
	ID       string
	// Spec is the worktree's spec, used for teardown hooks and stop signals. It may be nil when the spec can no
	// longer be loaded; teardown hooks are then skipped and services get SIGTERM.
	Spec *config.Spec
	// Force skips teardown hooks.
	Force bool
	// RemoveWorktree removes clone-mode children's worktrees even when they hold work (PRD 005 FR-13).
	RemoveWorktree bool
	Log            io.Writer
	// OwnerWait bounds how long Down waits for a live foreground owner to exit after SIGTERM; default 60s.
	OwnerWait time.Duration
}

// ForkOptions configures Fork.
type ForkOptions struct {
	Caller Caller
	// Spec is the parent worktree's spec.
	Spec   *config.Spec
	Parent Target
	// Label is the fork's --name.
	Label string
	// Worktree is "clone" or "shared"; empty uses [fork].worktree.
	Worktree string
	Log      io.Writer
}

// ForkResult is what a fork returns to its caller: a complete new world.
type ForkResult struct {
	ID       string            `json:"id"`
	Slug     string            `json:"slug"`
	Parent   string            `json:"parent"`
	Label    string            `json:"label,omitempty"`
	Worktree string            `json:"worktree"`
	Branch   string            `json:"branch,omitempty"`
	Ports    map[string]int    `json:"ports"`
	URLs     map[string]string `json:"urls"`
	PauseMS  int64             `json:"pause_ms"`
	JobID    string            `json:"job_id,omitempty"`
	// Lock is set when the env lock is on: a fork of a parked env is created parked (PRD 013 FR-10).
	Lock *LockView `json:"lock,omitempty"`
}

// ErrAlreadyUp means another live process owns the env.
var ErrAlreadyUp = errors.New("env is already up")

// ErrNoEnv means no env is registered for the worktree or id.
var ErrNoEnv = errors.New("no env")

// ErrUnsupported marks a spec feature that this build of spwn does not run yet.
var ErrUnsupported = errors.New("not supported yet")

// ErrCompose means the spec's Compose project does not load (PRD 010 FR-1).
var ErrCompose = errors.New("compose project")

// ErrFrozen means a service of the env is stopped by SIGSTOP, as a crashed fork can leave it (PRD 005 NFR-2).
var ErrFrozen = errors.New("service is frozen")

// ErrNoRuntime means the spec has container or compose services and no container runtime answers (PRD 006 FR-17),
// or compose services and docker compose does not answer (PRD 010 NFR-3).
var ErrNoRuntime = errors.New("no container runtime")

// StepError reports which lifecycle step failed, with the tail of its output.
type StepError struct {
	Step string
	Err  error
	Tail []string
}

func (e *StepError) Error() string { return fmt.Sprintf("%s: %v", e.Step, e.Err) }

// Unwrap returns the underlying error.
func (e *StepError) Unwrap() error { return e.Err }

// Engine runs the env verbs. It is a library: the foreground CLI hosts it now, the daemon later.
type Engine struct {
	deps       Deps
	containers *container.Driver
	compose    *composedrv.Driver
	sup        supervisor
	specs      specCache
	lk         lockMem
}

// New returns an engine. Clock defaults to the wall clock and ProxyListen to 8642.
func New(deps Deps) *Engine {
	if deps.Clock == nil {
		deps.Clock = SystemClock{}
	}
	if deps.ProxyListen == 0 {
		deps.ProxyListen = 8642
	}
	if deps.Process == nil {
		deps.Process = process.New()
	}
	if deps.Hooks == nil {
		deps.Hooks = hooks.NewRunner()
	}
	if deps.Detect == nil {
		deps.Detect = fs.Detect
	}
	if deps.Runtime == nil {
		deps.Runtime = drivers.DockerCLI{}
	}
	if deps.LoadSpec == nil {
		deps.LoadSpec = LoadSpec
	}
	return &Engine{deps: deps, containers: container.New(deps.Runtime).WithSubnetPool(deps.NetworkPool),
		compose: composedrv.New(deps.Runtime),
		sup:     supervisor{m: map[string]*supervision{}}, specs: specCache{m: map[string]cachedSpec{}}, lk: newLockMem()}
}

func logf(w io.Writer, format string, args ...any) {
	if w == nil {
		return
	}
	fmt.Fprintf(w, "spwn: "+format+"\n", args...)
}
