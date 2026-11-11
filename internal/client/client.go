package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/job"
	"github.com/spwn-gg/envs/internal/proxy"
)

// Client talks to the daemon over its Unix socket.
type Client struct {
	socket string
	hc     *http.Client
}

// New returns a client for the daemon at socket; it does not connect yet.
func New(socket string) *Client {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}
	return &Client{socket: socket, hc: &http.Client{Transport: tr}}
}

// ErrNoDaemon means nothing answers on the socket.
var ErrNoDaemon = errors.New("no spwn daemon running")

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://spwn"+path, rd)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNoDaemon, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var r api.Response
		_ = json.NewDecoder(resp.Body).Decode(&r)
		if r.Error != nil {
			return &Error{Err: *r.Error}
		}
		return fmt.Errorf("daemon: %s", resp.Status)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// Error is a failure the daemon reported.
type Error struct{ Err api.Error }

func (e *Error) Error() string { return e.Err.Message }

// Status reports the daemon's status, or ErrNoDaemon.
func (c *Client) Status(ctx context.Context) (api.DaemonStatus, error) {
	var st api.DaemonStatus
	err := c.do(ctx, http.MethodGet, "/v1/status", nil, &st)
	return st, err
}

// Routes returns the proxy's route table.
func (c *Client) Routes(ctx context.Context) ([]proxy.Route, error) {
	var rs []proxy.Route
	err := c.do(ctx, http.MethodGet, "/v1/routes", nil, &rs)
	return rs, err
}

// Jobs lists the daemon's retained jobs.
func (c *Client) Jobs(ctx context.Context) ([]job.Job, error) {
	var js []job.Job
	err := c.do(ctx, http.MethodGet, "/v1/jobs", nil, &js)
	return js, err
}

// Cancel cancels a job.
func (c *Client) Cancel(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/jobs/"+id+"/cancel", nil, nil)
}

// Shutdown asks the daemon to exit; services keep running.
func (c *Client) Shutdown(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/shutdown", nil, nil)
}

// Reexec asks the daemon to re-execute itself as binary.
func (c *Client) Reexec(ctx context.Context, binary string) error {
	return c.do(ctx, http.MethodPost, "/v1/reexec", api.ReexecArgs{Binary: binary}, nil)
}

// Start starts a job and returns its id without waiting (--detach).
func (c *Client) Start(ctx context.Context, req api.Request) (string, error) {
	var r api.Response
	if err := c.do(ctx, http.MethodPost, "/v1/jobs?detach=1", req, &r); err != nil {
		return "", err
	}
	return r.JobID, nil
}

// Run starts a job and streams its events to onEvent until it finishes. If ctx is cancelled (Ctrl-C), the job is
// cancelled and Run keeps reading until the job's final event, so the caller reports how it ended (PRD 007 FR-8).
func (c *Client) Run(ctx context.Context, req api.Request, onEvent func(api.JobEvent)) (api.JobEvent, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return api.JobEvent{}, err
	}
	return c.stream(ctx, http.MethodPost, "/v1/jobs", bytes.NewReader(b), onEvent)
}

// Attach follows a running or finished job's events from the start.
func (c *Client) Attach(ctx context.Context, id string, onEvent func(api.JobEvent)) (api.JobEvent, error) {
	return c.stream(ctx, http.MethodGet, "/v1/jobs/"+id+"/events", nil, onEvent)
}

func (c *Client) stream(ctx context.Context, method, path string, body io.Reader, onEvent func(api.JobEvent)) (api.JobEvent, error) {
	// The stream must outlive ctx: on cancellation we cancel the job and read on until it ends.
	req, err := http.NewRequestWithContext(context.WithoutCancel(ctx), method, "http://spwn"+path, body)
	if err != nil {
		return api.JobEvent{}, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return api.JobEvent{}, fmt.Errorf("%w: %v", ErrNoDaemon, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var r api.Response
		_ = json.NewDecoder(resp.Body).Decode(&r)
		if r.Error != nil {
			return api.JobEvent{}, &Error{Err: *r.Error}
		}
		return api.JobEvent{}, fmt.Errorf("daemon: %s", resp.Status)
	}
	events := make(chan api.JobEvent)
	readErr := make(chan error, 1)
	go func() {
		defer close(events)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var ev api.JobEvent
			if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
				readErr <- err
				return
			}
			events <- ev
		}
		readErr <- sc.Err()
	}()
	jobID := ""
	cancelled := false
	done := ctx.Done()
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				if err := <-readErr; err != nil {
					return api.JobEvent{}, err
				}
				return api.JobEvent{}, errors.New("the daemon closed the stream before the job finished")
			}
			if ev.Kind == api.JobStarted {
				jobID = ev.JobID
				if cancelled {
					_ = c.Cancel(context.Background(), jobID)
				}
				continue
			}
			if onEvent != nil {
				onEvent(ev)
			}
			if ev.Kind == api.JobDone || ev.Kind == api.JobFailed {
				return ev, nil
			}
		case <-done:
			done = nil
			cancelled = true
			if jobID != "" {
				_ = c.Cancel(context.Background(), jobID)
			}
		}
	}
}

