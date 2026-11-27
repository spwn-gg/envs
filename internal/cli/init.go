package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/scaffold"
)

const initUsage = "Usage: spwn init [--json] [--stdout] [--compose <file>]..."

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// runInit is `spwn init` (R13, PRD 011): it drafts spwn.toml in the worktree root from the repository's Compose
// file, never overwriting an existing one. --stdout prints the draft instead; --json prints
// {path, services, ports, notes} (and the draft itself with --stdout).
func runInit(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	flags := newFlags("init")
	var composeFiles stringList
	flags.Var(&composeFiles, "compose", "Compose file to read; repeatable, default: docker compose's discovery")
	toStdout := flags.Bool("stdout", false, "print the draft instead of writing spwn.toml")
	if code, ok := parseFlags(flags, args, &asJSON, stdout, stderr, initUsage); !ok {
		return code
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "spwn init: unexpected argument %q\n%s\n", flags.Arg(0), initUsage)
		return ExitUsage
	}
	fail := func(code string, exit int, msg string) int {
		if asJSON {
			_ = writeJSONResponse(stdout, stderr, api.Response{Error: &api.Error{Code: code, Message: msg}})
		}
		fmt.Fprintf(stderr, "spwn init: %s\n", msg)
		return exit
	}

	cwd, err := os.Getwd()
	if err != nil {
		return fail(api.CodeInternal, ExitError, err.Error())
	}
	root, err := config.WorktreeRoot(ctx, cwd)
	if err != nil {
		return fail(api.CodeInternal, ExitError, err.Error())
	}
	path := filepath.Join(root, config.FileName)
	shown := path
	if rel, err := filepath.Rel(cwd, path); err == nil && !strings.HasPrefix(rel, "..") {
		shown = rel
	}
	if !*toStdout {
		if _, err := os.Stat(path); err == nil {
			return fail(api.CodeExists, ExitError, shown+" already exists; spwn init never overwrites it. Move it away, or use --stdout to see the draft")
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fail(api.CodeInternal, ExitError, err.Error())
		}
	}
	for i, f := range composeFiles {
		if !filepath.IsAbs(f) {
			composeFiles[i] = filepath.Join(cwd, f)
		}
	}

	res, err := scaffold.Draft(ctx, scaffold.Options{ProjectDir: root, ComposeFiles: composeFiles})
	if err != nil {
		return fail(api.CodeInternal, ExitError, err.Error())
	}

	if *toStdout {
		if !asJSON {
			if _, err := stdout.Write(res.TOML); err != nil {
				return fail(api.CodeInternal, ExitError, "writing output: "+err.Error())
			}
		}
	} else {
		// O_EXCL closes the window between the Stat above and the write: a concurrent init loses, never overwrites.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, fs.ErrExist) {
			return fail(api.CodeExists, ExitError, shown+" already exists; spwn init never overwrites it")
		}
		if err != nil {
			return fail(api.CodeInternal, ExitError, err.Error())
		}
		if _, err := f.Write(res.TOML); err != nil {
			_ = f.Close()
			return fail(api.CodeInternal, ExitError, "writing "+shown+": "+err.Error())
		}
		if err := f.Close(); err != nil {
			return fail(api.CodeInternal, ExitError, "writing "+shown+": "+err.Error())
		}
	}

	if asJSON {
		out := initReport{Services: res.Services, Ports: res.Ports, Notes: res.Notes, Files: res.Files, Name: res.Name}
		if out.Services == nil {
			out.Services = []scaffold.ServiceSummary{}
		}
		if out.Ports == nil {
			out.Ports = []scaffold.PortSummary{}
		}
		if out.Notes == nil {
			out.Notes = []string{}
		}
		if out.Files == nil {
			out.Files = []string{}
		}
		if *toStdout {
			out.Draft = string(res.TOML)
		} else {
			out.Path = shown
		}
		return writeJSONResponse(stdout, stderr, out)
	}
	printInitSummary(stderr, res, shown, *toStdout)
	return ExitOK
}

// initReport is `spwn init --json`.
type initReport struct {
	Path     string                    `json:"path"`
	Name     string                    `json:"name"`
	Files    []string                  `json:"files"`
	Services []scaffold.ServiceSummary `json:"services"`
	Ports    []scaffold.PortSummary    `json:"ports"`
	Notes    []string                  `json:"notes"`
	Draft    string                    `json:"draft,omitempty"`
}

func writeJSONResponse(stdout, stderr io.Writer, v any) int {
	c := &envCtx{stdout: stdout, stderr: stderr, json: true}
	return c.writeJSON(v)
}

// printInitSummary is the next-steps block of PRD 011 FR-10.
func printInitSummary(w io.Writer, res *scaffold.Result, shown string, printed bool) {
	switch {
	case len(res.Files) == 0 && printed:
		fmt.Fprintf(w, "spwn: drafted a minimal %s (no Compose file found); printed, not written\n", config.FileName)
	case len(res.Files) == 0:
		fmt.Fprintf(w, "spwn: drafted a minimal %s (no Compose file found)\n", shown)
	case printed:
		fmt.Fprintf(w, "spwn: drafted %s from %s; printed, not written\n", config.FileName, strings.Join(res.Files, " and "))
	default:
		fmt.Fprintf(w, "spwn: drafted %s from %s\n", shown, strings.Join(res.Files, " and "))
	}
	var services []string
	for _, s := range res.Services {
		item := s.Name
		var attrs []string
		if s.Known != "" {
			attrs = append(attrs, s.Known)
		}
		if s.Volume != "" {
			attrs = append(attrs, "volume "+s.Volume)
		}
		if s.Fork == "empty" {
			attrs = append(attrs, "fork empty")
		}
		if len(attrs) > 0 {
			item += " (" + strings.Join(attrs, ", ") + ")"
		}
		services = append(services, item)
	}
	fmt.Fprintf(w, "  services  %s\n", strings.Join(services, ", "))
	if len(res.Ports) > 0 {
		var ports []string
		for _, p := range res.Ports {
			if p.Container == 0 {
				ports = append(ports, p.Name)
				continue
			}
			ports = append(ports, p.Name+" "+strconv.Itoa(p.Container))
		}
		fmt.Fprintf(w, "  ports     %s\n", strings.Join(ports, ", "))
	}
	for i, n := range res.Notes {
		label := "notes    "
		if i > 0 {
			label = "         "
		}
		fmt.Fprintf(w, "  %s %s\n", label, n)
	}
	next := "spwn up"
	if printed {
		next = "save the draft as " + config.FileName + ", then spwn up"
	}
	fmt.Fprintf(w, "next: %s\n", next)
}
