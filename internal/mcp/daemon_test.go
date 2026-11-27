package mcp_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/client"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/daemon"
	"github.com/spwn-gg/envs/internal/drivers/drivertest"
	"github.com/spwn-gg/envs/internal/engine"
	"github.com/spwn-gg/envs/internal/mcp"
	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/registry"
)

type world struct {
	t     *testing.T
	dirs  paths.Dirs
	c     *client.Client
	store *registry.FileStore
}

func startWorld(t *testing.T) *world {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxyPort := l.Addr().(*net.TCPAddr).Port
	l.Close()
	base := t.TempDir()
	dirs := paths.Dirs{State: filepath.Join(base, "state"), DataRoot: filepath.Join(base, "state", "data"),
		Socket: filepath.Join(os.TempDir(), "spwn-mcp-"+filepath.Base(base), "d.sock")}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(dirs.Socket)) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- daemon.Serve(ctx, daemon.Options{Dirs: dirs, IdleTimeout: time.Hour, Version: "test", Runtime: drivertest.New(),
			User: paths.UserConfig{PortLow: 44000, PortHigh: 44999, ProxyListen: proxyPort}})
	}()
	w := &world{t: t, dirs: dirs, c: client.New(dirs.Socket), store: registry.Open(dirs.State)}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := w.c.Status(ctx); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() { cancel(); <-done })
	return w
}

// up brings a new worktree's env up with --no-wait and returns its id.
func (w *world) up(t *testing.T) (string, *config.Spec) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "spwn.yaml")
	if err := os.WriteFile(path, []byte(`version: 1
name: mcplock

services:
  worker:
    run: echo up; exec sleep 1000
    ports: [web]
    volumes: [store]
    healthcheck: { log: up }

volumes:
  store:

limits:
  active: 1
`), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, diags, err := config.Load(context.Background(), path, config.LoadOptions{})
	if err != nil || config.HasErrors(diags) {
		t.Fatalf("spec: %v %v", err, diags)
	}
	args, _ := json.Marshal(api.UpArgs{Spec: path, NoWait: true})
	final, err := w.c.Run(context.Background(), api.Request{Verb: api.VerbUp, Cwd: root, Environ: os.Environ(), Args: args}, nil)
	if err != nil || final.Kind != api.JobDone {
		t.Fatalf("up: %v %+v", err, final.Error)
	}
	var st struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(final.Result, &st)
	t.Cleanup(func() {
		b, _ := json.Marshal(api.DownArgs{Target: api.Target{ID: st.ID}, Force: true})
		_, _ = w.c.Run(context.Background(), api.Request{Verb: api.VerbDown, Cwd: root, Environ: os.Environ(), Args: b}, nil)
	})
	return st.ID, spec
}

func (w *world) server(envID string, spec *config.Spec, sess string) *mcp.Server {
	eng := engine.New(engine.Deps{Store: w.store})
	return mcp.New(mcp.Options{EnvID: envID, Spec: spec, SpecPath: spec.File, Session: api.Session{ID: sess, PID: os.Getpid()},
		Daemon: mcp.ClientDaemon{Get: func(context.Context) (*client.Client, error) { return w.c, nil }},
		Status: func(ctx context.Context, id string) (json.RawMessage, error) {
			st, err := eng.Status(ctx, id, "", nil)
			if err != nil {
				return nil, err
			}
			return json.Marshal(st)
		},
		Logs: func(ctx context.Context, id string, in mcp.LogsInput, wr io.Writer) error {
			var services []string
			if in.Service != "" {
				services = []string{in.Service}
			}
			return eng.Logs(ctx, engine.LogsOptions{ID: id, Services: services, Lines: in.Lines, Grep: in.Grep}, wr)
		}})
}

