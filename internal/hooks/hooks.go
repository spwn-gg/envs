package hooks

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spwn-gg/envs/internal/osproc"
)

// OnFail is what happens when a hook exits non-zero.
type OnFail string

// OnFail policies, as in spwn.yaml.
const (
	OnFailAbort OnFail = "abort"
	OnFailWarn  OnFail = "warn"
)

// DefaultTimeout is a hook's timeout when none is set.
const DefaultTimeout = 10 * time.Minute

// stopGrace is how long a timed-out or cancelled hook gets between SIGTERM and
// SIGKILL.
const stopGrace = 2 * time.Second

// tailLines is how many output lines an Error keeps.
const tailLines = 20

// Hook is one entry of a hook array with its templates rendered.
type Hook struct {
	Name string
	Run  string
	// Dir is the working directory, relative to the worktree when not
	// absolute; empty means the worktree.
	Dir string
	// Env is appended to Options.Env for this hook.
	Env []string
	// Inputs are globs, relative to the worktree, whose content hash gates
	// re-running the hook. Empty means the hook always runs.
	Inputs  []string
	Timeout time.Duration
	OnFail  OnFail
	// Secrets records that the engine injected secrets into Env; hooks never
	// log Env, so it changes nothing here beyond documentation.
	Secrets bool
	// Exec, when set, runs the hook instead of a shell on the host: the engine uses it for hooks with
	// in = "<service>", which run inside a container (PRD 006 FR-11). It writes the hook's output to out and
	// returns its exit code; err means it could not be run. Inputs hashing, timeout and on_fail still apply.
	Exec func(ctx context.Context, out io.Writer) (exitCode int, err error)
	// HashKey, when set, stands in for Run in the inputs hash. The engine
	// passes the command as written in spwn.yaml, so a hash recorded in one
	// env (whose rendered command names its own paths) still matches in a
	// clone of its data.
	HashKey string
}

// Options carries what every hook in a run shares.
type Options struct {
	// Env is the base environment: the caller's environment plus the env's
	// exported variables. SPWN_PHASE=Phase is appended after each hook's Env.
	Env []string
	// Shell is the argv prefix a run string is appended to; default
	// ["/bin/sh", "-c"].
	Shell []string
	// Worktree resolves relative Dir values and is the root inputs globs are
	// matched against.
	Worktree string
	// HashDir is .spwn/hooks, where <phase>.<name>.hash files live. Empty
	// disables inputs skipping.
	HashDir string
	// Phase is the hook point being run (create, provision, ...).
	Phase string
	// Log receives each hook's combined output. Nil discards it.
	Log io.Writer
	// Report, when set, is called after each hook finishes or is skipped.
	Report func(Result)
}

// Result is the outcome of one hook.
type Result struct {
	Name     string
	Skipped  bool
	ExitCode int
	Duration time.Duration
	// Warned is set when the hook failed and its OnFail is warn.
	Warned bool
}

// Error is returned when a hook with OnFail abort fails.
type Error struct {
	Hook     string
	ExitCode int
	// Tail is the last lines of the hook's output.
	Tail []string

	timeout time.Duration
}

// Error implements error.
func (e *Error) Error() string {
	if e.timeout > 0 {
		return fmt.Sprintf("hook %q timed out after %v", e.Hook, e.timeout)
	}
	return fmt.Sprintf("hook %q failed with exit status %d", e.Hook, e.ExitCode)
}

// Runner executes hook arrays.
type Runner struct{}

// NewRunner returns a Runner.
func NewRunner() *Runner {
	return &Runner{}
}

