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
