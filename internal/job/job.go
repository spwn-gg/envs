package job

import (
	"context"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// State is a job's state.
type State string

// Job states.
const (
	StateRunning State = "running"
	StateDone    State = "done"
	StateFailed  State = "failed"
)

// Job is one tracked verb execution.
type Job struct {
	ID       string
	Verb     string
	EnvID    string
	State    State
	Started  time.Time
	Finished time.Time
}

// Table holds the daemon's jobs.
type Table struct{}

// NewTable returns an empty Table.
func NewTable() *Table {
	return &Table{}
}

// Start registers a job for verb on envID and runs fn with a log writer that
// feeds subscribers. It returns the job id immediately.
func (t *Table) Start(ctx context.Context, verb, envID string, fn func(ctx context.Context, log func(api.JobEvent)) error) (string, error) {
	return "", spwnerr.NotImplemented("job.Start")
}

// Get returns a job by id.
func (t *Table) Get(id string) (*Job, error) {
	return nil, spwnerr.NotImplemented("job.Get")
}

// Subscribe returns the job's events from the start of its log until it
// finishes or ctx is done.
func (t *Table) Subscribe(ctx context.Context, id string) (<-chan api.JobEvent, error) {
	return nil, spwnerr.NotImplemented("job.Subscribe")
}
