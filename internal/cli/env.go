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
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/client"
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
	// Feature 004 and 005.
	"fork":     runFork,
	"snapshot": runSnapshot,
	"reset":    runReset,
	// Feature 007, 008, 009.
	"job list":   runJobList,
	"job attach": runJobAttach,
	"job cancel": runJobCancel,
	"daemon":     runDaemon,
	"proxy":      runProxy,
	"doctor":     runDoctor,
	// Feature 013.
	"lock":    runLock,
	"unlock":  runUnlock,
	"mcp":     runMCP,
	"install": runInstall,
	// Feature 011.
	"init": runInit,
}

// envCtx carries what every env verb needs: output streams, --json, the caller and an engine.
type envCtx struct {
	stdout, stderr io.Writer
	json           bool
	caller         engine.Caller
	engine         *engine.Engine
	dirs           paths.Dirs
	user           paths.UserConfig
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
	dirs = dirs.WithUserConfig(ucfg)
	self := registry.Process{PID: os.Getpid()}
	if st, err := osproc.StartTimeOf(self.PID); err == nil {
		self.StartTime = st
	}
	eng := engine.New(engine.Deps{
		Store:       registry.Open(dirs.State),
		PortRange:   ports.Range{Low: ucfg.PortLow, High: ucfg.PortHigh},
		Self:        self,
		ProxyListen: ucfg.ProxyListen,
		DataRoot:    dirs.DataRoot,
		NetworkPool: ucfg.NetworkPool,
	})
	return &envCtx{
		stdout: stdout, stderr: stderr, json: asJSON,
		caller: engine.Caller{Environ: os.Environ(), Cwd: cwd},
		engine: eng, dirs: dirs, user: ucfg,
	}, nil
}

// loadSpec finds and loads spwn.yaml for the caller's worktree with the profile selection its env was brought up
// with, printing diagnostics. It returns ok=false with the exit code to use when the spec cannot be used.
func (c *envCtx) loadSpec(ctx context.Context) (*config.Spec, int, bool) {
	return c.loadSpecWith(ctx, c.recordedProfiles(ctx))
}

// recordedProfiles is the profile selection of the worktree's env, if it has one (PRD 014 FR-20).
func (c *envCtx) recordedProfiles(ctx context.Context) []string {
	return c.engine.RecordedProfiles(ctx, engine.Target{Worktree: c.worktree(ctx)})
}

// loadSpecWith is loadSpec with an explicit profile selection (spwn up --profile).
func (c *envCtx) loadSpecWith(ctx context.Context, profiles []string) (*config.Spec, int, bool) {
	path, err := config.Find(ctx, c.caller.Cwd)
	if err != nil {
		if errors.Is(err, config.ErrNotFound) {
			// Find's message names the worktree root and, for a spwn.toml-only worktree, the conversion hint (PRD 017).
			return nil, c.errorOut(api.CodeNotFound, ExitUsage, err.Error(), nil), false
		}
		return nil, c.errorOut(api.CodeUsage, ExitUsage, err.Error(), nil), false
	}
	spec, diags, err := config.Load(ctx, path, config.LoadOptions{Profiles: profiles, LocalOverrides: true})
	if err != nil {
		return nil, c.errorOut(api.CodeInternal, ExitError, err.Error(), nil), false
	}
	for _, d := range diags {
		fmt.Fprintln(c.stderr, config.FormatDiagnostic(d))
	}
	if config.HasErrors(diags) || spec == nil {
		return nil, c.errorOut(api.CodeUsage, ExitError, "spwn.yaml has errors; run `spwn check`", nil), false
	}
	return spec, ExitOK, true
}

