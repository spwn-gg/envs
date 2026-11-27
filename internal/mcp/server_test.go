package mcp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/mcp"
)

// fakeD is a daemon: lock jobs block until released or cancelled, sessions record whether they were closed.
type fakeD struct {
	mu       sync.Mutex
	reqs     []api.Request
	starts   []api.Request // jobs started without waiting (env_fork wait = false)
	touches  int
	sessions []*fakeStream
	reply    func(req api.Request) api.JobEvent
	block    chan struct{} // non-nil: lock jobs wait for it or for cancellation
	started  chan struct{}
}

type fakeStream struct {
	mu     sync.Mutex
	closed bool
	done   chan struct{}
}

func (f *fakeStream) Done() <-chan struct{} { return f.done }
func (f *fakeStream) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}
func (f *fakeStream) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *fakeD) Run(ctx context.Context, req api.Request, onEvent func(api.JobEvent)) (api.JobEvent, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	block, started := f.block, f.started
	f.mu.Unlock()
	if req.Verb == api.VerbLock && block != nil {
		if started != nil {
			close(started)
		}
		select {
		case <-block:
		case <-ctx.Done():
			return api.JobEvent{Kind: api.JobFailed, Error: &api.Error{Code: "cancelled", Message: "cancelled"}}, nil
		}
	}
	return f.reply(req), nil
}

func (f *fakeD) Start(ctx context.Context, req api.Request) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, req)
	return fmt.Sprintf("job-%d", len(f.starts)), nil
}

func (f *fakeD) Touch(ctx context.Context, t api.Target) error {
	f.mu.Lock()
	f.touches++
	f.mu.Unlock()
	return nil
}

func (f *fakeD) OpenSession(ctx context.Context, s api.Session) (mcp.SessionStream, error) {
	st := &fakeStream{done: make(chan struct{})}
	f.mu.Lock()
	f.sessions = append(f.sessions, st)
	f.mu.Unlock()
	return st, nil
}

// conn drives a Server over pipes like an MCP client on stdio.
type conn struct {
	t       *testing.T
	in      *io.PipeWriter
	mu      sync.Mutex
	replies map[string]chan json.RawMessage
	served  chan error
	nextID  int
}

func serve(t *testing.T, s *mcp.Server) *conn {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &conn{t: t, in: inW, replies: map[string]chan json.RawMessage{}, served: make(chan error, 1)}
	go func() {
		c.served <- s.Serve(context.Background(), inR, outW)
		outW.Close()
	}()
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var m struct {
				ID json.RawMessage `json:"id"`
			}
			line := append([]byte(nil), sc.Bytes()...)
			if json.Unmarshal(line, &m) != nil {
				continue
			}
			c.ch(string(m.ID)) <- line
		}
	}()
	return c
}

func (c *conn) ch(id string) chan json.RawMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.replies[id] == nil {
		c.replies[id] = make(chan json.RawMessage, 1)
	}
	return c.replies[id]
}

// send writes a request and returns its id.
func (c *conn) send(method string, params any) string {
	c.t.Helper()
	c.mu.Lock()
	c.nextID++
	id := fmt.Sprint(c.nextID)
	c.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.nextID, "method": method, "params": params})
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func (c *conn) wait(id string) map[string]any {
	c.t.Helper()
	select {
	case b := <-c.ch(id):
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			c.t.Fatal(err)
		}
		return m
	case <-time.After(10 * time.Second):
		c.t.Fatalf("no reply to %s", id)
		return nil
	}
}

func (c *conn) call(method string, params any) map[string]any {
	c.t.Helper()
	return c.wait(c.send(method, params))
}

// tool calls a tool and returns its text and whether it is an error.
func (c *conn) tool(name string, args any) (string, bool) {
	c.t.Helper()
	m := c.call("tools/call", map[string]any{"name": name, "arguments": args})
	res, ok := m["result"].(map[string]any)
	if !ok {
		c.t.Fatalf("tools/call %s: %v", name, m)
	}
	content := res["content"].([]any)[0].(map[string]any)
	return content["text"].(string), res["isError"] == true
}

