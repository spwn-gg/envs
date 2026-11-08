package osproc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Command describes a process to start. Path is an absolute path or a name
// looked up on the PATH found in Env (never the spwn process's own PATH).
type Command struct {
	Path string
	// Args excludes argv[0]; Path is used for it.
	Args []string
	// Env is the complete environment. A nil Env starts the process with an
	// empty environment; this package never inherits os.Environ.
	Env []string
	Dir string
	// Stdout and Stderr are already-open files (usually the service log). Nil
	// means /dev/null.
	Stdout *os.File
	Stderr *os.File
	// Stdin is an already-open file; nil means /dev/null.
	Stdin *os.File
}

// Identity names a process across pid reuse.
type Identity struct {
	PID       int
	PGID      int
	StartTime time.Time
}

// Proc is a process started by Start. Its exit status is collected by a
// goroutine, so it never lingers as a zombie.
type Proc struct {
	// ID identifies the process; PGID equals PID because Start always creates
	// a new process group.
	ID Identity

	done     chan struct{}
	exitCode int
	waitErr  error
}

// Start launches cmd in a new process group and returns once it is running.
func Start(cmd Command) (*Proc, error) {
	env := cmd.Env
	if env == nil {
		env = []string{}
	}
	path, err := lookPath(cmd.Path, env)
	if err != nil {
		return nil, err
	}
	c := &exec.Cmd{
		Path:        path,
		Args:        append([]string{cmd.Path}, cmd.Args...),
		Env:         env,
		Dir:         cmd.Dir,
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true},
	}
	// Assign only non-nil files: a typed nil *os.File in an io.Writer is not nil.
	if cmd.Stdout != nil {
		c.Stdout = cmd.Stdout
	}
	if cmd.Stderr != nil {
		c.Stderr = cmd.Stderr
	}
	if cmd.Stdin != nil {
		c.Stdin = cmd.Stdin
	}
	if err := c.Start(); err != nil {
		return nil, fmt.Errorf("starting %s: %w", cmd.Path, err)
	}
	pid := c.Process.Pid
	st, err := StartTimeOf(pid)
	if err != nil {
		// The process may already have exited; its start time is "now" to
		// within the Alive tolerance.
		st = time.Now()
	}
	p := &Proc{ID: Identity{PID: pid, PGID: pid, StartTime: st}, done: make(chan struct{})}
	go func() {
		err := c.Wait()
		p.exitCode, p.waitErr = exitStatus(c, err)
		close(p.done)
	}()
	return p, nil
}

// Wait blocks until the process exits and returns its exit code. A process
// killed by a signal reports 128 plus the signal number, as shells do. err is
// non-nil only when the status could not be collected. Wait is safe to call
// from several goroutines and returns the same result every time.
func (p *Proc) Wait() (exitCode int, err error) {
	<-p.done
	return p.exitCode, p.waitErr
}

// Done is closed when the process has exited.
func (p *Proc) Done() <-chan struct{} {
	return p.done
}

func exitStatus(c *exec.Cmd, err error) (int, error) {
	if ps := c.ProcessState; ps != nil {
		if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return ps.ExitCode(), nil
	}
	if err == nil {
		err = errors.New("no process state")
	}
	return -1, err
}

// lookPath resolves name against the PATH entry of env.
func lookPath(name string, env []string) (string, error) {
	if name == "" {
		return "", errors.New("starting process: empty command")
	}
	if strings.ContainsRune(name, filepath.Separator) {
		return name, nil
	}
	pathVar := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			pathVar = v
		}
	}
	for _, dir := range filepath.SplitList(pathVar) {
		if dir == "" {
			dir = "."
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("starting %s: %w in PATH %q", name, fs.ErrNotExist, pathVar)
}

// procInfo is what the OS reports about a pid.
type procInfo struct {
	start   time.Time
	zombie  bool
	stopped bool
}

// Stopped reports whether pid exists and is stopped (SIGSTOP), as a frozen service is during a fork.
func Stopped(pid int) bool {
	info, err := infoOf(pid)
	return err == nil && info.stopped
}

// StartTimeOf returns when pid started, as the kernel reports it.
func StartTimeOf(pid int) (time.Time, error) {
	info, err := infoOf(pid)
	if err != nil {
		return time.Time{}, err
	}
	return info.start, nil
}

// startTolerance absorbs the clock-tick resolution of /proc and rounding.
const startTolerance = time.Second

// Alive reports whether the process id names is still running: the pid exists,
// is not a zombie, and (when id.StartTime is set) started within a second of
// id.StartTime. A reused pid therefore reports false.
func Alive(ctx context.Context, id Identity) (bool, error) {
	if id.PID <= 0 {
		return false, nil
	}
	if !pidExists(id.PID) {
		return false, nil
	}
	info, err := infoOf(id.PID)
	if err != nil {
		if !pidExists(id.PID) {
			return false, nil
		}
		return false, fmt.Errorf("inspecting pid %d: %w", id.PID, err)
	}
	if info.zombie {
		return false, nil
	}
	if id.StartTime.IsZero() {
		return true, nil
	}
	d := info.start.Sub(id.StartTime)
	if d < 0 {
		d = -d
	}
	return d <= startTolerance, nil
}

func pidExists(pid int) bool { return PidAlive(pid) }

// PidAlive reports whether pid is a live process. A zombie (exited but not yet reaped, as happens in a container
// whose PID 1 does not reap orphans) is not alive.
func PidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	if info, ierr := infoOf(pid); ierr == nil && info.zombie {
		return false
	}
	return true
}

