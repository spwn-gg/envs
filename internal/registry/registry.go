package registry

import (
	"context"
	"time"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// State is an environment's lifecycle state.
type State string

// Lifecycle states. The main path is Allocating → Creating → Provisioning →
// Starting → Running; Degraded, Stopped, Failed and Destroying are side states.
const (
	StateAllocating   State = "allocating"
	StateCreating     State = "creating"
	StateProvisioning State = "provisioning"
	StateStarting     State = "starting"
	StateRunning      State = "running"
	StateDegraded     State = "degraded"
	StateStopped      State = "stopped"
	StateFailed       State = "failed"
	StateDestroying   State = "destroying"
)

// ServiceRecord is what the registry remembers about one running service so a
// restarted daemon can re-adopt or clean it up.
type ServiceRecord struct {
	// PGID is the process group the service was spawned into, for process
	// drivers. Zero for containers.
	PGID int `json:"pgid,omitempty"`
	// StartTime identifies the process together with PGID; a pid reuse
	// mismatches here.
	StartTime time.Time `json:"start_time,omitempty"`
	// ContainerID is set for container and compose drivers.
	ContainerID string `json:"container_id,omitempty"`
}

// Env is one environment record.
type Env struct {
	ID           string                   `json:"id"`
	Slug         string                   `json:"slug"`
	Project      string                   `json:"project"`
	Worktree     string                   `json:"worktree"`
	Parent       string                   `json:"parent,omitempty"`
	Children     []string                 `json:"children,omitempty"`
	State        State                    `json:"state"`
	PortBase     int                      `json:"port_base"`
	PortCount    int                      `json:"port_count"`
	Ports        map[string]int           `json:"ports"`
	DataRoot     string                   `json:"data_root"`
	BaseSnapshot string                   `json:"base_snapshot,omitempty"`
	Services     map[string]ServiceRecord `json:"services"`
	CreatedAt    time.Time                `json:"created_at"`
	UpdatedAt    time.Time                `json:"updated_at"`
}

// Store reads and writes env records and the worktree index. Implementations
// are safe for concurrent readers; only the daemon holds a writing Store.
type Store interface {
	// Get returns the record for id.
	Get(ctx context.Context, id string) (*Env, error)
	// List returns every record.
	List(ctx context.Context) ([]*Env, error)
	// Put writes a record atomically.
	Put(ctx context.Context, env *Env) error
	// Delete removes a record and its worktree index entry.
	Delete(ctx context.Context, id string) error
	// ByWorktree returns the id of the primary env for an absolute worktree path.
	ByWorktree(ctx context.Context, path string) (string, error)
}

// Locker owns the singleton lock shared by the daemon and doctor --fix.
type Locker interface {
	// Lock acquires the lock or fails if another process holds it. The
	// returned function releases it.
	Lock(ctx context.Context) (release func() error, err error)
}

// FileStore is the on-disk Store and Locker rooted at a state directory.
type FileStore struct {
	dir string
}

// Open returns a FileStore over the envs/ and worktrees/ directories under dir.
func Open(dir string) *FileStore {
	return &FileStore{dir: dir}
}

// Get implements Store.
func (s *FileStore) Get(ctx context.Context, id string) (*Env, error) {
	return nil, spwnerr.NotImplemented("registry.Get")
}

// List implements Store.
func (s *FileStore) List(ctx context.Context) ([]*Env, error) {
	return nil, spwnerr.NotImplemented("registry.List")
}

// Put implements Store.
func (s *FileStore) Put(ctx context.Context, env *Env) error {
	return spwnerr.NotImplemented("registry.Put")
}

// Delete implements Store.
func (s *FileStore) Delete(ctx context.Context, id string) error {
	return spwnerr.NotImplemented("registry.Delete")
}

// ByWorktree implements Store.
func (s *FileStore) ByWorktree(ctx context.Context, path string) (string, error) {
	return "", spwnerr.NotImplemented("registry.ByWorktree")
}

// Lock implements Locker.
func (s *FileStore) Lock(ctx context.Context) (func() error, error) {
	return nil, spwnerr.NotImplemented("registry.Lock")
}

var (
	_ Store  = (*FileStore)(nil)
	_ Locker = (*FileStore)(nil)
)