// EnsureOptions configures Ensure.
type EnsureOptions struct {
	// Socket and StateDir locate the daemon.
	Socket   string
	StateDir string
	// Version is this binary's fingerprint; a daemon of another version is asked to re-exec as Exe.
	Version string
	Exe     string
	// Env is the environment a newly started daemon inherits.
	Env []string
	// Wait bounds how long to wait for the daemon; default 10 s.
	Wait time.Duration
}

// Ensure returns a client for a daemon running this binary's version, starting one if none answers and asking a
// daemon of another version to re-exec (PRD 007 FR-1, FR-6).
func Ensure(ctx context.Context, opts EnsureOptions) (*Client, error) {
	if opts.Wait == 0 {
		opts.Wait = 10 * time.Second
	}
	c := New(opts.Socket)
	st, err := c.Status(ctx)
	if err != nil {
		if err := startDaemon(opts); err != nil {
			return nil, err
		}
		if st, err = c.waitFor(ctx, opts.Wait, ""); err != nil {
			return nil, err
		}
	}
	if opts.Version != "" && st.Version != opts.Version {
		if err := c.Reexec(ctx, opts.Exe); err != nil {
			return nil, fmt.Errorf("asking the daemon (version %s) to re-exec as %s: %w", st.Version, opts.Version, err)
		}
		if _, err := c.waitFor(ctx, opts.Wait, opts.Version); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// waitFor polls until a daemon answers (with version, when set).
func (c *Client) waitFor(ctx context.Context, wait time.Duration, version string) (api.DaemonStatus, error) {
	deadline := time.Now().Add(wait)
	for {
		st, err := c.Status(ctx)
		if err == nil && (version == "" || st.Version == version) {
			return st, nil
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = fmt.Errorf("daemon still runs version %s", st.Version)
			}
			return api.DaemonStatus{}, fmt.Errorf("waiting for the spwn daemon: %w", err)
		}
		select {
		case <-ctx.Done():
			return api.DaemonStatus{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// startDaemon launches `spwn daemon` in its own session with output to <state>/daemon.log.
func startDaemon(opts EnsureOptions) error {
	if err := os.MkdirAll(opts.StateDir, 0o755); err != nil {
		return err
	}
	logf, err := os.OpenFile(filepath.Join(opts.StateDir, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer devnull.Close()
	cmd := exec.Command(opts.Exe, "daemon")
	cmd.Env = opts.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting the spwn daemon: %w", err)
	}
	// The daemon is not our child to wait for; reap it if it exits early (another daemon won the lock).
	go func() { _ = cmd.Wait() }()
	return nil
}

// Dial is kept for callers that only want an existing daemon.
func Dial(ctx context.Context, socket string) (*Client, error) {
	c := New(socket)
	if _, err := c.Status(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// Touch renews the env lock's lease of the env t selects: activity that is not a job, such as an MCP status call
// (PRD 013 FR-6).
func (c *Client) Touch(ctx context.Context, t api.Target) error {
	return c.do(ctx, http.MethodPost, "/v1/touch", t, nil)
}

// SessionStream is an open MCP session (PRD 013 FR-6): locks taken with its id are held until Close, or until
// this process dies.
type SessionStream struct {
	body   io.Closer
	cancel context.CancelFunc
	done   chan struct{}
}

// OpenSession opens a session stream for s and returns once the daemon has attached it. Closing it, or the daemon
// seeing the connection drop, releases the locks only this session holds.
func (c *Client) OpenSession(ctx context.Context, s api.Session) (*SessionStream, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	req, err := http.NewRequestWithContext(sctx, http.MethodPost, "http://spwn/v1/sessions", bytes.NewReader(b))
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("%w: %v", ErrNoDaemon, err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		cancel()
		var r api.Response
		_ = json.NewDecoder(resp.Body).Decode(&r)
		if r.Error != nil {
			return nil, &Error{Err: *r.Error}
		}
		return nil, fmt.Errorf("daemon: %s", resp.Status)
	}
	var ok map[string]bool
	if err := json.NewDecoder(resp.Body).Decode(&ok); err != nil {
		resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("opening session: %w", err)
	}
	st := &SessionStream{body: resp.Body, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(st.done)
		_, _ = io.Copy(io.Discard, resp.Body)
	}()
	return st, nil
}

// Done is closed when the daemon ends the stream (it stopped); the caller should open a new one.
func (s *SessionStream) Done() <-chan struct{} { return s.done }

// Close ends the session.
func (s *SessionStream) Close() error {
	s.cancel()
	err := s.body.Close()
	<-s.done
	return err
}
