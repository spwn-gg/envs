package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/client"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/engine"
)

// runLock is `spwn lock [--env id] [--timeout 10m] [--no-wait] [--json] [--detach]` and `spwn lock status`
// (PRD 013 FR-4, FR-13). Waiting is a streamed job: Ctrl-C leaves the queue.
func runLock(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	if firstArg(args) == "status" {
		return runLockStatus(ctx, dropFirst(args, "status"), asJSON, stdout, stderr)
	}
	rest, fg, detach := splitMode(args)
	fs := newFlags("lock")
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	timeout := fs.String("timeout", engine.DefaultLockTimeout.String(), "how long to wait for the slot")
	noWait := fs.Bool("no-wait", false, "queue and return at once")
	usage := "Usage: spwn lock [--json] [--detach] [--env id] [--timeout 10m] [--no-wait] | spwn lock status [--json]"
	if code, ok := parseFlags(fs, rest, &asJSON, stdout, stderr, usage); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	if fg {
		return c.errorOut(api.CodeUsage, ExitUsage, "the env lock lives in the daemon; `spwn lock` has no --foreground mode", nil)
	}
	if _, err := time.ParseDuration(*timeout); err != nil {
		return c.errorOut(api.CodeUsage, ExitUsage, fmt.Sprintf("--timeout %q: want a duration such as 10m", *timeout), nil)
	}
	t := c.target(ctx, *envSel)
	args2 := api.LockArgs{Target: api.Target{ID: t.ID, Worktree: t.Worktree}, NoWait: *noWait, Timeout: *timeout}
	if *envSel == "" {
		if _, code, ok := c.loadSpec(ctx); !ok {
			return code
		}
		args2.Spec = c.specPath(ctx)
	}
	ctx, stop := withInterrupt(ctx)
	defer stop()
	res, code, ok := c.runJob(ctx, api.VerbLock, args2, detach)
	if !ok {
		return code
	}
	var lr engine.LockResult
	if err := json.Unmarshal(res, &lr); err != nil {
		return c.errorOut(api.CodeInternal, ExitError, "reading the daemon's result: "+err.Error(), nil)
	}
	if c.json {
		return c.writeJSON(lr)
	}
	switch lr.State {
	case engine.LockNone:
		fmt.Fprintf(stdout, "%s needs no lock ([limits] active = 0)\n", lr.Env)
	case engine.LockWaiting:
		fmt.Fprintf(stdout, "waiting  %s at position %d; slot held by %s (`spwn lock` waits for it)\n", lr.Env, lr.Position, lr.Holder)
	default:
		line := fmt.Sprintf("active   %s", lr.Env)
		if lr.Holder != "" && lr.Holder != lr.Env {
			line += " (sharing the slot of " + lr.Holder + ")"
		}
		if lr.ExpiresAt != nil {
			line += fmt.Sprintf("  lease expires in %s", time.Until(*lr.ExpiresAt).Round(time.Second))
		}
		fmt.Fprintln(stdout, line)
		printReadyLine(stdout, lr.URLs, lr.Ports)
	}
	return ExitOK
}

// printReadyLine prints `ready <url> (port :n, ...)` for a granted env.
func printReadyLine(w io.Writer, urls map[string]string, ports map[string]int) {
	var names []string
	for n := range ports {
		names = append(names, n)
	}
	sort.Strings(names)
	var ps []string
	for _, n := range names {
		ps = append(ps, fmt.Sprintf("%s :%d", n, ports[n]))
	}
	var us []string
	for _, u := range urls {
		us = append(us, u)
	}
	sort.Strings(us)
	fmt.Fprintf(w, "ready    %s   (%s)\n", strings.Join(us, " "), strings.Join(ps, ", "))
}

func dropFirst(args []string, word string) []string {
	for i, a := range args {
		if a == word {
			return append(append([]string(nil), args[:i]...), args[i+1:]...)
		}
	}
	return args
}

