package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/engine"
	"github.com/spwn-gg/envs/internal/osproc"
	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/ports"
	"github.com/spwn-gg/envs/internal/registry"
)

// envHandlers are the env verbs implemented by feature 002 (PRD 002 FR-17 to FR-21).
var envHandlers = map[string]func(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int{
	"up":     runUp,
	"down":   runDown,
	"status": runStatus,
	"list":   runList,
	"logs":   runLogs,
}

// envCtx carries what every env verb needs: output streams, --json, the caller and an engine.
type envCtx struct {
	stdout, stderr io.Writer
	json           bool
	caller         engine.Caller
	engine         *engine.Engine
}

// newEnvCtx wires the engine for the foreground CLI: registry under the XDG state dir, the user's port range, and
// this process as the owner of envs it brings up.
func newEnvCtx(stdout, stderr io.Writer, asJSON bool) (*envCtx, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	dirs, err := paths.Resolve(os.Getenv)
	if err != nil {
		return nil, err
	}
	ucfg, err := paths.LoadUserConfig(dirs)
	if err != nil {
		return nil, err
	}
	self := registry.Process{PID: os.Getpid()}
	if st, err := osproc.StartTimeOf(self.PID); err == nil {
		self.StartTime = st
	}
	eng := engine.New(engine.Deps{
		Store:       registry.Open(dirs.State),
		PortRange:   ports.Range{Low: ucfg.PortLow, High: ucfg.PortHigh},
		Self:        self,
		ProxyListen: ucfg.ProxyListen,
	})
	return &envCtx{
		stdout: stdout, stderr: stderr, json: asJSON,
		caller: engine.Caller{Environ: os.Environ(), Cwd: cwd},
		engine: eng,
	}, nil
}

// loadSpec finds and loads spwn.toml for the caller's worktree, printing diagnostics. It returns ok=false with the
// exit code to use when the spec cannot be used.
func (c *envCtx) loadSpec(ctx context.Context) (*config.Spec, int, bool) {
	path, err := config.Find(ctx, c.caller.Cwd)
	if err != nil {
		if errors.Is(err, config.ErrNotFound) {
			return nil, c.errorOut(api.CodeNotFound, ExitUsage, "no spwn.toml found for "+c.caller.Cwd, nil), false
		}
		return nil, c.errorOut(api.CodeUsage, ExitUsage, err.Error(), nil), false
	}
	spec, diags, err := config.Load(ctx, path, config.LoadOptions{})
	if err != nil {
		return nil, c.errorOut(api.CodeInternal, ExitError, err.Error(), nil), false
	}
	for _, d := range diags {
		fmt.Fprintln(c.stderr, config.FormatDiagnostic(d))
	}
	if config.HasErrors(diags) || spec == nil {
		return nil, c.errorOut(api.CodeUsage, ExitError, "spwn.toml has errors; run `spwn check`", nil), false
	}
	return spec, ExitOK, true
}

// worktree is the env's worktree: the directory holding spwn.toml, or the git root of cwd when there is none.
func (c *envCtx) worktree(ctx context.Context) string {
	if path, err := config.Find(ctx, c.caller.Cwd); err == nil {
		return filepath.Dir(path)
	}
	return c.caller.Cwd
}

func (c *envCtx) writeJSON(v any) int {
	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(c.stderr, "spwn: writing output: %v\n", err)
		return ExitError
	}
	return ExitOK
}

func (c *envCtx) fail(err error) int {
	var se *engine.StepError
	var tail []string
	if errors.As(err, &se) {
		tail = se.Tail
	}
	code := api.CodeInternal
	if errors.Is(err, engine.ErrUnsupported) {
		code = api.CodeNotImplemented
	}
	return c.errorOut(code, ExitError, err.Error(), tail)
}

// errorOut reports an error: as an api.Response on stdout with --json (matching `spwn check`), and always on
// stderr for humans, with the failing step's last output lines.
func (c *envCtx) errorOut(code string, exit int, msg string, tail []string) int {
	fmt.Fprintf(c.stderr, "spwn: %s\n", msg)
	if len(tail) > 0 {
		fmt.Fprintln(c.stderr, "  last output:")
		for _, l := range tail {
			fmt.Fprintf(c.stderr, "    %s\n", l)
		}
	}
	if c.json {
		_ = json.NewEncoder(c.stdout).Encode(api.Response{Error: &api.Error{Code: code, Message: msg}})
	}
	return exit
}

func newFlags(verb string) *flag.FlagSet {
	fs := flag.NewFlagSet("spwn "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseFlags parses args, accepting --json anywhere. It returns ok=false with an exit code on error or --help.
func parseFlags(fs *flag.FlagSet, args []string, asJSON *bool, stdout, stderr io.Writer, usage string) (int, bool) {
	fs.BoolVar(asJSON, "json", *asJSON, "machine-readable output")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, usage)
			return ExitOK, false
		}
		fmt.Fprintf(stderr, "%s: %v\n%s\n", fs.Name(), err, usage)
		return ExitUsage, false
	}
	return ExitOK, true
}

func runUp(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("up")
	profile := fs.String("profile", os.Getenv("SPWN_PROFILE"), "profile to apply (R22)")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn up [--json] [--profile name]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	spec, code, ok := c.loadSpec(ctx)
	if !ok {
		return code
	}
	sess, err := c.engine.Up(ctx, engine.UpOptions{Caller: c.caller, Spec: spec, Profile: *profile, Log: stderr})
	if err != nil {
		if ctx.Err() != nil {
			return c.errorOut(api.CodeInternal, ExitError, "interrupted; env left stopped", nil)
		}
		return c.fail(err)
	}
	st, err := c.engine.Status(ctx, sess.Env().ID, "", spec)
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		c.writeJSON(st)
	} else {
		printReady(stdout, spec, st)
	}
	if err := sess.Supervise(ctx); err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	return ExitOK
}

