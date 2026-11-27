package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/client"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/daemon"
	"github.com/spwn-gg/envs/internal/data"
	"github.com/spwn-gg/envs/internal/doctor"
	"github.com/spwn-gg/envs/internal/drivers"
	composedrv "github.com/spwn-gg/envs/internal/drivers/compose"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/engine"
	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/registry"
	"golang.org/x/sys/unix"
)

// splitMode strips --foreground and --detach from args. SPWN_FOREGROUND=1 forces foreground mode for CI,
// devcontainers and Coder workspaces that cannot leave a daemon behind (PRD 007 decision).
func splitMode(args []string) (rest []string, foreground, detach bool) {
	foreground = os.Getenv("SPWN_FOREGROUND") == "1"
	for _, a := range args {
		switch a {
		case "--foreground", "-foreground":
			foreground = true
		case "--detach", "-detach":
			detach = true
		default:
			rest = append(rest, a)
		}
	}
	return rest, foreground, detach
}

// daemonClient returns a client for a daemon running this binary, starting one if needed (PRD 007 FR-1, FR-6).
func (c *envCtx) daemonClient(ctx context.Context) (*client.Client, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return client.Ensure(ctx, client.EnsureOptions{Socket: c.dirs.Socket, StateDir: c.dirs.State,
		Version: api.BinaryVersion(), Exe: exe, Env: os.Environ()})
}

// specPath finds the worktree's spwn.yaml after loadSpec validated it.
func (c *envCtx) specPath(ctx context.Context) string {
	p, _ := config.Find(ctx, c.caller.Cwd)
	return p
}

// runJob sends a verb to the daemon and streams its progress to stderr. On success it returns the job's result;
// with detach it prints the job id and returns ok=false with exit 0.
func (c *envCtx) runJob(ctx context.Context, verb string, args any, detach bool) (json.RawMessage, int, bool) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, c.errorOut(api.CodeInternal, ExitError, err.Error(), nil), false
	}
	cl, err := c.daemonClient(ctx)
	if err != nil {
		return nil, c.errorOut(api.CodeInternal, ExitError, err.Error(), nil), false
	}
	return c.runJobOnRaw(ctx, cl, verb, b, detach)
}

// runJobOn is runJob with a client the caller already has (one that must not start a daemon).
func (c *envCtx) runJobOn(ctx context.Context, cl *client.Client, verb string, args any, detach bool) (json.RawMessage, int, bool) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, c.errorOut(api.CodeInternal, ExitError, err.Error(), nil), false
	}
	return c.runJobOnRaw(ctx, cl, verb, b, detach)
}

func (c *envCtx) runJobOnRaw(ctx context.Context, cl *client.Client, verb string, b json.RawMessage, detach bool) (json.RawMessage, int, bool) {
	req := api.Request{Verb: verb, Cwd: c.caller.Cwd, Environ: c.caller.Environ, Args: b}
	if detach {
		id, err := cl.Start(ctx, req)
		if err != nil {
			return nil, c.errorOut(api.CodeInternal, ExitError, err.Error(), nil), false
		}
		if c.json {
			c.writeJSON(map[string]string{"job_id": id})
		} else {
			fmt.Fprintln(c.stdout, id)
		}
		return nil, ExitOK, false
	}
	final, err := cl.Run(ctx, req, c.printEvent)
	if err != nil {
		return nil, c.errorOut(api.CodeInternal, ExitError, err.Error(), nil), false
	}
	return c.finish(final)
}

func (c *envCtx) printEvent(ev api.JobEvent) {
	if ev.Kind == api.JobLog {
		fmt.Fprintln(c.stderr, ev.Message)
	}
}

func (c *envCtx) finish(final api.JobEvent) (json.RawMessage, int, bool) {
	if final.Kind == api.JobFailed {
		msg, code := "job failed", api.CodeInternal
		if final.Error != nil {
			msg, code = final.Error.Message, final.Error.Code
		}
		if code == "cancelled" {
			msg = "interrupted; env left stopped"
		}
		return nil, c.errorOut(code, ExitError, msg, nil), false
	}
	return final.Result, ExitOK, true
}

