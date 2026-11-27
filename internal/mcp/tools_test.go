package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/mcp"
)

func TestServedLeavesOutWhatIsNotBuilt(t *testing.T) {
	if got := mcp.Served(nil, true); !reflect.DeepEqual(got, []string{"env_status"}) {
		t.Errorf("nil spec: %v", got)
	}
	spec := specWith(1)
	got := mcp.Served(spec, true)
	want := []string{"env_status", "env_logs", "env_reset", "env_snapshot", "env_fork", "env_lock", "env_unlock"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Served = %v, want %v (env_exec and env_destroy are not built)", got, want)
	}
	spec.Agent.Tools = []string{"env_fork", "env_status"} // the spec's order and selection win
	if got := mcp.Served(spec, false); !reflect.DeepEqual(got, []string{"env_fork", "env_status"}) {
		t.Errorf("narrowed tools: %v", got)
	}
}

// jobFake answers each verb with a canned result and records what was asked.
func jobFake() *fakeD {
	return &fakeD{reply: func(req api.Request) api.JobEvent {
		switch req.Verb {
		case api.VerbFork:
			return api.JobEvent{Kind: api.JobDone, Result: json.RawMessage(`{"id":"CHILD","slug":"cccc","parent":"ENV","worktree":"/wt/forks/cccc","ports":{"web":41002},"urls":{"web":"http://web.cccc.localhost:8642"},"pause_ms":12}`)}
		case api.VerbReset:
			return api.JobEvent{Kind: api.JobDone, Result: json.RawMessage(`{"id":"ENV","state":"running"}`)}
		case api.VerbSnapshot:
			return api.JobEvent{Kind: api.JobDone, Result: json.RawMessage(`{"id":"snap-1","name":"good","entries":["store"],"size":4096}`)}
		}
		return api.JobEvent{Kind: api.JobFailed, Error: &api.Error{Code: "unexpected", Message: req.Verb}}
	}}
}

func TestForkResetSnapshotRunDaemonJobs(t *testing.T) {
	f := jobFake()
	s := mcp.New(mcp.Options{EnvID: "ENV", Spec: specWith(0), Daemon: f, SpecPath: "/wt/spwn.toml"})
	c := serve(t, s)
	defer func() { c.in.Close(); <-c.served }()

	text, isErr := c.tool("env_fork", map[string]any{"name": "try-migration", "worktree": "shared"})
	if isErr || !strings.Contains(text, `"slug":"cccc"`) || !strings.Contains(text, "41002") || !strings.Contains(text, "web.cccc.localhost") {
		t.Fatalf("env_fork = %s %v", text, isErr)
	}
	var fa api.ForkArgs
	_ = json.Unmarshal(f.reqs[0].Args, &fa)
	if f.reqs[0].Verb != api.VerbFork || fa.ID != "ENV" || fa.Spec != "/wt/spwn.toml" || fa.Label != "try-migration" || fa.Mode != "shared" {
		t.Errorf("fork args = %+v", fa)
	}
	if f.reqs[0].Cwd == "" || len(f.reqs[0].Environ) == 0 {
		t.Error("the fork request does not carry the agent's cwd and environment (design 1.1)")
	}
	if text, isErr := c.tool("env_fork", map[string]any{"worktree": "branch"}); !isErr || !strings.Contains(text, "clone") {
		t.Errorf("bad worktree mode: %s %v", text, isErr)
	}
	text, isErr = c.tool("env_fork", map[string]any{"wait": false, "name": "bg"})
	if isErr || !strings.Contains(text, `"job_id":"job-1"`) || len(f.starts) != 1 || f.starts[0].Verb != api.VerbFork {
		t.Errorf("env_fork wait=false = %s %v (starts %d)", text, isErr, len(f.starts))
	}

	text, isErr = c.tool("env_reset", map[string]any{"to": "snap-1"})
	if isErr || !strings.Contains(text, `"state":"running"`) {
		t.Fatalf("env_reset = %s %v", text, isErr)
	}
	var ra api.ResetArgs
	_ = json.Unmarshal(f.reqs[len(f.reqs)-1].Args, &ra)
	if f.reqs[len(f.reqs)-1].Verb != api.VerbReset || ra.ID != "ENV" || ra.To != "snap-1" || ra.Spec != "/wt/spwn.toml" {
		t.Errorf("reset args = %+v", ra)
	}

	text, isErr = c.tool("env_snapshot", map[string]any{"name": "good"})
	if isErr || !strings.Contains(text, `"id":"snap-1"`) {
		t.Fatalf("env_snapshot = %s %v", text, isErr)
	}
	var sa api.SnapshotArgs
	_ = json.Unmarshal(f.reqs[len(f.reqs)-1].Args, &sa)
	if f.reqs[len(f.reqs)-1].Verb != api.VerbSnapshot || sa.ID != "ENV" || sa.Name != "good" {
		t.Errorf("snapshot args = %+v", sa)
	}
	// Malformed arguments are a JSON-RPC error, not a tool result.
	m := c.call("tools/call", map[string]any{"name": "env_reset", "arguments": map[string]any{"to": 7}})
	if m["error"] == nil {
		t.Errorf("bad argument type accepted: %v", m)
	}
}

