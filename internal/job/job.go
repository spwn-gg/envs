package job

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/spwn-gg/envs/internal/api"
)

// State is a job's lifecycle state.
type State string

// Job states.
const (
	StateQueued  State = "queued" // waiting for an earlier job on the same env
	StateRunning State = "running"
	StateDone    State = "done"
	StateFailed  State = "failed"
)

// Job is one long verb run by the daemon (PRD 007 FR-7).
type Job struct {
	ID       string    `json:"id"`
	Verb     string    `json:"verb"`
	EnvID    string    `json:"env_id,omitempty"`
	State    State     `json:"state"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitempty"`
}

// Func runs a job. It reports progress through log and returns the job's result (JSON-encodable) or an error.
type Func func(ctx context.Context, log func(line string)) (result any, err error)

// ErrNotFound means no job has that id.
var ErrNotFound = errors.New("no such job")

type entry struct {
	job    Job
	cancel context.CancelFunc
	events []api.JobEvent
	done   chan struct{}
	notify chan struct{} // closed and replaced whenever an event is appended
}

// Table runs jobs, one at a time per env and concurrently across envs, and keeps their events for subscribers.
type Table struct {
	mu      sync.Mutex
	jobs    map[string]*entry
	envTail map[string]chan struct{} // done channel of the newest job per env
	now     func() time.Time
	// Retain is how long finished jobs stay attachable.
	Retain time.Duration
}

// NewTable returns an empty table.
func NewTable() *Table {
	return &Table{jobs: map[string]*entry{}, envTail: map[string]chan struct{}{}, now: time.Now, Retain: 10 * time.Minute}
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Start queues fn as a job on envID ("" for jobs not tied to one env) and returns its id at once. A job on an env
// starts when the previous job on that env has finished (PRD 007 FR-7). ctx bounds the job's lifetime beyond
// cancellation (the daemon's context).
func (t *Table) Start(ctx context.Context, verb, envID string, fn Func) (string, error) {
	jctx, cancel := context.WithCancel(ctx)
	e := &entry{job: Job{ID: newID(), Verb: verb, EnvID: envID, State: StateQueued, Started: t.now()},
		cancel: cancel, done: make(chan struct{}), notify: make(chan struct{})}
	t.mu.Lock()
	t.gcLocked()
	t.jobs[e.job.ID] = e
	var prev chan struct{}
	if envID != "" {
		prev = t.envTail[envID]
		t.envTail[envID] = e.done
	}
	t.mu.Unlock()

	go func() {
		defer close(e.done)
		defer cancel()
		if prev != nil {
			select {
			case <-prev:
			case <-jctx.Done():
				t.finish(e, nil, jctx.Err())
				return
			}
		}
		t.setState(e, StateRunning)
		res, err := fn(jctx, func(line string) { t.append(e, api.JobEvent{Kind: api.JobLog, Message: line}) })
		t.finish(e, res, err)
	}()
	return e.job.ID, nil
}

func (t *Table) setState(e *entry, s State) {
	t.mu.Lock()
	e.job.State = s
	t.mu.Unlock()
}

func (t *Table) append(e *entry, ev api.JobEvent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ev.JobID = e.job.ID
	ev.Seq = int64(len(e.events) + 1)
	ev.Time = t.now()
	e.events = append(e.events, ev)
	close(e.notify)
	e.notify = make(chan struct{})
}

func (t *Table) finish(e *entry, res any, err error) {
	ev := api.JobEvent{Kind: api.JobDone}
	if err != nil {
		ev.Kind = api.JobFailed
		ev.Error = ErrorOf(err)
	} else if res != nil {
		b, merr := json.Marshal(res)
		if merr != nil {
			ev.Kind = api.JobFailed
			ev.Error = &api.Error{Code: api.CodeInternal, Message: "encoding result: " + merr.Error()}
		} else {
			ev.Result = b
		}
	}
	t.mu.Lock()
	if ev.Kind == api.JobDone {
		e.job.State = StateDone
	} else {
		e.job.State = StateFailed
	}
	e.job.Finished = t.now()
	t.mu.Unlock()
	t.append(e, ev)
}

// ErrorOf maps an error to its wire form; context cancellation is "cancelled".
func ErrorOf(err error) *api.Error {
	code := api.CodeInternal
	var coded interface{ Code() string }
	switch {
	case errors.Is(err, context.Canceled):
		code = "cancelled"
	case errors.As(err, &coded):
		code = coded.Code()
	}
	return &api.Error{Code: code, Message: err.Error()}
}

// Get returns a job's current state.
func (t *Table) Get(id string) (Job, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.jobs[id]
	if !ok {
		return Job{}, fmt.Errorf("%s: %w", id, ErrNotFound)
	}
	return e.job, nil
}

// List returns every retained job, oldest first.
func (t *Table) List() []Job {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Job, 0, len(t.jobs))
	for _, e := range t.jobs {
		out = append(out, e.job)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// Active reports how many jobs are queued or running.
func (t *Table) Active() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, e := range t.jobs {
		if e.job.State == StateQueued || e.job.State == StateRunning {
			n++
		}
	}
	return n
}

// Cancel cancels a job; a finished job is not an error.
func (t *Table) Cancel(id string) error {
	t.mu.Lock()
	e, ok := t.jobs[id]
	t.mu.Unlock()
	if !ok {
		return fmt.Errorf("%s: %w", id, ErrNotFound)
	}
	e.cancel()
	return nil
}

// Wait blocks until the job finishes or ctx is done.
func (t *Table) Wait(ctx context.Context, id string) error {
	t.mu.Lock()
	e, ok := t.jobs[id]
	t.mu.Unlock()
	if !ok {
		return fmt.Errorf("%s: %w", id, ErrNotFound)
	}
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Subscribe replays a job's events from the start and follows it until its final event (done or failed), then
// closes the channel. Cancelling ctx stops the subscription, not the job.
func (t *Table) Subscribe(ctx context.Context, id string) (<-chan api.JobEvent, error) {
	t.mu.Lock()
	e, ok := t.jobs[id]
	t.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%s: %w", id, ErrNotFound)
	}
	ch := make(chan api.JobEvent, 16)
	go func() {
		defer close(ch)
		next := 0
		for {
			t.mu.Lock()
			pending := append([]api.JobEvent(nil), e.events[next:]...)
			notify := e.notify
			t.mu.Unlock()
			for _, ev := range pending {
				select {
				case ch <- ev:
				case <-ctx.Done():
					return
				}
				next++
				if ev.Kind == api.JobDone || ev.Kind == api.JobFailed {
					return
				}
			}
			select {
			case <-notify:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

// gcLocked drops finished jobs older than Retain.
func (t *Table) gcLocked() {
	cutoff := t.now().Add(-t.Retain)
	for id, e := range t.jobs {
		if (e.job.State == StateDone || e.job.State == StateFailed) && e.job.Finished.Before(cutoff) {
			delete(t.jobs, id)
			for env, tail := range t.envTail {
				if tail == e.done {
					delete(t.envTail, env)
				}
			}
		}
	}
}