// GroupAlive reports whether any live (not zombie) process remains in process group pgid.
func GroupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	// A group whose members are all zombies is dead: nothing in it can run, hold a port or write a file. Signal
	// checks cannot tell, so ask the kernel for the members' states where it can say.
	if alive, ok := groupAlive(pgid); ok {
		return alive
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// SignalGroup sends sig to every process in group pgid. A group that no longer
// exists is not an error.
func SignalGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 1 {
		return fmt.Errorf("refusing to signal process group %d", pgid)
	}
	if err := syscall.Kill(-pgid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signalling process group %d with %v: %w", pgid, sig, err)
	}
	return nil
}

const (
	pollInterval = 50 * time.Millisecond
	killWait     = 2 * time.Second
)

// StopGroup sends sig to group pgid (and SIGCONT, so a frozen group can act on
// it), waits up to timeout for every member to exit, then sends SIGKILL and
// waits up to two more seconds. Cancelling ctx skips straight to SIGKILL. It
// returns nil once the group is gone.
func StopGroup(ctx context.Context, pgid int, sig syscall.Signal, timeout time.Duration) error {
	if !GroupAlive(pgid) {
		return nil
	}
	if err := SignalGroup(pgid, sig); err != nil {
		return err
	}
	if sig != syscall.SIGKILL && sig != syscall.SIGCONT {
		_ = SignalGroup(pgid, syscall.SIGCONT)
	}
	if waitGone(ctx, pgid, timeout) {
		return nil
	}
	if err := SignalGroup(pgid, syscall.SIGKILL); err != nil {
		return err
	}
	if waitGone(context.Background(), pgid, killWait) {
		return nil
	}
	return fmt.Errorf("process group %d still alive %v after SIGKILL", pgid, killWait)
}

// waitGone polls until group pgid is empty, timeout passes or ctx is done, and
// reports whether the group is gone.
func waitGone(ctx context.Context, pgid int, timeout time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		if !GroupAlive(pgid) {
			return true
		}
		select {
		case <-ctx.Done():
			return !GroupAlive(pgid)
		case <-deadline.C:
			return !GroupAlive(pgid)
		case <-tick.C:
		}
	}
}

// Freeze stops every process in group pgid with SIGSTOP.
func Freeze(ctx context.Context, pgid int) error {
	return SignalGroup(pgid, syscall.SIGSTOP)
}

// Thaw resumes every process in group pgid with SIGCONT.
func Thaw(ctx context.Context, pgid int) error {
	return SignalGroup(pgid, syscall.SIGCONT)
}

var signalNames = map[string]syscall.Signal{
	"HUP": syscall.SIGHUP, "INT": syscall.SIGINT, "QUIT": syscall.SIGQUIT, "KILL": syscall.SIGKILL,
	"TERM": syscall.SIGTERM, "USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2, "STOP": syscall.SIGSTOP,
	"CONT": syscall.SIGCONT, "WINCH": syscall.SIGWINCH,
}

// ParseSignal accepts "SIGTERM", "TERM" or "15" (case-insensitive names).
// An empty name means SIGTERM.
func ParseSignal(name string) (syscall.Signal, error) {
	s := strings.ToUpper(strings.TrimSpace(name))
	if s == "" {
		return syscall.SIGTERM, nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n < 1 || n > 31 {
			return 0, fmt.Errorf("signal %q out of range", name)
		}
		return syscall.Signal(n), nil
	}
	if sig, ok := signalNames[strings.TrimPrefix(s, "SIG")]; ok {
		return sig, nil
	}
	return 0, fmt.Errorf("unknown signal %q", name)
}
