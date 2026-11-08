package data

import (
	"context"
	"time"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Kind is the type of a data entry.
type Kind string

// Data entry kinds.
const (
	KindDir        Kind = "dir"
	KindPGDatabase Kind = "pg-database"
)

// Mode is how a child env obtains an entry from its parent.
type Mode string

// Fork modes for a data entry.
const (
	ModeClone    Mode = "clone"
	ModeTemplate Mode = "template"
	ModeEmpty    Mode = "empty"
	ModeShared   Mode = "shared"
	ModeCopy     Mode = "copy"
)

// Quiesce is how writers are made consistent before a clone.
type Quiesce string

// Quiesce strategies. Auto resolves to Checkpoint on atomic backends and
// Pause on per-file backends.
const (
	QuiesceAuto       Quiesce = "auto"
	QuiesceCheckpoint Quiesce = "checkpoint"
	QuiescePause      Quiesce = "pause"
	QuiesceStop       Quiesce = "stop"
)

// Entry is one resolved [data.<name>] table.
type Entry struct {
	Name string
	Kind Kind
	// Path is the entry's location under the env's data root.
	Path string
	// Owners are the services that write this entry and must be quiesced.
	Owners  []string
	Mode    Mode
	Quiesce Quiesce
	// Inputs are the files whose hash keys the golden snapshot.
	Inputs []string
}

// SnapshotID names a golden snapshot: the entry name and the hash of its
// inputs, written as name@hash.
type SnapshotID struct {
	Name string
	Hash string
}

// String returns the on-disk form name@hash.
func (id SnapshotID) String() string {
	return id.Name + "@" + id.Hash
}

// Quiescer makes one service's writes consistent and holds it still for the
// duration of a clone. The engine provides one per owning service.
type Quiescer interface {
	// Checkpoint asks the engine to flush (CHECKPOINT, BGSAVE) without
	// stopping.
	Checkpoint(ctx context.Context) error
	// Hold freezes the service (SIGSTOP, docker pause, or a graceful stop
	// under QuiesceStop).
	Hold(ctx context.Context) error
	// Release resumes the service.
	Release(ctx context.Context) error
}

// Step is one action in a Plan.
type Step struct {
	// Op is checkpoint, hold, sync, clone or release.
	Op string
	// Entry is the data entry the step acts on; empty for hold and release.
	Entry string
	// Service is the owning service a hold or release acts on.
	Service string
}

// Plan is the ordered set of steps that forks every entry of an env with a
// single interruption of the parent.
type Plan struct {
	Steps []Step
	// Atomic is true when the backend snapshots the whole root and no
	// service is held.
	Atomic bool
}

// Result reports what a fork or reset did.
type Result struct {
	// Pause is how long owning services were held; zero on atomic backends.
	Pause time.Duration
}

// NewPlan builds the quiesce plan for forking entries with the given backend
// atomicity.
func NewPlan(entries []Entry, atomic bool) (Plan, error) {
	return Plan{}, spwnerr.NotImplemented("data.NewPlan")
}