// runUnlock is `spwn unlock [--env id] [--keep-running] [--force] [--json] [--detach]` (PRD 013 FR-5, FR-7, FR-15).
// --keep-running is on by default for the CLI: the slot is given back only when someone waits. It never starts a
// daemon: with none running, nothing holds a lock.
func runUnlock(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	rest, _, detach := splitMode(args)
	fs := newFlags("unlock")
	envSel := fs.String("env", "", "env id or slug (default: this worktree's)")
	keep := fs.Bool("keep-running", true, "give the slot back only when another env waits (--keep-running=false parks it)")
	force := fs.Bool("force", false, "release another session's lock; its holder learns it lost it")
	usage := "Usage: spwn unlock [--json] [--detach] [--env id] [--keep-running=false] [--force]"
	if code, ok := parseFlags(fs, rest, &asJSON, stdout, stderr, usage); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	t := c.target(ctx, *envSel)
	cl := client.New(c.dirs.Socket)
	if _, err := cl.Status(ctx); err != nil {
		// No daemon: no env runs under it, so none holds a lock (FR-15: the SessionEnd hook stays fast).
		res := engine.UnlockResult{State: engine.LockNone, Env: firstOf(t.ID, t.Worktree)}
		if c.json {
			return c.writeJSON(res)
		}
		fmt.Fprintln(stdout, "no spwn daemon runs; nothing holds a lock")
		return ExitOK
	}
	ctx, stop := withInterrupt(ctx)
	defer stop()
	res, code, ok := c.runJobOn(ctx, cl, api.VerbUnlock, api.UnlockArgs{Target: api.Target{ID: t.ID, Worktree: t.Worktree},
		KeepRunning: *keep, Force: *force}, detach)
	if !ok {
		return code
	}
	var ur engine.UnlockResult
	if err := json.Unmarshal(res, &ur); err != nil {
		return c.errorOut(api.CodeInternal, ExitError, "reading the daemon's result: "+err.Error(), nil)
	}
	if c.json {
		return c.writeJSON(ur)
	}
	switch {
	case ur.State == engine.LockParked && ur.Next != nil:
		fmt.Fprintf(stdout, "granted: %s parked, %s resumed\n", ur.Env, *ur.Next)
	case ur.State == engine.LockParked:
		fmt.Fprintf(stdout, "parked   %s\n", ur.Env)
	case ur.State == engine.LockActive:
		fmt.Fprintf(stdout, "%s keeps running: nobody waits (`spwn unlock --keep-running=false` parks it)\n", ur.Env)
	case ur.State == engine.LockWaiting:
		fmt.Fprintf(stdout, "%s still waits\n", ur.Env)
	default:
		fmt.Fprintf(stdout, "%s holds no lock\n", ur.Env)
	}
	return ExitOK
}

// runLockStatus is `spwn lock status [--json]`: holders with their lease, the queue in order, and parked envs of
// this worktree's repo (FR-13). It reads the registry and never starts a daemon.
func runLockStatus(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("lock status")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn lock status [--json]"); !ok {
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
	v, err := c.engine.LockStatus(ctx, spec.Name, spec)
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		return c.writeJSON(v)
	}
	printLockStatus(stdout, v, spec, time.Now())
	return ExitOK
}

func printLockStatus(w io.Writer, v *engine.LockStatusView, spec *config.Spec, now time.Time) {
	if v.Active <= 0 {
		fmt.Fprintf(w, "env lock of %s is off ([limits] active = 0)\n", v.Project)
	} else {
		head := fmt.Sprintf("env lock of %s: active = %d", v.Project, v.Active)
		if v.Over > 0 {
			head += fmt.Sprintf(" (%d over the cap; the next grant waits for them)", v.Over)
		}
		fmt.Fprintln(w, head)
	}
	tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
	for _, h := range v.Holders {
		by := "cli"
		switch h.HeldBy {
		case "mcp":
			by = "mcp session " + short(strings.Join(h.Sessions, ","))
		case "cli+mcp":
			by = "cli and mcp session " + short(strings.Join(h.Sessions, ","))
		}
		detail := fmt.Sprintf("held by %s (idle %s", by, now.Sub(h.LastActive).Round(time.Second))
		if h.ExpiresAt != nil {
			detail += fmt.Sprintf(", lease expires in %s", h.ExpiresAt.Sub(now).Round(time.Second))
		}
		fmt.Fprintf(tw, "active\t%s\t%s)\n", h.Slug, detail)
	}
	for _, q := range v.Queue {
		state := fmt.Sprintf("position %d since %s", q.Position, q.RequestedAt.Local().Format("15:04"))
		if q.Failed {
			state += " (resume failed; waits for its next lock)"
		}
		fmt.Fprintf(tw, "waiting\t%s\t%s\n", q.Slug, state)
	}
	for _, p := range v.Parked {
		fmt.Fprintf(tw, "parked\t%s\tsince %s\n", p.Slug, p.Since.Local().Format("15:04"))
	}
	tw.Flush()
	for _, l := range v.Lost {
		fmt.Fprintf(w, "lost     %s: %s\n", l.EnvID, l.Reason)
	}
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8] + "…"
	}
	return s
}

// lockLine is the lock line of `spwn status` and up's summary, or "" when the lock is off.
func lockLine(l *engine.LockView) string {
	if l == nil || l.State == engine.LockNone {
		return ""
	}
	s := "  lock " + l.State
	switch l.State {
	case engine.LockActive:
		if l.ExpiresAt != nil {
			s += fmt.Sprintf(" (lease expires in %s)", time.Until(*l.ExpiresAt).Round(time.Second))
		}
	case engine.LockWaiting:
		s += fmt.Sprintf(" at position %d; slot held by %s (`spwn lock` waits for it)", l.Position, l.Holder)
	case engine.LockParked:
		if l.Holder != "" {
			s += "; slot held by " + l.Holder
		}
		s += " (`spwn lock` resumes it)"
	}
	if l.Lost != "" {
		s += "\n  " + l.Lost
	}
	return s
}

// lockWarning is what `spwn up --foreground` prints in a repo with the env lock on (PRD 013 FR-12).
func lockWarning(spec *config.Spec) string {
	if spec == nil || spec.Limits.Active < 1 {
		return ""
	}
	return fmt.Sprintf("spwn: warning: --foreground ignores the env lock ([limits] active = %d); this env is not counted", spec.Limits.Active)
}