func (w *world) state(id string) *registry.Env {
	w.t.Helper()
	env, err := w.store.Get(context.Background(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return env
}

// TestMCPLockAgainstDaemon is PRD 013 acceptance 3 and 4 through the MCP server: env_lock on the waiting env
// blocks until the holder's env_unlock and returns ports and URLs; env_status on the former holder says parked;
// closing the holder's stdio transport releases its lock and resumes the head of the queue.
func TestMCPLockAgainstDaemon(t *testing.T) {
	w := startWorld(t)
	a, specA := w.up(t)
	b, specB := w.up(t)
	ma := serve(t, w.server(a, specA, "mcp-a"))
	mb := serve(t, w.server(b, specB, "mcp-b"))

	lockB := mb.send("tools/call", map[string]any{"name": "env_lock", "arguments": map[string]any{"timeout": "30s"}})
	select {
	case m := <-mb.ch(lockB):
		t.Fatalf("env_lock returned while A held the slot: %s", m)
	case <-time.After(500 * time.Millisecond):
	}
	text, isErr := ma.tool("env_unlock", nil)
	if isErr || !strings.Contains(text, `"state":"parked"`) {
		t.Fatalf("env_unlock: %s", text)
	}
	res := mb.wait(lockB)["result"].(map[string]any)
	out := res["structuredContent"].(map[string]any)
	if res["isError"] == true || out["state"] != "active" || out["ports"].(map[string]any)["web"] == nil ||
		out["urls"].(map[string]any)["web"] == nil {
		t.Fatalf("env_lock result: %v", res)
	}
	text, _ = ma.tool("env_status", nil)
	var st struct {
		Lock struct {
			State  string `json:"state"`
			Holder string `json:"holder"`
		} `json:"lock"`
	}
	if err := json.Unmarshal([]byte(text), &st); err != nil || st.Lock.State != "parked" || st.Lock.Holder != w.state(b).Slug {
		t.Fatalf("env_status of the former holder: %s", text)
	}

	// A queues behind B (as its MCP session); B's transport closes and A gets the slot.
	if text, isErr := ma.tool("env_lock", map[string]any{"wait": false}); isErr || !strings.Contains(text, `"waiting"`) {
		t.Fatalf("env_lock wait=false: %s", text)
	}
	closed := time.Now()
	mb.in.Close()
	if err := <-mb.served; err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for w.state(a).State != registry.StateRunning {
		if time.Now().After(deadline) {
			t.Fatalf("A is %s after B's transport closed", w.state(a).State)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if took := time.Since(closed); took > daemon.LockTickInterval+3*time.Second {
		t.Errorf("hand-over after the transport closed took %s", took)
	}
	if env := w.state(b); !env.Parked() {
		t.Errorf("B after its transport closed: %s %q", env.State, env.StoppedReason)
	}
	ma.in.Close()
	<-ma.served
}

// TestMCPSnapshotResetLogsAgainstDaemon is PRD 015 through a real daemon: env_logs reads the service's log,
// env_snapshot saves the env's volume, and env_reset to that snapshot leaves the env running.
func TestMCPSnapshotResetLogsAgainstDaemon(t *testing.T) {
	w := startWorld(t)
	a, specA := w.up(t)
	ma := serve(t, w.server(a, specA, "mcp-a"))
	defer func() { ma.in.Close(); <-ma.served }()

	text, isErr := ma.tool("env_logs", map[string]any{"service": "worker", "lines": 5})
	var logs mcp.LogsOutput
	if isErr || json.Unmarshal([]byte(text), &logs) != nil || !strings.Contains(logs.Text, "up") || logs.Lines < 1 {
		t.Fatalf("env_logs = %s %v", text, isErr)
	}
	if text, isErr := ma.tool("env_logs", map[string]any{"grep": "["}); !isErr {
		t.Errorf("bad grep accepted: %s", text)
	}

	text, isErr = ma.tool("env_snapshot", map[string]any{"name": "good"})
	var meta struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if isErr || json.Unmarshal([]byte(text), &meta) != nil || meta.ID == "" || meta.Name != "good" {
		t.Fatalf("env_snapshot = %s %v", text, isErr)
	}

	text, isErr = ma.tool("env_reset", map[string]any{"to": meta.ID})
	var st struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if isErr || json.Unmarshal([]byte(text), &st) != nil || st.ID != a {
		t.Fatalf("env_reset = %s %v", text, isErr)
	}
	deadline := time.Now().Add(10 * time.Second)
	for w.state(a).State != registry.StateRunning {
		if time.Now().After(deadline) {
			t.Fatalf("env is %s after env_reset", w.state(a).State)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if text, isErr := ma.tool("env_reset", map[string]any{"to": "nope"}); !isErr {
		t.Errorf("reset to an unknown snapshot succeeded: %s", text)
	}
}