// worktree is the env's worktree: the directory holding spwn.yaml, or the git root of cwd when there is none.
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
	switch {
	case errors.Is(err, engine.ErrUnsupported):
		code = api.CodeNotImplemented
	case errors.Is(err, engine.ErrLimit):
		code = api.CodeLimit
	case errors.Is(err, engine.ErrLockLost):
		code = api.CodeLockLost
	case errors.Is(err, engine.ErrLockTimeout):
		code = api.CodeLockTimeout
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

// target selects the env a verb acts on: --env <id|slug>, else the worktree's env.
func (c *envCtx) target(ctx context.Context, env string) engine.Target {
	if env != "" {
		return engine.Target{ID: env}
	}
	return engine.Target{Worktree: c.worktree(ctx)}
}

// optionalSpec loads the worktree's spec (with its env's profile selection) when it loads cleanly, else returns nil.
func (c *envCtx) optionalSpec(ctx context.Context) *config.Spec {
	path, err := config.Find(ctx, c.caller.Cwd)
	if err != nil {
		return nil
	}
	s, diags, err := config.Load(ctx, path, config.LoadOptions{Profiles: c.recordedProfiles(ctx), LocalOverrides: true})
	if err != nil || config.HasErrors(diags) {
		return nil
	}
	return s
}

// attach prints the env's ready summary and supervises it until the process is signalled (PRD 002 FR-17). It
// reports when another spwn process took the env over (PRD 004 FR-11).
func (c *envCtx) attach(ctx context.Context, sess *engine.Session, spec *config.Spec, header any) int {
	st, err := c.engine.Status(ctx, sess.Env().ID, "", spec)
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		if header != nil {
			c.writeJSON(header)
		} else {
			c.writeJSON(st)
		}
	} else {
		printReady(c.stdout, spec, st)
	}
	err = sess.Supervise(ctx)
	if pid, ok := engine.TakenOverBy(sess.Env()); ok {
		fmt.Fprintf(c.stderr, "spwn: env %s was taken over by reset (pid %d)\n", sess.Env().Slug, pid)
	}
	if err != nil {
		fmt.Fprintf(c.stderr, "spwn: %v\n", err)
		return ExitError
	}
	return ExitOK
}

// profileFlag collects repeatable --profile values; its default is SPWN_PROFILE, comma-separated (PRD 014 FR-20).
func profileFlag(fs *flag.FlagSet) *[]string {
	var profiles []string
	for _, p := range strings.Split(os.Getenv("SPWN_PROFILE"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			profiles = append(profiles, p)
		}
	}
	fromFlag := false
	fs.Func("profile", "profile to select (repeatable; default $SPWN_PROFILE, comma-separated)", func(v string) error {
		if !fromFlag {
			profiles, fromFlag = nil, true // flags replace the environment's selection
		}
		if v = strings.TrimSpace(v); v != "" {
			profiles = append(profiles, v)
		}
		return nil
	})
	return &profiles
}

// upProfiles is the selection an up uses: the flags or SPWN_PROFILE, else the env's recorded selection.
func (c *envCtx) upProfiles(ctx context.Context, flagged []string) []string {
	if len(flagged) > 0 {
		return flagged
	}
	return c.recordedProfiles(ctx)
}

func upForeground(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("up")
	profiles := profileFlag(fs)
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn up [--json] [--profile name]..."); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	selection := c.upProfiles(ctx, *profiles)
	spec, code, ok := c.loadSpecWith(ctx, selection)
	if !ok {
		return code
	}
	if w := lockWarning(spec); w != "" {
		fmt.Fprintln(stderr, w)
	}
	sess, err := c.engine.Up(ctx, engine.UpOptions{Caller: c.caller, Spec: spec, Profiles: selection, Log: stderr})
	if err != nil {
		if ctx.Err() != nil {
			return c.errorOut(api.CodeInternal, ExitError, "interrupted; env left stopped", nil)
		}
		return c.fail(err)
	}
	return c.attach(ctx, sess, spec, nil)
}

func printReady(w io.Writer, spec *config.Spec, st *engine.StatusView) {
	printSummary(w, spec, st, "  (Ctrl-C stops the env; `spwn down` destroys it)")
}

// printSummary prints an env's ports, URLs and volumes, then hint.
func printSummary(w io.Writer, spec *config.Spec, st *engine.StatusView, hint string) {
	line := fmt.Sprintf("%s %s %s", st.Slug, st.ID, st.State)
	if st.Parent != "" {
		line += "  (fork"
		if st.Label != "" {
			line += " " + st.Label
		}
		line += ")"
	}
	fmt.Fprintln(w, line)
	if l := lockLine(st.Lock); l != "" {
		fmt.Fprintln(w, l)
	}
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
	for _, v := range st.Volumes {
		fmt.Fprintf(tw, "  volume %s\t%s\t%s\n", v.Name, v.Backend, v.Path)
	}
	tw.Flush()
	if st.Worktree != "" && st.Parent != "" {
		fmt.Fprintf(w, "  worktree %s\n", st.Worktree)
	}
	if st.EnvFile != nil {
		fmt.Fprintf(w, "  env file %s\n", st.EnvFile.Path)
	}
	if hint != "" {
		fmt.Fprintln(w, hint)
	}
}

