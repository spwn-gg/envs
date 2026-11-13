package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/client"
	"github.com/spwn-gg/envs/internal/config"
)

// Tool names the server registers.
const (
	ToolEnvStatus   = "env_status"
	ToolEnvLogs     = "env_logs"
	ToolEnvExec     = "env_exec"
	ToolEnvReset    = "env_reset"
	ToolEnvSnapshot = "env_snapshot"
	ToolEnvFork     = "env_fork"
	ToolEnvDestroy  = "env_destroy"
)

// served are the tools this build answers. The others in [agent].tools arrive with R9 and are not listed.
var served = []string{ToolEnvStatus, ToolEnvLock, ToolEnvUnlock}

// ProtocolVersion is the MCP revision the server speaks when the client asks for one it does not know.
const ProtocolVersion = "2025-06-18"

var knownVersions = []string{"2024-11-05", "2025-03-26", "2025-06-18"}

// Daemon is what the server needs from the daemon: jobs, lease renewal and the session stream that holds its env
// lock (PRD 013 FR-6). *client.Client satisfies it through ClientDaemon.
type Daemon interface {
	LockClient
	Touch(ctx context.Context, t api.Target) error
	OpenSession(ctx context.Context, s api.Session) (SessionStream, error)
}

// SessionStream is an open session; closing it releases the locks only this session holds.
type SessionStream interface {
	Done() <-chan struct{}
	Close() error
}

// ClientDaemon adapts a daemon client, obtained on first use (so serving does not start a daemon by itself).
type ClientDaemon struct {
	Get func(ctx context.Context) (*client.Client, error)
}

// Run implements Daemon.
func (d ClientDaemon) Run(ctx context.Context, req api.Request, onEvent func(api.JobEvent)) (api.JobEvent, error) {
	c, err := d.Get(ctx)
	if err != nil {
		return api.JobEvent{}, err
	}
	return c.Run(ctx, req, onEvent)
}

// Touch implements Daemon.
func (d ClientDaemon) Touch(ctx context.Context, t api.Target) error {
	c, err := d.Get(ctx)
	if err != nil {
		return err
	}
	return c.Touch(ctx, t)
}

// OpenSession implements Daemon.
func (d ClientDaemon) OpenSession(ctx context.Context, s api.Session) (SessionStream, error) {
	c, err := d.Get(ctx)
	if err != nil {
		return nil, err
	}
	return c.OpenSession(ctx, s)
}

var _ SessionStream = (*client.SessionStream)(nil)

// Options configures a Server.
type Options struct {
	// EnvID is the env the session is scoped to, after resolution; empty when none could be resolved, and every
	// tool then says how to scope the server.
	EnvID string
	// Unscoped explains why EnvID is empty.
	Unscoped string
	// EnableDestroy turns on env_destroy, which is off by default.
	EnableDestroy bool
	// Spec is the env's spec: [agent].tools and [limits].active decide the tool list.
	Spec   *config.Spec
	Daemon Daemon
	// Status returns the env's status JSON (with its lock object, PRD 013 FR-13); it reads the registry and must
	// not write it.
	Status func(ctx context.Context, envID string) (json.RawMessage, error)
	// Session identifies this server to the daemon; the env lock it takes is held while its session stream is
	// open, which is while this server's stdio transport is (PRD 013 FR-6).
	Session api.Session
	// Version is reported in serverInfo.
	Version string
}

// Server is one agent session's MCP server.
type Server struct {
	opts Options

	sessMu  sync.Mutex
	stream  SessionStream
	stopped bool
}

// New returns a Server.
func New(opts Options) *Server {
	return &Server{opts: opts}
}

// Lock is the env_lock tool for the server's env.
func (s *Server) Lock(ctx context.Context, in LockInput) (LockOutput, error) {
	if err := s.scoped(); err != nil {
		return LockOutput{}, err
	}
	if err := s.ensureSession(ctx); err != nil {
		return LockOutput{}, err
	}
	return envLock(ctx, s.opts.Daemon, s.opts.EnvID, s.opts.Session, in)
}