// withInterrupt returns a context cancelled by the first SIGINT/SIGTERM, which cancels the job (PRD 007 FR-8).
func withInterrupt(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
}

func runUp(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	rest, fg, detach := splitMode(args)
	if fg {
		return upForeground(ctx, rest, asJSON, stdout, stderr)
	}
	fs := newFlags("up")
	profiles := profileFlag(fs)
	noWait := fs.Bool("no-wait", false, "with the env lock on and no slot free, park the env before provisioning and return")
	timeout := fs.String("timeout", engine.DefaultLockTimeout.String(), "how long to wait for a slot of the env lock")
	if code, ok := parseFlags(fs, rest, &asJSON, stdout, stderr, "Usage: spwn up [--json] [--foreground] [--detach] [--profile name]... [--no-wait] [--timeout 10m]"); !ok {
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
	ctx, stop := withInterrupt(ctx)
	defer stop()
	res, code, ok := c.runJob(ctx, api.VerbUp, api.UpArgs{Spec: c.specPath(ctx), Profiles: selection, NoWait: *noWait,
		Timeout: *timeout}, detach)
	if !ok {
		return code
	}
	return c.printStatusResult(res, spec, "  (the env keeps running; `spwn down` destroys it)")
}

func (c *envCtx) printStatusResult(res json.RawMessage, spec *config.Spec, hint string) int {
	var st engine.StatusView
	if err := json.Unmarshal(res, &st); err != nil {
		return c.errorOut(api.CodeInternal, ExitError, "reading the daemon's result: "+err.Error(), nil)
	}
	if c.json {
		return c.writeJSON(st)
	}
	if st.Lock != nil && (st.Lock.State == engine.LockWaiting || st.Lock.State == engine.LockParked) {
		hint = "  (parked until it gets the env lock; `spwn lock` waits for it)"
	}
	printSummary(c.stdout, specFor(spec, &st), &st, hint)
	return ExitOK
}

// specFor adapts the caller's spec to an env whose worktree differs (a clone-mode fork).
func specFor(spec *config.Spec, st *engine.StatusView) *config.Spec {
	if spec == nil || st.Worktree == "" || spec.Root == st.Worktree {
		return spec
	}
	cp := *spec
	cp.Root = st.Worktree
	return &cp
}

func runFork(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	rest, fg, detach := splitMode(args)
	if fg {
		return forkForeground(ctx, rest, asJSON, stdout, stderr)
	}
	fs := newFlags("fork")
	name := fs.String("name", "", "label for the fork")
	mode := fs.String("worktree", "", "clone or shared (default: [fork].worktree)")
	envSel := fs.String("env", "", "env to fork, id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, rest, &asJSON, stdout, stderr, "Usage: spwn fork [--json] [--foreground] [--detach] [--name label] [--worktree clone|shared] [--env id]"); !ok {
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
	t := c.target(ctx, *envSel)
	ctx, stop := withInterrupt(ctx)
	defer stop()
	res, code, ok := c.runJob(ctx, api.VerbFork, api.ForkArgs{Target: api.Target{ID: t.ID, Worktree: t.Worktree},
		Spec: c.specPath(ctx), Label: *name, Mode: *mode}, detach)
	if !ok {
		return code
	}
	var fr engine.ForkResult
	if err := json.Unmarshal(res, &fr); err != nil {
		return c.errorOut(api.CodeInternal, ExitError, "reading the daemon's result: "+err.Error(), nil)
	}
	if c.json {
		return c.writeJSON(fr)
	}
	fmt.Fprintf(stdout, "forked %s -> %s, pause %d ms\n", shortParent(ctx, c, fr.Parent), fr.Slug, fr.PauseMS)
	st, err := c.engine.Status(ctx, fr.ID, "", spec)
	if err != nil {
		return c.fail(err)
	}
	printSummary(stdout, specFor(spec, st), st, "  (the fork keeps running; `spwn down --env "+fr.Slug+"` destroys it)")
	return ExitOK
}

func runReset(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	rest, fg, detach := splitMode(args)
	if fg {
		return resetForeground(ctx, rest, asJSON, stdout, stderr)
	}
	fs := newFlags("reset")
	to := fs.String("to", "", "snapshot id to restore instead of each entry's base")
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, rest, &asJSON, stdout, stderr, "Usage: spwn reset [--json] [--foreground] [--detach] [--to id] [--env id]"); !ok {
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
	t := c.target(ctx, *envSel)
	ctx, stop := withInterrupt(ctx)
	defer stop()
	res, code, ok := c.runJob(ctx, api.VerbReset, api.ResetArgs{Target: api.Target{ID: t.ID, Worktree: t.Worktree},
		Spec: c.specPath(ctx), To: *to}, detach)
	if !ok {
		return code
	}
	return c.printStatusResult(res, spec, "")
}

func runSnapshot(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	rest, fg, detach := splitMode(args)
	for _, a := range rest {
		if a == "--list" || a == "-list" {
			fg = true // listing reads files only
		}
	}
	if fg {
		return snapshotLocal(ctx, rest, asJSON, stdout, stderr)
	}
	fs := newFlags("snapshot")
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, reorderFlags(rest), &asJSON, stdout, stderr, "Usage: spwn snapshot [name] [--json] [--env id] | spwn snapshot --list"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	if _, code, ok := c.loadSpec(ctx); !ok {
		return code
	}
	if fs.NArg() > 1 {
		return c.errorOut(api.CodeUsage, ExitUsage, "expected at most one snapshot name", nil)
	}
	t := c.target(ctx, *envSel)
	res, code, ok := c.runJob(ctx, api.VerbSnapshot, api.SnapshotArgs{Target: api.Target{ID: t.ID, Worktree: t.Worktree},
		Spec: c.specPath(ctx), Name: fs.Arg(0)}, detach)
	if !ok {
		return code
	}
	var meta data.Meta
	if err := json.Unmarshal(res, &meta); err != nil {
		return c.errorOut(api.CodeInternal, ExitError, err.Error(), nil)
	}
	if c.json {
		return c.writeJSON(meta)
	}
	fmt.Fprintln(stdout, meta.ID)
	return ExitOK
}

func runDown(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	rest, fg, detach := splitMode(args)
	if fg {
		return downForeground(ctx, rest, asJSON, stdout, stderr)
	}
	fs := newFlags("down")
	force := fs.Bool("force", false, "skip teardown hooks")
	removeWT := fs.Bool("remove-worktree", false, "remove forked worktrees even when they hold work")
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	if code, ok := parseFlags(fs, rest, &asJSON, stdout, stderr, "Usage: spwn down [--json] [--foreground] [--detach] [--force] [--remove-worktree] [--env id]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	t := c.target(ctx, *envSel)
	// Nothing to do: do not start a daemon just to say so.
	if _, err := c.engine.Status(ctx, t.ID, t.Worktree, nil); errors.Is(err, engine.ErrNoEnv) {
		fmt.Fprintf(stderr, "spwn: no env for %s\n", firstOf(t.ID, t.Worktree))
		if c.json {
			return c.writeJSON(map[string]any{"ok": true, "env": firstOf(t.ID, t.Worktree)})
		}
		return ExitOK
	}
	specPath := ""
	if c.optionalSpec(ctx) != nil {
		specPath = c.specPath(ctx)
	}
	_, code, ok := c.runJob(ctx, api.VerbDown, api.DownArgs{Target: api.Target{ID: t.ID, Worktree: t.Worktree},
		Spec: specPath, Force: *force, RemoveWorktree: *removeWT}, detach)
	if !ok {
		return code
	}
	if c.json {
		return c.writeJSON(map[string]any{"ok": true, "env": firstOf(t.ID, t.Worktree)})
	}
	return ExitOK
}

// runJobList, runJobAttach and runJobCancel are `spwn job list|attach|cancel` (PRD 007 FR-8).
func runJobList(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	c, cl, code, ok := existingDaemon(ctx, args, asJSON, stdout, stderr, "job list")
	if !ok {
		return code
	}
	jobs, err := cl.Jobs(ctx)
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		return c.writeJSON(jobs)
	}
	tw := tabwriter.NewWriter(stdout, 0, 8, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tVERB\tSTATE\tSTARTED")
	for _, j := range jobs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", j.ID, j.Verb, j.State, j.Started.Local().Format("15:04:05"))
	}
	tw.Flush()
	return ExitOK
}

func runJobAttach(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	c, cl, code, ok := existingDaemon(ctx, args, asJSON, stdout, stderr, "job attach")
	if !ok {
		return code
	}
	id := firstArg(args)
	if id == "" {
		return c.errorOut(api.CodeUsage, ExitUsage, "usage: spwn job attach <id>", nil)
	}
	final, err := cl.Attach(ctx, id, c.printEvent)
	if err != nil {
		return c.fail(err)
	}
	res, code, ok := c.finish(final)
	if !ok {
		return code
	}
	if c.json && len(res) > 0 {
		fmt.Fprintln(stdout, string(res))
	}
	return ExitOK
}

func runJobCancel(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	c, cl, code, ok := existingDaemon(ctx, args, asJSON, stdout, stderr, "job cancel")
	if !ok {
		return code
	}
	id := firstArg(args)
	if id == "" {
		return c.errorOut(api.CodeUsage, ExitUsage, "usage: spwn job cancel <id>", nil)
	}
	if err := cl.Cancel(ctx, id); err != nil {
		return c.fail(err)
	}
	return ExitOK
}

func firstArg(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

// existingDaemon connects to a running daemon without starting one.
func existingDaemon(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer, verb string) (*envCtx, *client.Client, int, bool) {
	for _, a := range args {
		if a == "--json" || a == "-json" {
			asJSON = true
		}
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return nil, nil, ExitError, false
	}
	cl := client.New(c.dirs.Socket)
	if _, err := cl.Status(ctx); err != nil {
		return c, nil, c.errorOut(api.CodeNotFound, ExitError, "no spwn daemon is running", nil), false
	}
	return c, cl, ExitOK, true
}

// runDaemon is `spwn daemon` (serve in the foreground; this is what clients launch), `spwn daemon stop` and
// `spwn daemon status`.
func runDaemon(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	switch firstArg(args) {
	case "stop":
		c, cl, code, ok := existingDaemon(ctx, args, asJSON, stdout, stderr, "daemon stop")
		if !ok {
			if c != nil && !c.json {
				return ExitOK // nothing to stop
			}
			return code
		}
		if err := cl.Shutdown(ctx); err != nil {
			return c.fail(err)
		}
		return ExitOK
	case "status":
		c, cl, code, ok := existingDaemon(ctx, args, asJSON, stdout, stderr, "daemon status")
		if !ok {
			return code
		}
		st, err := cl.Status(ctx)
		if err != nil {
			return c.fail(err)
		}
		if c.json {
			return c.writeJSON(st)
		}
		fmt.Fprintf(stdout, "daemon pid %d, version %s, up %s\n", st.PID, st.Version, time.Since(st.Started).Round(time.Second))
		fmt.Fprintf(stdout, "  envs   %s\n", strings.Join(st.Envs, ", "))
		fmt.Fprintf(stdout, "  jobs   %d running\n", st.Jobs)
		if st.ProxyServing {
			fmt.Fprintf(stdout, "  proxy  %s\n", st.Proxy)
		} else {
			fmt.Fprintf(stdout, "  proxy %s\n", st.Proxy) // "proxy unavailable: <addr> in use" (PRD 008 FR-8)
		}
		return ExitOK
	case "":
		dirs, err := paths.Resolve(os.Getenv)
		if err != nil {
			fmt.Fprintf(stderr, "spwn daemon: %v\n", err)
			return ExitError
		}
		ucfg, err := paths.LoadUserConfig(dirs)
		if err != nil {
			fmt.Fprintf(stderr, "spwn daemon: %v\n", err)
			return ExitError
		}
		dirs = dirs.WithUserConfig(ucfg)
		idle := daemon.DefaultIdleTimeout
		if v := os.Getenv("SPWN_DAEMON_IDLE"); v != "" {
			if d, err := time.ParseDuration(v); err == nil {
				idle = d
			}
		}
		err = daemon.Serve(ctx, daemon.Options{Dirs: dirs, User: ucfg, IdleTimeout: idle, Log: stderr, Version: api.BinaryVersion()})
		if errors.Is(err, daemon.ErrRunning) {
			fmt.Fprintln(stderr, "spwn daemon: already running")
			return ExitOK
		}
		if err != nil {
			fmt.Fprintf(stderr, "spwn daemon: %v\n", err)
			return ExitError
		}
		return ExitOK
	}
	fmt.Fprintln(stderr, "Usage: spwn daemon [stop | status] [--json]")
	return ExitUsage
}

// runProxy is `spwn proxy routes [--json]` (PRD 008 FR-10).
func runProxy(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	if firstArg(args) != "routes" {
		fmt.Fprintln(stderr, "Usage: spwn proxy routes [--json]")
		return ExitUsage
	}
	c, cl, code, ok := existingDaemon(ctx, args, asJSON, stdout, stderr, "proxy routes")
	if !ok {
		return code
	}
	routes, err := cl.Routes(ctx)
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		return c.writeJSON(routes)
	}
	st, _ := cl.Status(ctx)
	fmt.Fprintf(stdout, "proxy %s\n", st.Proxy)
	tw := tabwriter.NewWriter(stdout, 0, 8, 2, ' ', 0)
	for _, r := range routes {
		def := ""
		if r.Default {
			def = " (default)"
		}
		up := r.Upstream
		if r.Parked {
			up = "parked (503)"
		}
		fmt.Fprintf(tw, "%s\t-> %s\t%s\t%s%s\n", r.Host, up, r.Env, r.Port, def)
	}
	tw.Flush()
	return ExitOK
}

// runDoctor is `spwn doctor [--fix] [--yes] [--json]` (PRD 009). The check runs here and changes nothing; fixes run
// inside the daemon, the only registry writer.
func runDoctor(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("doctor")
	fix := fs.Bool("fix", false, "repair what the check finds")
	yes := fs.Bool("yes", false, "apply destructive fixes without asking")
	fs.Bool("check", false, "only check (the default)")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn doctor [--fix] [--yes] [--json]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	cl := client.New(c.dirs.Socket)
	opts := doctor.Options{Dirs: c.dirs, Store: registry.Open(c.dirs.State), Containers: container.New(drivers.DockerCLI{}),
		Compose: composedrv.New(drivers.DockerCLI{}), CLIEnv: c.caller.Environ, ProxyAddr: fmt.Sprintf("127.0.0.1:%d", c.user.ProxyListen), Engine: daemonOnly{},
		DaemonAlive: func(ctx context.Context) bool { _, err := cl.Status(ctx); return err == nil }}
	report, err := doctor.Check(ctx, opts)
	if err != nil {
		return c.fail(err)
	}
	if !*fix {
		if c.json {
			c.writeJSON(map[string]any{"ok": report.OK(), "findings": report.Findings})
		} else {
			printFindings(stdout, report.Findings)
		}
		if report.OK() {
			return ExitOK
		}
		return ExitError
	}
	destructive := *yes
	var risky []doctor.Finding
	for _, f := range report.Findings {
		if f.Destructive {
			risky = append(risky, f)
		}
	}
	if len(risky) > 0 && !*yes {
		if isTerminal(os.Stdin) && !c.json {
			printFindings(stdout, risky)
			fmt.Fprint(stdout, "Apply these destructive fixes? [y/N] ")
			ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			destructive = strings.EqualFold(strings.TrimSpace(ans), "y")
			if !destructive {
				fmt.Fprintf(stderr, "spwn: %d destructive fixes skipped\n", len(risky))
			}
		} else {
			fmt.Fprintf(stderr, "spwn: %d destructive fixes skipped; pass --yes to apply them\n", len(risky))
		}
	}
	ctx, stop := withInterrupt(ctx)
	defer stop()
	res, code, ok := c.runJob(ctx, api.VerbDoctorFix, api.DoctorFixArgs{Destructive: destructive}, false)
	if !ok {
		return code
	}
	var out struct {
		Fixed []doctor.Finding `json:"fixed"`
		After doctor.Report    `json:"after"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return c.errorOut(api.CodeInternal, ExitError, err.Error(), nil)
	}
	if c.json {
		c.writeJSON(map[string]any{"ok": out.After.OK(), "fixed": out.Fixed, "findings": out.After.Findings})
	} else {
		fmt.Fprintf(stdout, "fixed %d\n", resolved(report.Findings, out.After.Findings))
		printFindings(stdout, out.After.Findings)
	}
	if out.After.OK() {
		return ExitOK
	}
	return ExitError
}

// daemonOnly stands in for the engine in the CLI's read-only check: adopt and bring-down fixes exist, but only the
// daemon runs them.
type daemonOnly struct{}

func (daemonOnly) Adopt(context.Context, string) error {
	return errors.New("adoption runs in the daemon")
}
func (daemonOnly) BringDown(context.Context, string) error {
	return errors.New("bringing an env down runs in the daemon")
}
func (daemonOnly) Park(context.Context, string) error {
	return errors.New("parking an env runs in the daemon")
}

// printFindings prints one line per finding, problems first, with the fix under it.
func printFindings(w io.Writer, fs []doctor.Finding) {
	var problems, info []doctor.Finding
	for _, f := range fs {
		if f.Severity == doctor.SeverityInfo {
			info = append(info, f)
		} else {
			problems = append(problems, f)
		}
	}
	switch len(problems) {
	case 0:
		fmt.Fprintln(w, "no problems")
	case 1:
		fmt.Fprintln(w, "1 problem")
	default:
		fmt.Fprintf(w, "%d problems\n", len(problems))
	}
	for _, f := range problems {
		who := ""
		if f.Slug != "" {
			who = " " + f.Slug
		}
		fmt.Fprintf(w, "  %s%s: %s\n", f.Kind, who, f.Message)
		if f.Path != "" && !strings.Contains(f.Message, f.Path) {
			fmt.Fprintf(w, "      at %s\n", f.Path)
		}
		if f.Fix != "" {
			note := ""
			if f.Destructive {
				note = " (destructive)"
			}
			fmt.Fprintf(w, "      fix: %s%s\n", f.Fix, note)
		}
	}
	if len(info) > 0 {
		fmt.Fprintln(w, "host")
		for _, f := range info {
			fmt.Fprintf(w, "  %s\n", f.Message)
		}
	}
}

// resolved counts the problems found before the fix that are gone after it, including those the daemon settled
// by adopting orphaned envs when it started.
func resolved(before, after []doctor.Finding) int {
	key := func(f doctor.Finding) string { return string(f.Kind) + "|" + f.Env + "|" + f.Path + "|" + f.Message }
	left := map[string]bool{}
	for _, f := range after {
		left[key(f)] = true
	}
	n := 0
	for _, f := range before {
		if f.Severity != doctor.SeverityInfo && !left[key(f)] {
			n++
		}
	}
	return n
}

// isTerminal reports whether f is a terminal; /dev/null is a character device but not one.
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlReadTermios)
	return err == nil
}
