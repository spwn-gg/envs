package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/install"
)

// runInstall is `spwn install [--host claude-code] [--dry-run] [--json]` (R11; PRD 013 FR-8, FR-15): spwn's
// Claude Code hooks and MCP server entry, edited idempotently in the project holding spwn.toml.
func runInstall(ctx context.Context, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := newFlags("install")
	host := fs.String("host", string(install.HostClaudeCode), "claude-code (herdr and cursor arrive later)")
	dry := fs.Bool("dry-run", false, "print the planned edits and write nothing")
	if code, ok := parseFlags(fs, args, &asJSON, stdout, stderr, "Usage: spwn install [--json] [--host claude-code] [--dry-run]"); !ok {
		return code
	}
	c, err := newEnvCtx(stdout, stderr, asJSON)
	if err != nil {
		fmt.Fprintf(stderr, "spwn: %v\n", err)
		return ExitError
	}
	path, err := config.Find(ctx, c.caller.Cwd)
	if err != nil {
		return c.errorOut(api.CodeNotFound, ExitUsage, "no spwn.toml found for "+c.caller.Cwd+"; run spwn install in the project", nil)
	}
	changes, err := install.Install(ctx, install.Options{Host: install.Host(*host), ProjectDir: filepath.Dir(path), DryRun: *dry})
	if err != nil {
		return c.fail(err)
	}
	if c.json {
		if changes == nil {
			changes = []install.Change{}
		}
		return c.writeJSON(map[string]any{"dry_run": *dry, "changes": changes})
	}
	if len(changes) == 0 {
		fmt.Fprintln(stdout, "spwn is already installed for "+*host)
		return ExitOK
	}
	verb := "updated"
	if *dry {
		verb = "would update"
	}
	for _, ch := range changes {
		fmt.Fprintf(stdout, "%s %s: %s\n", verb, ch.File, ch.Summary)
	}
	return ExitOK
}
