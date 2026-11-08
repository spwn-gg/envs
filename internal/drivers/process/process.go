package process

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/osproc"
)

// DefaultStopTimeout is how long Stop waits after the stop signal before
// SIGKILL, when the service sets none.
const DefaultStopTimeout = 10 * time.Second

// Driver runs process services. It remembers the processes it started so it
// can wait on them; services started by another process are handled through
// Service.ID.
type Driver struct {
	mu    sync.Mutex
	procs map[string]*osproc.Proc
}

// New returns a Driver.
func New() *Driver {
	return &Driver{procs: map[string]*osproc.Proc{}}
}

func key(svc drivers.Service) string { return svc.EnvID + "/" + svc.Name }

func (d *Driver) proc(svc drivers.Service) *osproc.Proc {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.procs[key(svc)]
}

// Start implements drivers.Driver. Output is appended to svc.LogPath.
func (d *Driver) Start(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	if len(svc.Run) == 0 {
		return drivers.Status{}, fmt.Errorf("starting %s: no command", svc.Name)
	}
	if svc.LogPath == "" {
		return drivers.Status{}, fmt.Errorf("starting %s: no log path", svc.Name)
	}
	if err := os.MkdirAll(filepath.Dir(svc.LogPath), 0o755); err != nil {
		return drivers.Status{}, fmt.Errorf("starting %s: %w", svc.Name, err)
	}
	log, err := os.OpenFile(svc.LogPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return drivers.Status{}, fmt.Errorf("starting %s: opening log: %w", svc.Name, err)
	}
	defer log.Close() // the child holds its own descriptor
	p, err := osproc.Start(osproc.Command{
		Path: svc.Run[0], Args: svc.Run[1:], Env: svc.Env, Dir: svc.Dir, Stdout: log, Stderr: log,
	})
	if err != nil {
		return drivers.Status{}, fmt.Errorf("starting %s: %w", svc.Name, err)
	}
	d.mu.Lock()
	d.procs[key(svc)] = p
	d.mu.Unlock()
	return drivers.Status{
		State: drivers.ServiceRunning, PID: p.ID.PID, PGID: p.ID.PGID, StartTime: p.ID.StartTime,
	}, nil
}

