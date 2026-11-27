package api

import (
	"encoding/json"
	"time"
)

// Version is the protocol version. The daemon reports its binary version and
// protocol version on the socket; a mismatched client asks it to re-exec.
const Version = 1

// Request is the envelope for every call to the daemon.
type Request struct {
	Verb string `json:"verb"`
	// EnvID scopes the verb; empty for up, list and daemon-wide verbs.
	EnvID string `json:"env_id,omitempty"`
	// Cwd and Environ are the caller's and travel with the request.
	Cwd     string   `json:"cwd"`
	Environ []string `json:"environ"`
	// Args is the verb-specific payload.
	Args json.RawMessage `json:"args,omitempty"`
}

// Response is the envelope for a completed call.
type Response struct {
	// Result is the verb-specific payload when Error is nil.
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
	// JobID is set when the verb started a job the client should stream.
	JobID string `json:"job_id,omitempty"`
}

// Error is the wire form of a failure.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error codes.
const (
	CodeNotImplemented = "not_implemented"
	CodeUsage          = "usage"
	CodeNotFound       = "not_found"
	CodeInternal       = "internal"
	CodeLimit          = "limit" // [limits].max_envs or [agent].max_forks
	// CodeExists: the file the verb would create is already there, as for `spwn init` over a spwn.toml (PRD 011 FR-2).
	CodeExists = "exists"
	// CodeLockLost: the env's lock was taken from it, or it is parked; the message names the holder (PRD 013 FR-6).
	CodeLockLost = "lock_lost"
	// CodeLockTimeout: a wait for the env lock timed out; the env stays queued (PRD 013 FR-4).
	CodeLockTimeout = "lock_timeout"
)

// JobEventKind classifies a JobEvent.
type JobEventKind string

// Job event kinds.
const (
	JobLog      JobEventKind = "log"
	JobProgress JobEventKind = "progress"
	JobDone     JobEventKind = "done"
	JobFailed   JobEventKind = "failed"
)

// JobEvent is one line of a streamed job.
type JobEvent struct {
	JobID string       `json:"job_id"`
	Seq   int64        `json:"seq"`
	Time  time.Time    `json:"time"`
	Kind  JobEventKind `json:"kind"`
	// Message is a log line or progress step.
	Message string `json:"message,omitempty"`
	// Result carries the verb's result on JobDone.
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// JobStarted is the first event of a streamed job; it carries the job id so a client can cancel it.
const JobStarted JobEventKind = "started"

// Verbs the daemon runs as jobs (PRD 007 FR-7).
const (
	VerbUp        = "up"
	VerbDown      = "down"
	VerbFork      = "fork"
	VerbReset     = "reset"
	VerbSnapshot  = "snapshot"
	VerbDoctorFix = "doctor-fix"
	// VerbLock and VerbUnlock acquire and release the env lock (PRD 013); VerbResume and VerbRelease are the jobs
	// the daemon runs itself to bring a granted env up or park an expired holder.
	VerbLock    = "lock"
	VerbUnlock  = "unlock"
	VerbResume  = "resume"
	VerbRelease = "release"
)

// Target selects an env: by id or slug, else by worktree.
type Target struct {
	ID       string `json:"id,omitempty"`
	Worktree string `json:"worktree,omitempty"`
}

// UpArgs are the arguments of an up job. Spec is the path of the spwn.toml the client validated.
type UpArgs struct {
	Spec string `json:"spec"`
	// Profiles is the profile selection (spwn up --profile; PRD 014 FR-20); empty reuses the env's recorded one.
	Profiles []string `json:"profiles,omitempty"`
	// NoWait parks the env before provisioning when no slot of the env lock is free (PRD 013 FR-8); Timeout bounds
	// the wait otherwise (a Go duration; empty is 10m).
	NoWait  bool   `json:"no_wait,omitempty"`
	Timeout string `json:"timeout,omitempty"`
}

// Session identifies an MCP server holding the env lock by its stdio transport (PRD 013 FR-6). The server keeps
// POST /v1/sessions open for as long as its transport is; the PID tells a restarted daemon whether it is gone.
type Session struct {
	ID        string    `json:"id"`
	PID       int       `json:"pid"`
	StartTime time.Time `json:"start_time"`
}

// LockArgs are the arguments of a lock job (PRD 013 FR-4).
type LockArgs struct {
	Target
	Spec    string   `json:"spec,omitempty"`
	NoWait  bool     `json:"no_wait,omitempty"`
	Timeout string   `json:"timeout,omitempty"`
	Session *Session `json:"session,omitempty"`
}

// UnlockArgs are the arguments of an unlock job (PRD 013 FR-5, FR-7).
type UnlockArgs struct {
	Target
	KeepRunning bool `json:"keep_running,omitempty"`
	Force       bool `json:"force,omitempty"`
}

// DownArgs are the arguments of a down job; Spec may be empty when the spec no longer loads.
type DownArgs struct {
	Target
	Spec           string `json:"spec,omitempty"`
	Force          bool   `json:"force,omitempty"`
	RemoveWorktree bool   `json:"remove_worktree,omitempty"`
}

// ForkArgs are the arguments of a fork job.
type ForkArgs struct {
	Target
	Spec  string `json:"spec"`
	Label string `json:"label,omitempty"`
	// Mode is the worktree fork mode: "clone" or "shared"; empty uses [fork].worktree.
	Mode string `json:"mode,omitempty"`
}

// ResetArgs are the arguments of a reset job.
type ResetArgs struct {
	Target
	Spec string `json:"spec"`
	To   string `json:"to,omitempty"`
}

// SnapshotArgs are the arguments of a snapshot (save) job.
type SnapshotArgs struct {
	Target
	Spec string `json:"spec"`
	Name string `json:"name,omitempty"`
}

// DoctorFixArgs are the arguments of a doctor fix run inside the daemon (PRD 009 FR-13).
type DoctorFixArgs struct {
	Destructive bool `json:"destructive"`
}

// DaemonStatus is what `spwn daemon status` reports.
type DaemonStatus struct {
	PID     int       `json:"pid"`
	Version string    `json:"version"`
	Started time.Time `json:"started"`
	// Envs are the slugs of envs the daemon supervises.
	Envs []string `json:"envs"`
	Jobs int      `json:"jobs"`
	// Proxy is the proxy's address when it serves, or why it does not.
	Proxy        string `json:"proxy"`
	ProxyServing bool   `json:"proxy_serving"`
}

// ReexecArgs ask the daemon to re-execute itself as Binary (PRD 007 FR-6).
type ReexecArgs struct {
	Binary string `json:"binary"`
}
