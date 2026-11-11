package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/client"
	"github.com/spwn-gg/envs/internal/config"
)

// Lock tool names (PRD 013).
const (
	ToolEnvLock   = "env_lock"
	ToolEnvUnlock = "env_unlock"
)

// Tools returns the tools the server exposes for a spec: [agent].tools, with env_destroy only when enabled, and
// env_lock and env_unlock hidden while [limits].active is 0 (PRD 013).
func Tools(spec *config.Spec, enableDestroy bool) []string {
	var out []string
	for _, t := range spec.Agent.Tools {
		switch {
		case t == ToolEnvDestroy && !enableDestroy:
			continue
		case (t == ToolEnvLock || t == ToolEnvUnlock) && spec.Limits.Active < 1:
			continue
		}
		out = append(out, t)
	}
	if enableDestroy && !slices.Contains(out, ToolEnvDestroy) {
		out = append(out, ToolEnvDestroy)
	}
	return out
}

// LockInput is env_lock's input: wait defaults to true, timeout to "10m".
type LockInput struct {
	Wait    *bool  `json:"wait,omitempty"`
	Timeout string `json:"timeout,omitempty"`
}

// LockOutput is env_lock's output.
type LockOutput struct {
	State    string            `json:"state"`
	Holder   string            `json:"holder,omitempty"`
	Position int               `json:"position,omitempty"`
	Ports    map[string]int    `json:"ports,omitempty"`
	URLs     map[string]string `json:"urls,omitempty"`
}

// UnlockOutput is env_unlock's output: the env is parked and Next names the env that got the slot.
type UnlockOutput struct {
	State string  `json:"state"`
	Next  *string `json:"next"`
}

// LockClient is the part of the daemon client the lock tools use.
type LockClient interface {
	Run(ctx context.Context, req api.Request, onEvent func(api.JobEvent)) (api.JobEvent, error)
}

var _ LockClient = (*client.Client)(nil)

// envLock is env_lock (PRD 013 FR-4): it asks the daemon for the session's env's slot as this MCP session, so the
// lock lasts as long as the session's transport. It blocks like env_fork unless wait is false.
func envLock(ctx context.Context, c LockClient, envID string, sess api.Session, in LockInput) (LockOutput, error) {
	args := api.LockArgs{Target: api.Target{ID: envID}, Timeout: in.Timeout, Session: &sess}
	if in.Wait != nil && !*in.Wait {
		args.NoWait = true
	}
	var out LockOutput
	return out, runTool(ctx, c, api.VerbLock, args, &out)
}

// envUnlock is env_unlock (PRD 013 FR-5): an agent that says it is done is done, so the env is always parked,
// never kept running.
func envUnlock(ctx context.Context, c LockClient, envID string) (UnlockOutput, error) {
	var out UnlockOutput
	err := runTool(ctx, c, api.VerbUnlock, api.UnlockArgs{Target: api.Target{ID: envID}}, &out)
	if err == nil && out.State == "active" {
		out.State = "parked"
	}
	return out, err
}

// runTool runs a daemon job with the agent's environment and decodes its result. A failed job's message (the lock
// lost error names the new holder, FR-6) becomes the tool error.
func runTool(ctx context.Context, c LockClient, verb string, args, out any) error {
	b, err := json.Marshal(args)
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	final, err := c.Run(ctx, api.Request{Verb: verb, Cwd: cwd, Environ: os.Environ(), Args: b}, nil)
	if err != nil {
		return err
	}
	if final.Kind == api.JobFailed {
		if final.Error != nil {
			return fmt.Errorf("%s: %s", final.Error.Code, final.Error.Message)
		}
		return fmt.Errorf("%s failed", verb)
	}
	return json.Unmarshal(final.Result, out)
}
