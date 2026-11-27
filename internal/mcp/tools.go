package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/config"
)

// Served returns the tools this build answers for a spec: Tools (the spec's [agent].tools with the lock tools
// hidden while [limits].active is 0) minus what is not built yet, env_exec and env_destroy (PRD 015 FR-6, FR-7).
// The engine renders AGENT.md's Tools line from it, so the file and tools/list cannot disagree. A nil spec serves
// env_status alone.
func Served(spec *config.Spec, enableDestroy bool) []string {
	if spec == nil {
		return []string{ToolEnvStatus}
	}
	var out []string
	for _, t := range Tools(spec, enableDestroy) {
		if slices.Contains(served, t) {
			out = append(out, t)
		}
	}
	return out
}

// ForkInput is env_fork's input (PRD 015 FR-1).
type ForkInput struct {
	// Name is the fork's label.
	Name string `json:"name,omitempty"`
	// Worktree is the worktree mode, "clone" or "shared"; empty uses [fork].worktree.
	Worktree string `json:"worktree,omitempty"`
	// Wait defaults to true; false returns the job id at once.
	Wait *bool `json:"wait,omitempty"`
}

// ResetInput is env_reset's input (FR-2).
type ResetInput struct {
	// To is the snapshot id to restore instead of each volume's base.
	To string `json:"to,omitempty"`
}

// SnapshotInput is env_snapshot's input (FR-3).
type SnapshotInput struct {
	Name string `json:"name,omitempty"`
}

// LogsInput is env_logs's input (FR-4). Lines 0 means [agent].logs_tail.
type LogsInput struct {
	Service string `json:"service,omitempty"`
	Lines   int    `json:"lines,omitempty"`
	Grep    string `json:"grep,omitempty"`
}

// LogsOutput is env_logs's output: the log text and how many lines it holds.
type LogsOutput struct {
	Text  string `json:"text"`
	Lines int    `json:"lines"`
}

// StartedOutput is what env_fork returns with wait = false: the job to attach to (`spwn job attach <id>`).
type StartedOutput struct {
	JobID string `json:"job_id"`
}

// LogsFunc reads an env's logs as `spwn logs` does and writes them to w; in.Lines is already resolved. It must not
// start a daemon.
type LogsFunc func(ctx context.Context, envID string, in LogsInput, w io.Writer) error

// Fork is the env_fork tool: a fork job on the server's env, blocking until it finishes unless in.Wait is false.
// The result is the engine's fork result (child id, slug, worktree, ports, URLs), passed through as the daemon
// returned it.
func (s *Server) Fork(ctx context.Context, in ForkInput) (json.RawMessage, error) {
	if err := s.scoped(); err != nil {
		return nil, err
	}
	switch in.Worktree {
	case "", "clone", "shared":
	default:
		return nil, fmt.Errorf("worktree %q: want \"clone\" or \"shared\"", in.Worktree)
	}
	args := api.ForkArgs{Target: api.Target{ID: s.opts.EnvID}, Spec: s.opts.SpecPath, Label: in.Name, Mode: in.Worktree}
	if in.Wait != nil && !*in.Wait {
		req, err := newRequest(api.VerbFork, args)
		if err != nil {
			return nil, err
		}
		id, err := s.opts.Daemon.Start(ctx, req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(StartedOutput{JobID: id})
	}
	return runJob(ctx, s.opts.Daemon, api.VerbFork, args)
}

// Reset is the env_reset tool: a reset job on the server's env; the result is the env's status afterwards.
func (s *Server) Reset(ctx context.Context, in ResetInput) (json.RawMessage, error) {
	if err := s.scoped(); err != nil {
		return nil, err
	}
	return runJob(ctx, s.opts.Daemon, api.VerbReset, api.ResetArgs{Target: api.Target{ID: s.opts.EnvID}, Spec: s.opts.SpecPath, To: in.To})
}

// Snapshot is the env_snapshot tool: a snapshot job on the server's env; the result is the snapshot's metadata.
func (s *Server) Snapshot(ctx context.Context, in SnapshotInput) (json.RawMessage, error) {
	if err := s.scoped(); err != nil {
		return nil, err
	}
	return runJob(ctx, s.opts.Daemon, api.VerbSnapshot, api.SnapshotArgs{Target: api.Target{ID: s.opts.EnvID}, Spec: s.opts.SpecPath, Name: in.Name})
}

// Logs is the env_logs tool: the tail of the env's logs, read from disk and the container runtime, never followed.
func (s *Server) Logs(ctx context.Context, in LogsInput) (LogsOutput, error) {
	if err := s.scoped(); err != nil {
		return LogsOutput{}, err
	}
	if s.opts.Logs == nil {
		return LogsOutput{}, fmt.Errorf("env_logs is not available in this server")
	}
	if in.Lines < 0 {
		return LogsOutput{}, fmt.Errorf("lines %d: want a positive count", in.Lines)
	}
	if in.Lines == 0 {
		in.Lines = 200
		if s.opts.Spec != nil && s.opts.Spec.Agent.LogsTail > 0 {
			in.Lines = s.opts.Spec.Agent.LogsTail
		}
	}
	var buf bytes.Buffer
	if err := s.opts.Logs(ctx, s.opts.EnvID, in, &buf); err != nil {
		return LogsOutput{}, err
	}
	text := buf.String()
	n := strings.Count(text, "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		n++
	}
	return LogsOutput{Text: text, Lines: n}, nil
}

// newRequest wraps a verb's arguments in a daemon request carrying the agent's cwd and environment (design §1.1).
func newRequest(verb string, args any) (api.Request, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return api.Request{}, err
	}
	cwd, _ := os.Getwd()
	return api.Request{Verb: verb, Cwd: cwd, Environ: os.Environ(), Args: b}, nil
}

// runJob runs a daemon job and returns its result as the daemon produced it. A failed job's code and message
// (max_forks, lock_lost naming the new holder) become the tool error.
func runJob(ctx context.Context, c LockClient, verb string, args any) (json.RawMessage, error) {
	req, err := newRequest(verb, args)
	if err != nil {
		return nil, err
	}
	final, err := c.Run(ctx, req, nil)
	if err != nil {
		return nil, err
	}
	if final.Kind == api.JobFailed {
		if final.Error != nil {
			return nil, fmt.Errorf("%s: %s", final.Error.Code, final.Error.Message)
		}
		return nil, fmt.Errorf("%s failed", verb)
	}
	if len(final.Result) == 0 {
		return json.RawMessage("null"), nil
	}
	return final.Result, nil
}