func downForeground(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("down")
	force := fs.Bool("force", false, "skip teardown hooks")
	removeWT := fs.Bool("remove-worktree", false, "remove forked worktrees even when they hold work")
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn down [--json] [--force] [--remove-worktree] [--env id]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	spec := c.optionalSpec(ctx)
	if spec == nil {
		if _, err := config.Find(ctx, c.caller.Cwd); err == nil {
			fmt.Fprintln(stderr, "spwn: spwn.yaml does not load; skipping teardown hooks")
		}
	}
	t := c.target(ctx, *envSel)
	err = c.engine.Down(ctx, engine.DownOptions{Caller: c.caller, Worktree: t.Worktree, ID: t.ID, Spec: spec,
		Force: *force, RemoveWorktree: *removeWT, Log: stderr})
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		return c.writeJSON(map[string]any{"ok": true, "env": firstOf(t.ID, t.Worktree)})
	}
	return ExitOK
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// statusJSON is `spwn status --json`: the env plus, in a worktree, its shared-worktree children.
type statusJSON struct {
	*engine.StatusView
	SharedChildren []*engine.StatusView `json:"shared_children,omitempty"`
}

func runStatus(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("status")
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn status [--json] [--env id]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	spec := c.optionalSpec(ctx)
	t := c.target(ctx, *envSel)
	st, err := c.engine.Status(ctx, t.ID, t.Worktree, spec)
	if errors.Is(err, engine.ErrNoEnv) {
		if _, ferr := config.Find(ctx, c.caller.Cwd); errors.Is(ferr, config.ErrLegacyFile) {
			fmt.Fprintf(stderr, "spwn: %v\n", ferr)
		}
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
	var shared []*engine.StatusView
	if t.ID == "" {
		shared, _ = c.engine.SharedChildren(ctx, t.Worktree)
	}
	if c.json {
		return c.writeJSON(statusJSON{StatusView: st, SharedChildren: shared})
	}
	printStatus(stdout, st)
	for _, sc := range shared {
		fmt.Fprintf(stdout, "shared fork %s %s %s (spwn status --env %s)\n", sc.Slug, sc.Label, sc.State, sc.Slug)
	}
	// PRD 008 FR-8: say when the daemon runs without its proxy. Status never starts a daemon.
	pctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if ds, err := client.New(c.dirs.Socket).Status(pctx); err == nil && !ds.ProxyServing {
		fmt.Fprintf(stdout, "proxy %s (URLs above will not answer until it is free)\n", ds.Proxy)
	}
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
	head := fmt.Sprintf("%s %s %s  owner %s", st.Slug, st.ID, st.State, owner)
	if st.Label != "" {
		head += "  label " + st.Label
	}
	fmt.Fprintln(w, head)
	if st.Failure != "" {
		fmt.Fprintf(w, "  failure: %s\n", st.Failure)
	}
	if l := lockLine(st.Lock); l != "" {
		fmt.Fprintln(w, l)
	}
	if st.Parent != "" {
		fmt.Fprintf(w, "  fork of %s (%s worktree)\n", st.Parent, st.ForkMode)
	}
	if st.Branch != "" {
		fmt.Fprintf(w, "  worktree %s  branch %s\n", st.Worktree, st.Branch)
	}
	if st.EnvFile != nil {
		fmt.Fprintf(w, "  env file %s (%s)\n", st.EnvFile.Path, st.EnvFile.Format)
	}
	if len(st.Children) > 0 {
		fmt.Fprintf(w, "  forks %s\n", strings.Join(st.Children, ", "))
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
	for _, v := range st.Volumes {
		base := v.Base
		if v.Shared {
			base = "shared with parent"
		}
		fmt.Fprintf(tw, "  volume\t%s\t%s\t%s\t%s\t%s\n", v.Name, v.Backend, humanSize(v.Size), base, v.Path)
	}
	tw.Flush()
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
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
	locked := false
	for _, st := range all {
		locked = locked || (st.Lock != nil && st.Lock.State != engine.LockNone)
	}
	if locked {
		fmt.Fprintln(tw, "SLUG\tSTATE\tLOCK\tPORTS\tWORKTREE")
	} else {
		fmt.Fprintln(tw, "SLUG\tSTATE\tPORTS\tWORKTREE")
	}
	for _, st := range all {
		lo, hi := portSpan(st.Ports)
		if locked {
			lock := engine.LockNone
			if st.Lock != nil {
				lock = st.Lock.State
				if st.Lock.Position > 0 {
					lock += fmt.Sprintf(" #%d", st.Lock.Position)
				}
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", st.Slug, st.State, lock, fmt.Sprintf("%d-%d", lo, hi), st.Worktree)
			continue
		}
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
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, reorderFlags(args), &asJSON, stdout, stderr, "Usage: spwn logs [service...] [-n 200] [-f] [--grep re]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	err = c.engine.Logs(ctx, engine.LogsOptions{
		ID: *envSel, Worktree: c.worktree(ctx), Services: fs.Args(), Lines: *lines, Follow: *follow, Grep: *grep,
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
			if (a == "-n" || a == "--n" || a == "-grep" || a == "--grep" || a == "-env" || a == "--env") && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func forkForeground(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("fork")
	name := fs.String("name", "", "label for the fork")
	mode := fs.String("worktree", "", "clone or shared (default: [fork].worktree)")
	envSel := fs.String("env", "", "env to fork, id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn fork [--json] [--name label] [--worktree clone|shared] [--env id]"); !ok {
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
	sess, res, err := c.engine.Fork(ctx, engine.ForkOptions{Caller: c.caller, Spec: spec, Parent: c.target(ctx, *envSel),
		Label: *name, Worktree: *mode, Log: stderr})
	if err != nil {
		if ctx.Err() != nil {
			return c.errorOut(api.CodeInternal, ExitError, "interrupted", nil)
		}
		return c.fail(err)
	}
	if !c.json {
		fmt.Fprintf(stdout, "forked %s -> %s, pause %d ms\n", shortParent(ctx, c, res.Parent), res.Slug, res.PauseMS)
	}
	var header any
	if c.json {
		header = res
	}
	return c.attach(ctx, sess, spec, header)
}

func shortParent(ctx context.Context, c *envCtx, id string) string {
	if st, err := c.engine.Status(ctx, id, "", nil); err == nil {
		return st.Slug
	}
	return id
}

func snapshotLocal(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("snapshot")
	list := fs.Bool("list", false, "list this project's snapshots")
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, reorderFlags(args), &asJSON, stdout, stderr, "Usage: spwn snapshot [name] [--json] [--env id] | spwn snapshot --list"); !ok {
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
	if *list {
		views, err := c.engine.Snapshots(ctx, spec.Name)
		if err != nil {
			return c.fail(err)
		}
		if c.json {
			if views == nil {
				views = []engine.SnapshotView{}
			}
			return c.writeJSON(views)
		}
		tw := tabwriter.NewWriter(stdout, 0, 8, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tKIND\tSIZE\tCREATED\tUSED BY")
		for _, v := range views {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", v.ID, v.Kind, humanSize(v.Size), v.Created.Local().Format("2006-01-02 15:04"), strings.Join(v.UsedBy, ","))
		}
		tw.Flush()
		return ExitOK
	}
	if fs.NArg() > 1 {
		return c.errorOut(api.CodeUsage, ExitUsage, "expected at most one snapshot name", nil)
	}
	meta, err := c.engine.Save(ctx, engine.SaveOptions{Caller: c.caller, Spec: spec, Target: c.target(ctx, *envSel),
		Name: fs.Arg(0), Log: stderr})
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		return c.writeJSON(meta)
	}
	fmt.Fprintln(stdout, meta.ID)
	return ExitOK
}

func resetForeground(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("reset")
	to := fs.String("to", "", "snapshot id to restore instead of each entry's base")
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn reset [--json] [--to id] [--env id]"); !ok {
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
	sess, err := c.engine.Reset(ctx, engine.ResetOptions{Caller: c.caller, Spec: spec, Target: c.target(ctx, *envSel),
		To: *to, Log: stderr})
	if err != nil {
		if ctx.Err() != nil {
			return c.errorOut(api.CodeInternal, ExitError, "interrupted; env left stopped", nil)
		}
		return c.fail(err)
	}
	return c.attach(ctx, sess, spec, nil)
}
