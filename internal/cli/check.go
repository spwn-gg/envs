package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/compose"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/drivers"
	composedrv "github.com/spwn-gg/envs/internal/drivers/compose"
)

// composeChecker answers whether docker compose is available; the tests swap it for a fake.
var composeChecker interface {
	Available(ctx context.Context, env []string) error
} = composedrv.New(drivers.DockerCLI{})

// checkReport is the --json output of spwn check (PRD 001 FR-14).
type checkReport struct {
	OK          bool              `json:"ok"`
	Diagnostics []checkDiagnostic `json:"diagnostics"`
}

type checkDiagnostic struct {
	Severity string `json:"severity"`
	Key      string `json:"key"`
	Message  string `json:"message"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
}

// runCheck implements spwn check [--json] [path]. Exit codes: 0 no errors (warnings allowed), 1 errors or an I/O
// failure, 2 usage errors or no spwn.toml.
func runCheck(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	var positional []string
	for _, a := range args {
		switch {
		case a == "--json" || a == "-json":
			asJSON = true
		case strings.HasPrefix(a, "-") && a != "-":
			return failCheck(stdout, stderr, asJSON, api.CodeUsage, ExitUsage, fmt.Sprintf("unknown flag %s", a))
		default:
			positional = append(positional, a)
		}
	}
	if len(positional) > 1 {
		return failCheck(stdout, stderr, asJSON, api.CodeUsage, ExitUsage, "expected at most one path")
	}

	path, code, msg := resolveCheckPath(ctx, positional)
	if code != ExitOK {
		apiCode := api.CodeNotFound
		if code == ExitError {
			apiCode = api.CodeInternal
		}
		return failCheck(stdout, stderr, asJSON, apiCode, code, msg)
	}

	spec, diags, err := config.Load(ctx, path, config.LoadOptions{LocalOverrides: true})
	if err != nil {
		return failCheck(stdout, stderr, asJSON, api.CodeInternal, ExitError, err.Error())
	}
	if spec != nil {
		diags = append(diags, checkCompose(ctx, spec)...)
		config.SortDiagnostics(diags)
	}
	ok := !config.HasErrors(diags)

	if asJSON {
		report := checkReport{OK: ok, Diagnostics: make([]checkDiagnostic, 0, len(diags))}
		for _, d := range diags {
			report.Diagnostics = append(report.Diagnostics, checkDiagnostic{
				Severity: string(d.Severity), Key: d.Key, Message: d.Message,
				File: d.Position.File, Line: d.Position.Line, Column: d.Position.Column,
			})
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "spwn check: writing output: %v\n", err)
			return ExitError
		}
	} else {
		warnings := 0
		for _, d := range diags {
			fmt.Fprintln(stderr, config.FormatDiagnostic(d))
			if d.Severity == config.SeverityWarning {
				warnings++
			}
		}
		if ok {
			suffix := ""
			if warnings > 0 {
				suffix = fmt.Sprintf(" (%d %s)", warnings, plural(warnings, "warning", "warnings"))
			}
			fmt.Fprintf(stderr, "%s: ok%s\n", path, suffix)
		}
	}
	if !ok {
		return ExitError
	}
	return ExitOK
}

// checkCompose validates a spec's compose services against its Compose project (PRD 010 FR-1, FR-2): a project that
// does not load is an error at [compose].files with the Compose loader's message, each mismatch an error at its
// spwn.toml key, and a missing docker compose a warning (NFR-3).
func checkCompose(ctx context.Context, spec *config.Spec) []config.Diagnostic {
	hasCompose := false
	for _, svc := range spec.Services {
		if svc.Driver == config.DriverCompose {
			hasCompose = true
		}
	}
	if !hasCompose {
		return nil
	}
	var diags []config.Diagnostic
	p, err := compose.Load(ctx, compose.Options{Worktree: spec.Root, Files: spec.Compose.Files, Env: os.Environ()})
	if err != nil {
		return []config.Diagnostic{{Severity: config.SeverityError, Key: "compose.files", Message: err.Error(),
			Position: spec.Position("compose.files")}}
	}
	for _, pr := range compose.Validate(p, spec) {
		diags = append(diags, config.Diagnostic{Severity: config.SeverityError, Key: pr.Key, Message: pr.Message,
			Position: spec.Position(pr.Key)})
	}
	if err := composeChecker.Available(ctx, os.Environ()); err != nil {
		diags = append(diags, config.Diagnostic{Severity: config.SeverityWarning, Key: "compose", Position: spec.Position("compose"),
			Message: "spwn up will fail: " + err.Error()})
	}
	return diags
}

// resolveCheckPath picks the file to check. A path argument may name the file or a directory holding spwn.toml;
// with no argument, spwn.toml is found from the working directory. The returned path is relative to the working
// directory when possible, so diagnostics stay short.
func resolveCheckPath(ctx context.Context, positional []string) (path string, code int, msg string) {
	if len(positional) == 1 {
		p := positional[0]
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return "", ExitUsage, fmt.Sprintf("no such file: %s", p)
		}
		if err != nil {
			return "", ExitError, err.Error()
		}
		if fi.IsDir() {
			p = filepath.Join(p, config.FileName)
			if _, err := os.Stat(p); err != nil {
				return "", ExitUsage, fmt.Sprintf("no %s in %s", config.FileName, positional[0])
			}
		}
		return p, ExitOK, ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", ExitError, err.Error()
	}
	found, err := config.Find(ctx, cwd)
	if errors.Is(err, config.ErrNotFound) {
		return "", ExitUsage, err.Error()
	}
	if err != nil {
		return "", ExitError, err.Error()
	}
	if rel, err := filepath.Rel(cwd, found); err == nil {
		return rel, ExitOK, ""
	}
	return found, ExitOK, ""
}

func failCheck(stdout, stderr io.Writer, asJSON bool, apiCode string, exit int, msg string) int {
	if asJSON {
		resp := api.Response{Error: &api.Error{Code: apiCode, Message: msg}}
		if err := json.NewEncoder(stdout).Encode(resp); err != nil {
			fmt.Fprintf(stderr, "spwn check: writing output: %v\n", err)
		}
		return exit
	}
	fmt.Fprintf(stderr, "spwn check: %s\n", msg)
	return exit
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