// Wait blocks until a service this driver started exits, and returns its exit
// code (128+n when killed by signal n).
func (d *Driver) Wait(ctx context.Context, svc drivers.Service) (int, error) {
	p := d.proc(svc)
	if p == nil {
		// Not this driver's child (an adopted service, PRD 007 FR-10): poll its identity. The exit code is unknown,
		// so it is reported as -1, which restart policies treat as a failure.
		if svc.ID.PID == 0 {
			return -1, fmt.Errorf("waiting for %s: not started by this driver", svc.Name)
		}
		t := time.NewTicker(adoptPoll)
		defer t.Stop()
		for {
			if alive, _ := osproc.Alive(ctx, svc.ID); !alive && !osproc.GroupAlive(svc.ID.PGID) {
				return -1, nil
			}
			select {
			case <-ctx.Done():
				return -1, ctx.Err()
			case <-t.C:
			}
		}
	}
	select {
	case <-p.Done():
		return p.Wait()
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

// group returns the process group to signal for svc and whether it is still
// ours. A pgid number cannot be handed out as a new pid while any member of
// the group lives, so: a live leader with the recorded start time, or a dead
// leader whose group still has members, is ours; a pid that now belongs to a
// different process means the group is gone.
func (d *Driver) group(ctx context.Context, svc drivers.Service) (int, bool, error) {
	if p := d.proc(svc); p != nil {
		select {
		case <-p.Done():
			return p.ID.PGID, osproc.GroupAlive(p.ID.PGID), nil
		default:
			return p.ID.PGID, true, nil
		}
	}
	id := svc.ID
	if id.PGID <= 0 {
		return 0, false, nil
	}
	if id.PID <= 0 {
		id.PID = id.PGID
	}
	alive, err := osproc.Alive(ctx, id)
	if err != nil {
		return 0, false, err
	}
	if alive {
		return id.PGID, true, nil
	}
	if pidReused(id.PID) {
		return id.PGID, false, nil
	}
	return id.PGID, osproc.GroupAlive(id.PGID), nil
}

// pidReused reports whether pid exists (as a different process than ours,
// since Alive already said ours is gone).
func pidReused(pid int) bool {
	return osproc.PidAlive(pid)
}

// Stop implements drivers.Driver: StopSignal to the group, then SIGKILL after
// StopTimeout. Stopping a service that is not running is not an error.
func (d *Driver) Stop(ctx context.Context, svc drivers.Service) error {
	pgid, ours, err := d.group(ctx, svc)
	if err != nil {
		return fmt.Errorf("stopping %s: %w", svc.Name, err)
	}
	if ours {
		sig, err := osproc.ParseSignal(svc.StopSignal)
		if err != nil {
			return fmt.Errorf("stopping %s: %w", svc.Name, err)
		}
		timeout := svc.StopTimeout
		if timeout <= 0 {
			timeout = DefaultStopTimeout
		}
		if err := osproc.StopGroup(ctx, pgid, sig, timeout); err != nil {
			return fmt.Errorf("stopping %s: %w", svc.Name, err)
		}
	}
	if p := d.proc(svc); p != nil {
		p.Wait()
		d.mu.Lock()
		if d.procs[key(svc)] == p {
			delete(d.procs, key(svc))
		}
		d.mu.Unlock()
	}
	return nil
}

// Pause implements drivers.Driver by freezing the whole group.
func (d *Driver) Pause(ctx context.Context, svc drivers.Service) error {
	pgid, ours, err := d.group(ctx, svc)
	if err != nil {
		return fmt.Errorf("pausing %s: %w", svc.Name, err)
	}
	if !ours {
		return fmt.Errorf("pausing %s: not running", svc.Name)
	}
	return osproc.Freeze(ctx, pgid)
}

// Resume implements drivers.Driver by thawing the whole group.
func (d *Driver) Resume(ctx context.Context, svc drivers.Service) error {
	pgid, ours, err := d.group(ctx, svc)
	if err != nil {
		return fmt.Errorf("resuming %s: %w", svc.Name, err)
	}
	if !ours {
		return fmt.Errorf("resuming %s: not running", svc.Name)
	}
	return osproc.Thaw(ctx, pgid)
}

// Status implements drivers.Driver.
func (d *Driver) Status(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	if p := d.proc(svc); p != nil {
		st := drivers.Status{State: drivers.ServiceRunning, PID: p.ID.PID, PGID: p.ID.PGID, StartTime: p.ID.StartTime}
		select {
		case <-p.Done():
			code, _ := p.Wait()
			st.State = drivers.ServiceStopped
			if code != 0 {
				st.State = drivers.ServiceFailed
			}
			st.Message = fmt.Sprintf("exited with status %d", code)
		default:
		}
		return st, nil
	}
	id := svc.ID
	if id.PID <= 0 {
		id.PID = id.PGID
	}
	st := drivers.Status{State: drivers.ServiceStopped, PID: id.PID, PGID: id.PGID, StartTime: id.StartTime}
	if id.PID <= 0 {
		return st, nil
	}
	alive, err := osproc.Alive(ctx, id)
	if err != nil {
		return st, fmt.Errorf("checking %s: %w", svc.Name, err)
	}
	if alive {
		st.State = drivers.ServiceRunning
	}
	return st, nil
}

// Exec implements drivers.Driver: Argv runs in the service's directory with
// its environment, in a group of its own that is stopped when ctx is done.
func (d *Driver) Exec(ctx context.Context, svc drivers.Service, req drivers.ExecRequest) (int, error) {
	if len(req.Argv) == 0 {
		return -1, fmt.Errorf("exec in %s: no command", svc.Name)
	}
	var closers []io.Closer
	var copies sync.WaitGroup
	defer func() {
		for _, c := range closers {
			c.Close()
		}
	}()
	pipeOut := func(w io.Writer) (*os.File, error) {
		if w == nil {
			return nil, nil
		}
		r, wr, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		closers = append(closers, r)
		copies.Add(1)
		go func() {
			defer copies.Done()
			io.Copy(w, r)
		}()
		return wr, nil
	}
	stdout, err := pipeOut(req.Stdout)
	if err != nil {
		return -1, err
	}
	stderr, err := pipeOut(req.Stderr)
	if err != nil {
		return -1, err
	}
	var stdin *os.File
	if req.Stdin != nil {
		r, w, err := os.Pipe()
		if err != nil {
			return -1, err
		}
		stdin = r
		go func() {
			io.Copy(w, req.Stdin)
			w.Close()
		}()
	}
	p, err := osproc.Start(osproc.Command{
		Path: req.Argv[0], Args: req.Argv[1:], Env: svc.Env, Dir: svc.Dir,
		Stdout: stdout, Stderr: stderr, Stdin: stdin,
	})
	for _, f := range []*os.File{stdout, stderr, stdin} {
		if f != nil {
			f.Close() // the child holds its own copies
		}
	}
	if err != nil {
		return -1, fmt.Errorf("exec in %s: %w", svc.Name, err)
	}
	select {
	case <-p.Done():
	case <-ctx.Done():
		_ = osproc.StopGroup(context.Background(), p.ID.PGID, syscall.SIGTERM, 2*time.Second)
		p.Wait()
		copies.Wait()
		return -1, fmt.Errorf("exec in %s: %w", svc.Name, ctx.Err())
	}
	code, err := p.Wait()
	_ = osproc.StopGroup(context.Background(), p.ID.PGID, syscall.SIGTERM, 2*time.Second)
	copies.Wait()
	return code, err
}

var _ drivers.Driver = (*Driver)(nil)

// adoptPoll is how often an adopted (non-child) process is checked (PRD 007 decision).
const adoptPoll = 500 * time.Millisecond

// Has reports whether this driver started svc and still holds its process.
func (d *Driver) Has(svc drivers.Service) bool { return d.proc(svc) != nil }
