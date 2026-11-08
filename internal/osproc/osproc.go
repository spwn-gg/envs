package osproc

import (
	"context"
	"os"
	"time"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Command describes a process to spawn. Env and Dir come from the caller's
// request, never from the spawning process.
type Command struct {
	Path string
	Args []string
	Env  []string
	Dir  string
	// Stdout and Stderr are already-open files, typically .spwn/logs/<svc>.log.
	Stdout *os.File
	Stderr *os.File
}

// Identity names a process robustly: a pid together with the kernel's start
// time for it, so a reused pid does not match.
type Identity struct {
	PID       int
	PGID      int
	StartTime time.Time
}

// Spawn starts cmd in a new process group and returns its Identity. The
// process is not waited on; it is expected to outlive the caller.
func Spawn(ctx context.Context, cmd Command) (Identity, error) {
	return Identity{}, spwnerr.NotImplemented("osproc.Spawn")
}

// Freeze sends SIGSTOP to the process group pgid.
func Freeze(ctx context.Context, pgid int) error {
	return spwnerr.NotImplemented("osproc.Freeze")
}

// Thaw sends SIGCONT to the process group pgid.
func Thaw(ctx context.Context, pgid int) error {
	return spwnerr.NotImplemented("osproc.Thaw")
}

// Alive reports whether the process named by id still exists with the same
// start time.
func Alive(ctx context.Context, id Identity) (bool, error) {
	return false, spwnerr.NotImplemented("osproc.Alive")
}