func toolNames(m map[string]any) []string {
	var out []string
	for _, t := range m["result"].(map[string]any)["tools"].([]any) {
		out = append(out, t.(map[string]any)["name"].(string))
	}
	return out
}

func specWith(active int) *config.Spec {
	return &config.Spec{Agent: config.Agent{Tools: []string{"env_status", "env_logs", "env_exec", "env_reset",
		"env_snapshot", "env_fork", "env_lock", "env_unlock"}}, Limits: config.Limits{Active: active}}
}

func newFake() *fakeD {
	return &fakeD{reply: func(req api.Request) api.JobEvent {
		switch req.Verb {
		case api.VerbLock:
			return api.JobEvent{Kind: api.JobDone, Result: json.RawMessage(`{"state":"active","env":"aaaa","ports":{"web":41000},"urls":{"web":"http://web.aaaa.localhost:8642"}}`)}
		default:
			return api.JobEvent{Kind: api.JobDone, Result: json.RawMessage(`{"state":"parked","env":"aaaa","next":"bbbb"}`)}
		}
	}}
}

func TestServeInitializeAndToolList(t *testing.T) {
	for _, active := range []int{0, 1} {
		t.Run(fmt.Sprint("active=", active), func(t *testing.T) {
			s := mcp.New(mcp.Options{EnvID: "ENV", Spec: specWith(active), Daemon: newFake(), Version: "test",
				Status: func(context.Context, string) (json.RawMessage, error) { return json.RawMessage(`{}`), nil }})
			c := serve(t, s)
			init := c.call("initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{},
				"clientInfo": map[string]any{"name": "t", "version": "1"}})
			r := init["result"].(map[string]any)
			if r["protocolVersion"] != "2025-03-26" || r["serverInfo"].(map[string]any)["name"] != "spwn" {
				t.Errorf("initialize = %v", init)
			}
			_, _ = c.in.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"))
			names := toolNames(c.call("tools/list", map[string]any{}))
			// [agent].tools order, minus env_exec (not built, PRD 015 FR-7) and the lock tools while active = 0.
			want := []string{"env_status", "env_logs", "env_reset", "env_snapshot", "env_fork"}
			if active == 1 {
				want = append(want, "env_lock", "env_unlock")
			}
			if strings.Join(names, ",") != strings.Join(want, ",") {
				t.Errorf("tools = %v, want %v", names, want)
			}
			if active == 0 {
				m := c.call("tools/call", map[string]any{"name": "env_lock", "arguments": map[string]any{}})
				if m["error"] == nil {
					t.Errorf("hidden env_lock answered: %v", m)
				}
			}
			if m := c.call("bogus/method", nil); m["error"].(map[string]any)["code"].(float64) != -32601 /* method not found */ {
				t.Errorf("unknown method: %v", m)
			}
			c.in.Close()
			if err := <-c.served; err != nil {
				t.Errorf("serve: %v", err)
			}
		})
	}
}