func printReady(w io.Writer, spec *config.Spec, st *engine.StatusView) {
	fmt.Fprintf(w, "%s %s %s\n", st.Slug, st.ID, st.State)
	tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
	for _, p := range spec.Ports {
		scheme := "tcp"
		if p.Protocol == config.ProtocolHTTP {
			scheme = "http"
		}
		line := fmt.Sprintf("  %s\t%s://127.0.0.1:%d", p.Name, scheme, st.Ports[p.Name])
		if u, ok := st.URLs[p.Route]; ok && p.Route != "" {
			line += "\t" + u
		}
		fmt.Fprintln(tw, line)
	}
	tw.Flush()
	fmt.Fprintln(w, "  (Ctrl-C stops the env; `spwn down` destroys it)")
}

func runDown(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("down")
	force := fs.Bool("force", false, "skip teardown hooks")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn down [--json] [--force]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	wt := c.worktree(ctx)
	var spec *config.Spec
	if path, err := config.Find(ctx, c.caller.Cwd); err == nil {
		if s, diags, err := config.Load(ctx, path, config.LoadOptions{}); err == nil && !config.HasErrors(diags) {
			spec = s
		} else {
			fmt.Fprintln(stderr, "spwn: spwn.toml does not load; skipping teardown hooks")
		}
	}
	err = c.engine.Down(ctx, engine.DownOptions{Caller: c.caller, Worktree: wt, Spec: spec, Force: *force, Log: stderr})
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		return c.writeJSON(map[string]any{"ok": true, "worktree": wt})
	}
	return ExitOK
}

func runStatus(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("status")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn status [--json]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	var spec *config.Spec
	if path, err := config.Find(ctx, c.caller.Cwd); err == nil {
		if s, diags, err := config.Load(ctx, path, config.LoadOptions{}); err == nil && !config.HasErrors(diags) {
			spec = s
		}
	}
	st, err := c.engine.Status(ctx, "", c.worktree(ctx), spec)
	if errors.Is(err, engine.ErrNoEnv) {
		if c.json {
			c.writeJSON(map[string]any{"env": nil})
		} else {
			fmt.Fprintln(stdout, "no env for this worktree")
		}
		return ExitOK
	}
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		return c.writeJSON(st)
	}
	printStatus(stdout, st)
	return ExitOK
}

func printStatus(w io.Writer, st *engine.StatusView) {
	owner := "none"
	if st.OwnerPID > 0 {
		owner = fmt.Sprintf("pid %d", st.OwnerPID)
		if !st.OwnerAlive {
			owner += " (gone)"
		}
	}
	fmt.Fprintf(w, "%s %s %s  owner %s\n", st.Slug, st.ID, st.State, owner)
	if st.Failure != "" {
		fmt.Fprintf(w, "  failure: %s\n", st.Failure)
	}
	tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
	names := make([]string, 0, len(st.Ports))
	for n := range st.Ports {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		line := fmt.Sprintf("  port\t%s\t%d", n, st.Ports[n])
		if u, ok := st.URLs[n]; ok {
			line += "\t" + u
		}
		fmt.Fprintln(tw, line)
	}
	for _, s := range st.Services {
		state := s.State
		if s.PID > 0 && !s.Alive {
			state += " (not running)"
		}
		ready := ""
		if s.Ready {
			ready = "ready"
		}
		fmt.Fprintf(tw, "  service\t%s\t%s\t%s\tpid %d\trestarts %d\n", s.Name, state, ready, s.PID, s.Restarts)
	}
	tw.Flush()
}

func runList(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("list")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn list [--json]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	all, err := c.engine.List(ctx)
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		if all == nil {
			all = []*engine.StatusView{}
		}
		return c.writeJSON(all)
	}
	tw := tabwriter.NewWriter(stdout, 0, 8, 2, ' ', 0)
	fmt.Fprintln(tw, "SLUG\tSTATE\tPORTS\tWORKTREE")
	for _, st := range all {
		lo, hi := portSpan(st.Ports)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", st.Slug, st.State, fmt.Sprintf("%d-%d", lo, hi), st.Worktree)
	}
	tw.Flush()
	return ExitOK
}

func portSpan(p map[string]int) (int, int) {
	lo, hi := 0, 0
	for _, v := range p {
		if lo == 0 || v < lo {
			lo = v
		}
		if v > hi {
			hi = v
		}
	}
	return lo, hi
}

func runLogs(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("logs")
	lines := fs.Int("n", 200, "lines to show")
	follow := fs.Bool("f", false, "follow")
	grep := fs.String("grep", "", "only lines matching this regexp")
	if code, ok := parseFlags(fs, reorderFlags(args), &asJSON, stdout, stderr, "Usage: spwn logs [service...] [-n 200] [-f] [--grep re]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	err = c.engine.Logs(ctx, engine.LogsOptions{
		Worktree: c.worktree(ctx), Services: fs.Args(), Lines: *lines, Follow: *follow, Grep: *grep,
	}, stdout)
	if err != nil && ctx.Err() == nil {
		return c.fail(err)
	}
	return ExitOK
}

// reorderFlags moves flags before positional arguments so `spwn logs api -f` works with the flag package.
func reorderFlags(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if (a == "-n" || a == "--n" || a == "-grep" || a == "--grep") && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}