// Unlock is the env_unlock tool for the server's env.
func (s *Server) Unlock(ctx context.Context) (UnlockOutput, error) {
	if err := s.scoped(); err != nil {
		return UnlockOutput{}, err
	}
	return envUnlock(ctx, s.opts.Daemon, s.opts.EnvID)
}

// Status is the env_status tool: the env's status with its lock object; the call renews the lock's lease.
func (s *Server) Status(ctx context.Context) (json.RawMessage, error) {
	if err := s.scoped(); err != nil {
		return nil, err
	}
	if s.opts.Daemon != nil {
		_ = s.opts.Daemon.Touch(ctx, api.Target{ID: s.opts.EnvID})
	}
	return s.opts.Status(ctx, s.opts.EnvID)
}

func (s *Server) scoped() error {
	if s.opts.EnvID != "" {
		return nil
	}
	why := s.opts.Unscoped
	if why == "" {
		why = "no env found"
	}
	return fmt.Errorf("this MCP server has no env (%s): start `spwn mcp` in the env's worktree, or set SPWN_ENV_ID", why)
}

// ensureSession opens the session stream before the first lock, and again after a daemon restart closed it (the
// next daemon keeps the lock while this process lives, NFR-3).
func (s *Server) ensureSession(ctx context.Context) error {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	if s.stopped {
		return errors.New("the MCP transport is closed")
	}
	if s.stream != nil {
		select {
		case <-s.stream.Done():
			_ = s.stream.Close()
			s.stream = nil
		default:
			return nil
		}
	}
	st, err := s.opts.Daemon.OpenSession(ctx, s.opts.Session)
	if err != nil {
		return fmt.Errorf("opening the MCP session with the spwn daemon: %w", err)
	}
	s.stream = st
	return nil
}

// closeSession ends the session: the daemon releases the locks only it held (FR-6).
func (s *Server) closeSession() {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	s.stopped = true
	if s.stream != nil {
		_ = s.stream.Close()
		s.stream = nil
	}
}

// Tools lists the tools this server answers for its spec.
func (s *Server) Tools() []string {
	if s.opts.Spec == nil {
		return []string{ToolEnvStatus}
	}
	var out []string
	for _, t := range Tools(s.opts.Spec, s.opts.EnableDestroy) {
		if slices.Contains(served, t) {
			out = append(out, t)
		}
	}
	return out
}

// rpcMessage is a JSON-RPC 2.0 request, notification or response.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// JSON-RPC error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// Serve runs the stdio transport (newline-delimited JSON-RPC 2.0 messages, MCP's stdio framing) on in and out
// until ctx is done or in closes. Tool calls run concurrently, so env_status answers while env_lock waits. When the
// transport closes, calls in flight are cancelled (a waiting env_lock leaves the queue) and the session stream is
// closed, which releases the env lock this server held (PRD 013 FR-6).
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	callCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
		s.closeSession()
	}()
	var outMu sync.Mutex
	enc := json.NewEncoder(out)
	send := func(m rpcMessage) {
		m.JSONRPC = "2.0"
		outMu.Lock()
		defer outMu.Unlock()
		_ = enc.Encode(m)
	}
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		r := bufio.NewReaderSize(in, 64*1024)
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 0 {
				select {
				case lines <- line:
				case <-callCtx.Done():
					return
				}
			}
			if err != nil {
				readErr <- err
				return
			}
		}
	}()
	for {
		var line []byte
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readErr:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		case line = <-lines:
		}
		var m rpcMessage
		if err := json.Unmarshal(line, &m); err != nil {
			if len(trimSpace(line)) > 0 {
				send(rpcMessage{ID: json.RawMessage("null"), Error: &rpcError{Code: codeParse, Message: "parse error: " + err.Error()}})
			}
			continue
		}
		if m.Method == "" {
			continue // a response to something we never sent
		}
		notification := len(m.ID) == 0
		if m.Method == "tools/call" && !notification {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, rerr := s.callTool(callCtx, m.Params)
				send(rpcMessage{ID: m.ID, Result: res, Error: rerr})
			}()
			continue
		}
		res, rerr := s.handle(m)
		if !notification {
			send(rpcMessage{ID: m.ID, Result: res, Error: rerr})
		}
	}
}