func TestServeLockStatusAndTransportCloseReleases(t *testing.T) {
	f := newFake()
	status := `{"id":"ENV","state":"running","lock":{"state":"active","holder":"aaaa"}}`
	s := mcp.New(mcp.Options{EnvID: "ENV", Spec: specWith(1), Daemon: f, Session: api.Session{ID: "sess-1", PID: 7},
		Status: func(_ context.Context, id string) (json.RawMessage, error) { return json.RawMessage(status), nil }})
	c := serve(t, s)
	c.call("initialize", map[string]any{})

	text, isErr := c.tool("env_lock", map[string]any{"timeout": "5m"})
	if isErr || !strings.Contains(text, `"state":"active"`) || !strings.Contains(text, "41000") {
		t.Fatalf("env_lock = %s %v", text, isErr)
	}
	var a api.LockArgs
	_ = json.Unmarshal(f.reqs[0].Args, &a)
	if a.Session == nil || a.Session.ID != "sess-1" || a.ID != "ENV" || a.NoWait || a.Timeout != "5m" {
		t.Errorf("lock args = %+v", a)
	}
	if len(f.sessions) != 1 {
		t.Fatalf("sessions opened: %d", len(f.sessions))
	}
	// env_status carries the lock object and renews the lease.
	text, isErr = c.tool("env_status", nil)
	if isErr || !strings.Contains(text, `"lock":{"state":"active"`) || f.touches != 1 {
		t.Errorf("env_status = %s %v (touches %d)", text, isErr, f.touches)
	}
	if text, isErr := c.tool("env_lock", map[string]any{"timeout": "soon"}); !isErr || !strings.Contains(text, "duration") {
		t.Errorf("bad timeout: %s %v", text, isErr)
	}

	// A second env_lock blocks; env_status still answers meanwhile; closing stdin cancels it and closes the session.
	f.mu.Lock()
	f.block, f.started = make(chan struct{}), make(chan struct{})
	started := f.started
	f.mu.Unlock()
	lockID := c.send("tools/call", map[string]any{"name": "env_lock", "arguments": map[string]any{}})
	<-started
	if _, isErr := c.tool("env_status", nil); isErr {
		t.Error("env_status failed while env_lock waits")
	}
	if f.sessions[0].isClosed() {
		t.Fatal("session closed while the transport is open")
	}
	c.in.Close()
	if err := <-c.served; err != nil {
		t.Fatalf("serve: %v", err)
	}
	if !f.sessions[0].isClosed() {
		t.Error("closing the transport did not close the session (the lock would not be released)")
	}
	if m := c.wait(lockID); m["result"].(map[string]any)["isError"] != true {
		t.Errorf("waiting env_lock after the transport closed: %v", m)
	}
}

func TestServeLockLostAndUnlockAndUnscoped(t *testing.T) {
	f := newFake()
	f.reply = func(req api.Request) api.JobEvent {
		if req.Verb == api.VerbLock {
			return api.JobEvent{Kind: api.JobFailed, Error: &api.Error{Code: api.CodeLockLost,
				Message: "env aaaa lost its lock: its lease expired after 30m0s of silence; bbbb holds it now; call env_lock (or `spwn lock`) to get it back"}}
		}
		return api.JobEvent{Kind: api.JobDone, Result: json.RawMessage(`{"state":"parked","env":"aaaa","next":"bbbb"}`)}
	}
	s := mcp.New(mcp.Options{EnvID: "ENV", Spec: specWith(1), Daemon: f, Session: api.Session{ID: "s"}})
	c := serve(t, s)
	text, isErr := c.tool("env_lock", nil)
	if !isErr || !strings.Contains(text, "lock_lost") || !strings.Contains(text, "bbbb holds it now") {
		t.Errorf("lost lock: %s %v", text, isErr)
	}
	text, isErr = c.tool("env_unlock", nil)
	if isErr || !strings.Contains(text, `"state":"parked"`) || !strings.Contains(text, `"next":"bbbb"`) {
		t.Errorf("env_unlock = %s %v", text, isErr)
	}
	var ua api.UnlockArgs
	_ = json.Unmarshal(f.reqs[len(f.reqs)-1].Args, &ua)
	if ua.KeepRunning {
		t.Error("env_unlock kept the env running")
	}
	c.in.Close()
	<-c.served

	u := mcp.New(mcp.Options{Unscoped: "no spwn.toml in /tmp", Spec: specWith(1), Daemon: f})
	uc := serve(t, u)
	if text, isErr := uc.tool("env_status", nil); !isErr || !strings.Contains(text, "SPWN_ENV_ID") {
		t.Errorf("unscoped: %s %v", text, isErr)
	}
	uc.in.Close()
	<-uc.served
}
