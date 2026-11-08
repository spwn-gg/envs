package engine

import (
	"context"
	"io"
	"time"

	"github.com/spwn-gg/envs/internal/data/fs"
	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/registry"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Spawner starts host processes. Tests script it; production uses osproc.
type Spawner interface {
	Spawn(ctx context.Context, cmd osproc.Command) (osproc.Identity, error)
}

// Clock supplies time so timeouts and timestamps are testable.
type Clock interface {
	Now() time.Time
}

// SecretSource resolves a secret name to its value at spawn time. The env
// implementation reads the caller's environment; a full secrets package is
// P1.
type SecretSource interface {
	Lookup(ctx context.Context, name string) (string, error)
}

// Deps are the collaborators an Engine needs.
type Deps struct {
	Spawner  Spawner
	Backend  fs.Backend
	Registry registry.Store
	Runtime  drivers.Runtime
	Clock    Clock
	Secrets  SecretSource
}

// Caller is the identity of the request: the environment and working
// directory everything spawned on its behalf inherits.
type Caller struct {
	Environ []string
	Cwd     string
}

// UpOptions configures Up.
type UpOptions struct {
	Caller Caller
	// Worktree is the repository checkout the env belongs to.
	Worktree string
	// Profile selects a [profiles.X] layer.
	Profile string
	// Log receives job output.
	Log io.Writer
}

// ForkOptions configures Fork.
type ForkOptions struct {
	Caller Caller
	// Parent is the env to fork.
	Parent string
	Log    io.Writer
}

// ForkResult is what a fork returns to the agent.
type ForkResult struct {
	ID       string            `json:"id"`
	Slug     string            `json:"slug"`
	Worktree string            `json:"worktree"`
	Ports    map[string]int    `json:"ports"`
	URLs     map[string]string `json:"urls"`
	PauseMS  int64             `json:"pause_ms"`
	JobID    string            `json:"job_id,omitempty"`
}

// Engine runs the verbs.
type Engine struct {
	deps Deps
}

// New returns an Engine over deps.
func New(deps Deps) *Engine {
	return &Engine{deps: deps}
}

// Up creates or resumes the env for a worktree and returns its record.
func (e *Engine) Up(ctx context.Context, opts UpOptions) (*registry.Env, error) {
	return nil, spwnerr.NotImplemented("up")
}

// Down stops and destroys an env and its children.
func (e *Engine) Down(ctx context.Context, caller Caller, id string, log io.Writer) error {
	return spwnerr.NotImplemented("down")
}

// Fork creates a child env with its own ports, data and worktree.
func (e *Engine) Fork(ctx context.Context, opts ForkOptions) (*ForkResult, error) {
	return nil, spwnerr.NotImplemented("fork")
}

// Reset returns an env's data to its base snapshot.
func (e *Engine) Reset(ctx context.Context, caller Caller, id string, log io.Writer) error {
	return spwnerr.NotImplemented("reset")
}

// Snapshot captures an env's data as a new golden snapshot and returns its id.
func (e *Engine) Snapshot(ctx context.Context, caller Caller, id, name string, log io.Writer) (string, error) {
	return "", spwnerr.NotImplemented("snapshot")
}

// Status returns the env record with live service status folded in.
func (e *Engine) Status(ctx context.Context, id string) (*registry.Env, error) {
	return nil, spwnerr.NotImplemented("status")
}

// Logs streams the named services' logs to w.
func (e *Engine) Logs(ctx context.Context, id string, services []string, follow bool, w io.Writer) error {
	return spwnerr.NotImplemented("logs")
}