func trimSpace(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\n' || b[0] == '\r' || b[0] == '\t') {
		b = b[1:]
	}
	return b
}

func (s *Server) handle(m rpcMessage) (any, *rpcError) {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		v := ProtocolVersion
		if slices.Contains(knownVersions, p.ProtocolVersion) {
			v = p.ProtocolVersion
		}
		version := s.opts.Version
		if version == "" {
			version = "dev"
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "spwn", "version": version},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		var tools []map[string]any
		for _, t := range s.Tools() {
			tools = append(tools, toolDefs[t])
		}
		if tools == nil {
			tools = []map[string]any{}
		}
		return map[string]any{"tools": tools}, nil
	case "notifications/initialized", "notifications/cancelled":
		return nil, nil
	}
	if m.JSONRPC != "2.0" {
		return nil, &rpcError{Code: codeInvalidRequest, Message: "not JSON-RPC 2.0"}
	}
	return nil, &rpcError{Code: codeMethodNotFound, Message: "unknown method " + m.Method}
}

var emptyObject = map[string]any{"type": "object", "properties": map[string]any{}}

var toolDefs = map[string]map[string]any{
	ToolEnvStatus: {
		"name": ToolEnvStatus,
		"description": "Your env's state, services, ports, URLs and volumes, and its env lock: whether you hold it " +
			"(lock.state active), wait for it, or are parked.",
		"inputSchema": emptyObject,
	},
	ToolEnvLock: {
		"name": ToolEnvLock,
		"description": "Take this repo's env lock before you use the env. Returns when your env is running, with its " +
			"ports and URLs; waits while another session holds the lock (wait = false returns your queue position).",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
			"wait":    map[string]any{"type": "boolean", "default": true, "description": "wait for the slot (default true)"},
			"timeout": map[string]any{"type": "string", "default": "10m", "description": "how long to wait, e.g. \"10m\""},
		}},
	},
	ToolEnvUnlock: {
		"name": ToolEnvUnlock,
		"description": "Give the env lock back when your task is done. Your env is parked (services stopped, volumes, " +
			"ports and URLs kept) and the next waiting session gets the slot.",
		"inputSchema": emptyObject,
	},
}

// callTool runs one tools/call. Tool failures are results with isError (MCP's convention), so the agent reads the
// message, such as the lock-lost error naming the new holder (FR-6).
func (s *Server) callTool(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "bad tools/call params: " + err.Error()}
	}
	if !slices.Contains(s.Tools(), p.Name) {
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown tool " + p.Name}
	}
	var out any
	var err error
	switch p.Name {
	case ToolEnvStatus:
		out, err = s.Status(ctx)
	case ToolEnvLock:
		var in LockInput
		if len(p.Arguments) > 0 {
			if jerr := json.Unmarshal(p.Arguments, &in); jerr != nil {
				return nil, &rpcError{Code: codeInvalidParams, Message: "env_lock arguments: " + jerr.Error()}
			}
		}
		if in.Timeout != "" {
			if _, perr := time.ParseDuration(in.Timeout); perr != nil {
				return toolError(fmt.Errorf("timeout %q: want a duration such as \"10m\"", in.Timeout)), nil
			}
		}
		out, err = s.Lock(ctx, in)
	case ToolEnvUnlock:
		out, err = s.Unlock(ctx)
	}
	if err != nil {
		return toolError(err), nil
	}
	b, merr := json.Marshal(out)
	if merr != nil {
		return toolError(merr), nil
	}
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(b)}},
		"structuredContent": json.RawMessage(b),
		"isError":           false,
	}, nil
}

func toolError(err error) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": err.Error()}},
		"isError": true,
	}
}