// Run executes hooks in order under opts, skipping hooks whose inputs are
// unchanged. It stops at the first failure whose OnFail is abort and returns an
// *Error; a cancelled ctx stops the running hook and returns ctx's error. The
// results of every hook that ran or was skipped are returned either way.
func (r *Runner) Run(ctx context.Context, hooks []Hook, opts Options) ([]Result, error) {
	var results []Result
	for _, h := range hooks {
		if err := ctx.Err(); err != nil {
			return results, fmt.Errorf("running %s hooks: %w", opts.Phase, err)
		}
		res, err := runOne(ctx, h, opts)
		results = append(results, res)
		if opts.Report != nil {
			opts.Report(res)
		}
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func runOne(ctx context.Context, h Hook, opts Options) (Result, error) {
	res := Result{Name: h.Name}
	var hashPath, hash string
	if len(h.Inputs) > 0 && opts.HashDir != "" {
		var err error
		key := h.Run
		if h.HashKey != "" {
			key = h.HashKey
		}
		hash, err = InputsHash(opts.Worktree, h.Inputs, key)
		if err != nil {
			return res, fmt.Errorf("hashing inputs of hook %q: %w", h.Name, err)
		}
		hashPath = filepath.Join(opts.HashDir, opts.Phase+"."+sanitize(h.Name)+".hash")
		if prev, err := os.ReadFile(hashPath); err == nil && strings.TrimSpace(string(prev)) == hash {
			res.Skipped = true
			return res, nil
		}
	}

	timeout := h.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	start := time.Now()
	code, tail, timedOut, err := execute(ctx, h, opts, timeout)
	res.Duration = time.Since(start)
	res.ExitCode = code
	if err != nil {
		return res, err
	}
	if code == 0 && !timedOut {
		if hashPath != "" {
			if err := writeHash(hashPath, hash); err != nil {
				return res, fmt.Errorf("recording inputs of hook %q: %w", h.Name, err)
			}
		}
		return res, nil
	}
	if h.OnFail == OnFailWarn {
		res.Warned = true
		return res, nil
	}
	e := &Error{Hook: h.Name, ExitCode: code, Tail: tail}
	if timedOut {
		e.timeout = timeout
	}
	return res, e
}

// execute runs one hook and returns its exit code and output tail. err is set
// only when the hook could not be run or ctx was cancelled.
func execute(ctx context.Context, h Hook, opts Options, timeout time.Duration) (code int, tail []string, timedOut bool, err error) {
	if h.Exec != nil {
		return executeFunc(ctx, h, opts, timeout)
	}
	shell := opts.Shell
	if len(shell) == 0 {
		shell = []string{"/bin/sh", "-c"}
	}
	dir := h.Dir
	if dir == "" {
		dir = opts.Worktree
	} else if !filepath.IsAbs(dir) {
		dir = filepath.Join(opts.Worktree, dir)
	}
	env := make([]string, 0, len(opts.Env)+len(h.Env)+1)
	env = append(env, opts.Env...)
	env = append(env, h.Env...)
	env = append(env, "SPWN_PHASE="+opts.Phase)

	rd, wr, err := os.Pipe()
	if err != nil {
		return -1, nil, false, err
	}
	p, err := osproc.Start(osproc.Command{
		Path: shell[0], Args: append(append([]string{}, shell[1:]...), h.Run),
		Env: env, Dir: dir, Stdout: wr, Stderr: wr,
	})
	wr.Close() // the child holds its own copy
	if err != nil {
		rd.Close()
		return -1, nil, false, fmt.Errorf("starting hook %q: %w", h.Name, err)
	}

	ring := &tailWriter{max: tailLines}
	var out io.Writer = ring
	if opts.Log != nil {
		out = io.MultiWriter(opts.Log, ring)
	}
	copied := make(chan struct{})
	go func() {
		io.Copy(out, rd)
		close(copied)
	}()

	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case <-p.Done():
	case <-tctx.Done():
		_ = osproc.StopGroup(context.Background(), p.ID.PGID, syscall.SIGTERM, stopGrace)
		<-p.Done()
		if ctx.Err() != nil {
			drain(rd, copied)
			return -1, ring.lines(), false, fmt.Errorf("hook %q: %w", h.Name, ctx.Err())
		}
		timedOut = true
	}
	code, werr := p.Wait()
	// A hook is a one-shot: anything it left running in its group is stopped,
	// so hooks never leak processes beyond the declared services.
	_ = osproc.StopGroup(context.Background(), p.ID.PGID, syscall.SIGTERM, stopGrace)
	drain(rd, copied)
	if werr != nil {
		return code, ring.lines(), timedOut, fmt.Errorf("waiting for hook %q: %w", h.Name, werr)
	}
	return code, ring.lines(), timedOut, nil
}

// executeFunc runs a hook through its Exec function with the same output, timeout and cancellation rules.
func executeFunc(ctx context.Context, h Hook, opts Options, timeout time.Duration) (code int, tail []string, timedOut bool, err error) {
	ring := &tailWriter{max: tailLines}
	var out io.Writer = ring
	if opts.Log != nil {
		out = io.MultiWriter(opts.Log, ring)
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	code, err = h.Exec(tctx, out)
	switch {
	case ctx.Err() != nil:
		return -1, ring.lines(), false, fmt.Errorf("hook %q: %w", h.Name, ctx.Err())
	case tctx.Err() != nil:
		return -1, ring.lines(), true, nil
	case err != nil:
		return -1, ring.lines(), false, fmt.Errorf("running hook %q: %w", h.Name, err)
	}
	return code, ring.lines(), false, nil
}

// drain waits briefly for the output copy to reach EOF. A background process
// the hook left behind may hold the pipe open; it is not waited for.
func drain(rd *os.File, copied <-chan struct{}) {
	select {
	case <-copied:
	case <-time.After(500 * time.Millisecond):
	}
	rd.Close()
	<-copied
}

func writeHash(path, hash string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(hash+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func sanitize(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

// tailWriter keeps the last max lines written to it.
type tailWriter struct {
	mu      sync.Mutex
	max     int
	buf     []string
	partial []byte
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	data := append(t.partial, p...)
	for {
		i := strings.IndexByte(string(data), '\n')
		if i < 0 {
			break
		}
		t.push(strings.TrimRight(string(data[:i]), "\r"))
		data = data[i+1:]
	}
	t.partial = append([]byte(nil), data...)
	return len(p), nil
}

func (t *tailWriter) push(line string) {
	t.buf = append(t.buf, line)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
}

func (t *tailWriter) lines() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := append([]string(nil), t.buf...)
	if len(t.partial) > 0 {
		out = append(out, string(t.partial))
		if len(out) > t.max {
			out = out[len(out)-t.max:]
		}
	}
	return out
}