func TestFailedJobIsAToolError(t *testing.T) {
	f := &fakeD{reply: func(req api.Request) api.JobEvent {
		return api.JobEvent{Kind: api.JobFailed, Error: &api.Error{Code: "max_forks",
			Message: "env aaaa already has 4 live forks ([agent] max_forks); `spwn down --env <slug>` one first"}}
	}}
	c := serve(t, mcp.New(mcp.Options{EnvID: "ENV", Spec: specWith(0), Daemon: f}))
	defer func() { c.in.Close(); <-c.served }()
	text, isErr := c.tool("env_fork", nil)
	if !isErr || !strings.Contains(text, "max_forks") || !strings.Contains(text, "4 live forks") {
		t.Errorf("failed fork = %s %v", text, isErr)
	}
}

func TestLogsReadsThroughTheEngineWithDefaults(t *testing.T) {
	var got []mcp.LogsInput
	logs := func(ctx context.Context, envID string, in mcp.LogsInput, w io.Writer) error {
		if envID != "ENV" {
			return errors.New("wrong env " + envID)
		}
		got = append(got, in)
		if in.Grep == "[" {
			return errors.New("error parsing regexp: missing closing ]")
		}
		_, err := io.WriteString(w, "worker | up\nworker | listening")
		return err
	}
	spec := specWith(0)
	spec.Agent.LogsTail = 50
	c := serve(t, mcp.New(mcp.Options{EnvID: "ENV", Spec: spec, Daemon: newFake(), Logs: logs}))
	defer func() { c.in.Close(); <-c.served }()

	text, isErr := c.tool("env_logs", nil)
	var out mcp.LogsOutput
	if isErr || json.Unmarshal([]byte(text), &out) != nil || out.Lines != 2 || !strings.Contains(out.Text, "listening") {
		t.Fatalf("env_logs = %s %v", text, isErr)
	}
	if _, isErr := c.tool("env_logs", map[string]any{"service": "worker", "lines": 3, "grep": "up"}); isErr {
		t.Error("env_logs with arguments failed")
	}
	if text, isErr := c.tool("env_logs", map[string]any{"grep": "["}); !isErr || !strings.Contains(text, "regexp") {
		t.Errorf("bad grep: %s %v", text, isErr)
	}
	if text, isErr := c.tool("env_logs", map[string]any{"lines": -1}); !isErr {
		t.Errorf("negative lines accepted: %s", text)
	}
	want := []mcp.LogsInput{{Lines: 50}, {Service: "worker", Lines: 3, Grep: "up"}, {Lines: 50, Grep: "["}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("logs requests = %+v, want %+v", got, want)
	}

	plain := serve(t, mcp.New(mcp.Options{EnvID: "ENV", Spec: &config.Spec{Agent: config.Agent{Tools: []string{"env_logs"}}}, Daemon: newFake()}))
	defer func() { plain.in.Close(); <-plain.served }()
	if text, isErr := plain.tool("env_logs", nil); !isErr || !strings.Contains(text, "not available") {
		t.Errorf("env_logs without a reader: %s %v", text, isErr)
	}
}

func TestEveryToolSaysHowToScopeAnUnscopedServer(t *testing.T) {
	c := serve(t, mcp.New(mcp.Options{Unscoped: "no spwn.toml in /tmp", Spec: specWith(1), Daemon: newFake(),
		Logs: func(context.Context, string, mcp.LogsInput, io.Writer) error { return nil }}))
	defer func() { c.in.Close(); <-c.served }()
	for _, tool := range []string{"env_status", "env_logs", "env_reset", "env_snapshot", "env_fork", "env_lock", "env_unlock"} {
		if text, isErr := c.tool(tool, nil); !isErr || !strings.Contains(text, "SPWN_ENV_ID") || !strings.Contains(text, "no spwn.toml in /tmp") {
			t.Errorf("%s unscoped = %s %v", tool, text, isErr)
		}
	}
}
