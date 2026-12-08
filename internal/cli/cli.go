package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Exit codes returned by Run.
const (
	// ExitOK means the verb succeeded.
	ExitOK = 0
	// ExitError means the verb ran and failed.
	ExitError = 1
	// ExitUsage means the arguments were wrong.
	ExitUsage = 2
	// ExitNotImplemented is returned for verbs that exist but have no
	// behavior yet. It shares its value with ExitUsage on purpose: the verb
	// cannot be used.
	ExitNotImplemented = 2
)

// subcommand is a second word a command requires, such as "create" after
// "worktree".
type subcommand struct {
	name    string
	summary string
}

// command is one verb in the usage table.
type command struct {
	name    string
	summary string
	subs    []subcommand
}

// commands returns the verb table in the order usage prints it.
func commands() []command {
	return []command{
		{name: "up", summary: "Create or resume the env for this worktree"},
		{name: "down", summary: "Stop and destroy the env and its children"},
		{name: "fork", summary: "Fork the running world into a child env"},
		{name: "reset", summary: "Return the env's data to its base snapshot"},
		{name: "snapshot", summary: "Capture the env's data as a golden snapshot"},
		{name: "status", summary: "Show the env, its services, ports and URL"},
		{name: "logs", summary: "Tail service logs"},
		{name: "list", summary: "List every env on this machine"},
		{name: "lock", summary: "Take this repo's env lock (`lock status` shows it)"},
		{name: "unlock", summary: "Give the env lock back; the env is parked when someone waits"},
		{name: "check", summary: "Validate spwn.yaml and report file:line errors"},
		{name: "init", summary: "Draft a spwn.yaml from an existing Compose file"},
		{name: "doctor", summary: "Check and repair spwn's state on this machine"},
		{name: "install", summary: "Wire spwn into Claude Code, Herdr or Cursor"},
		{name: "mcp", summary: "Serve the env-scoped MCP server on stdio"},
		{name: "daemon", summary: "Run, stop or inspect the per-user daemon (started on demand)"},
		{name: "job", summary: "Follow or cancel the daemon's jobs", subs: []subcommand{
			{name: "list", summary: "List recent jobs"},
			{name: "attach", summary: "Follow a job's progress"},
			{name: "cancel", summary: "Cancel a job"},
		}},
		{name: "worktree", summary: "Claude Code worktree hook entry points (not built yet)", subs: []subcommand{
			{name: "create", summary: "Create a worktree and bring its env up (not built yet)"},
			{name: "remove", summary: "Bring an env down and remove its worktree (not built yet)"},
		}},
		{name: "proxy", summary: "Manage the *.localhost reverse proxy"},
		{name: "version", summary: "Print the spwn version"},
	}
}

// Run executes the spwn command line and returns the process exit code.
// args excludes the program name. Human output goes to stderr and, when
// --json is given, machine output goes to stdout.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("spwn", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	jsonOut := global.Bool("json", false, "machine-readable output")
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout)
			return ExitOK
		}
		fmt.Fprintf(stderr, "spwn: %v\n\n", err)
		printUsage(stderr)
		return ExitUsage
	}
	rest := global.Args()
	if len(rest) == 0 {
		printUsage(stderr)
		return ExitUsage
	}
	if rest[0] == "help" {
		printUsage(stdout)
		return ExitOK
	}

	cmd, ok := lookup(rest[0])
	if !ok {
		fmt.Fprintf(stderr, "spwn: unknown command %q\n\n", rest[0])
		printUsage(stderr)
		return ExitUsage
	}
	verb := cmd.name
	rest = rest[1:]
	if len(cmd.subs) > 0 {
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			if len(rest) > 0 && isHelpFlag(rest[0]) {
				printCommandUsage(stdout, cmd)
				return ExitOK
			}
			fmt.Fprintf(stderr, "spwn %s: expected one of %s\n", cmd.name, subNames(cmd))
			return ExitUsage
		}
		sub, ok := lookupSub(cmd, rest[0])
		if !ok {
			fmt.Fprintf(stderr, "spwn %s: unknown subcommand %q, expected one of %s\n", cmd.name, rest[0], subNames(cmd))
			return ExitUsage
		}
		verb = cmd.name + " " + sub.name
		rest = rest[1:]
	}

	// Env verbs parse their own flags (--force, -n, -f, --profile).
	if h, ok := envHandlers[verb]; ok {
		return h(ctx, rest, *jsonOut, stdout, stderr)
	}

	fs := flag.NewFlagSet("spwn "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	verbJSON := fs.Bool("json", false, "machine-readable output")
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printCommandUsage(stdout, cmd)
			return ExitOK
		}
		fmt.Fprintf(stderr, "spwn %s: %v\n", verb, err)
		return ExitUsage
	}

	asJSON := *jsonOut || *verbJSON
	switch verb {
	case "check":
		return runCheck(ctx, fs.Args(), asJSON, stdout, stderr)
	case "version":
		return runVersion(asJSON, stdout, stderr)
	}
	return notImplemented(stdout, stderr, asJSON, verb)
}

// notImplemented reports that verb exists but has no behavior yet.
func notImplemented(stdout, stderr io.Writer, asJSON bool, verb string) int {
	err := spwnerr.NotImplemented(verb)
	if asJSON {
		resp := api.Response{Error: &api.Error{Code: api.CodeNotImplemented, Message: err.Error()}}
		if encErr := json.NewEncoder(stdout).Encode(resp); encErr != nil {
			fmt.Fprintf(stderr, "spwn: writing output: %v\n", encErr)
		}
		return ExitNotImplemented
	}
	fmt.Fprintln(stderr, err)
	return ExitNotImplemented
}

func lookup(name string) (command, bool) {
	for _, c := range commands() {
		if c.name == name {
			return c, true
		}
	}
	return command{}, false
}

func lookupSub(c command, name string) (subcommand, bool) {
	for _, s := range c.subs {
		if s.name == name {
			return s, true
		}
	}
	return subcommand{}, false
}

func subNames(c command) string {
	names := make([]string, 0, len(c.subs))
	for _, s := range c.subs {
		names = append(names, s.name)
	}
	return strings.Join(names, "|")
}

func isHelpFlag(s string) bool {
	return s == "-h" || s == "-help" || s == "--help"
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: spwn [--json] <command> [arguments]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "spwn forks and resets a running development world: services, data, ports and URL.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
	for _, c := range commands() {
		if len(c.subs) == 0 {
			fmt.Fprintf(tw, "  %s\t%s\n", c.name, c.summary)
			continue
		}
		for _, s := range c.subs {
			fmt.Fprintf(tw, "  %s %s\t%s\n", c.name, s.name, s.summary)
		}
	}
	tw.Flush()
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Flags:")
	fmt.Fprintln(w, "  --json    machine-readable output on stdout")
	fmt.Fprintln(w, "  --help    show this help")
}

func printCommandUsage(w io.Writer, c command) {
	if len(c.subs) == 0 {
		fmt.Fprintf(w, "Usage: spwn %s [--json]\n\n%s\n", c.name, c.summary)
		return
	}
	fmt.Fprintf(w, "Usage: spwn %s <%s> [--json]\n\n%s\n\n", c.name, subNames(c), c.summary)
	tw := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
	for _, s := range c.subs {
		fmt.Fprintf(tw, "  %s\t%s\n", s.name, s.summary)
	}
	tw.Flush()
}
