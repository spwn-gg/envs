package agentctx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Input is everything the files are rendered from. It holds ports, URLs, paths and guidance only: never a secret.
type Input struct {
	// Dir is the worktree's .spwn directory (or .spwn/forks/<slug> for a shared child).
	Dir string
	// Path is the AGENT.md file to write; empty means Dir/AGENT.md.
	Path string
	// Worktree is the env's worktree; IncludeIn paths are relative to it.
	Worktree string
	EnvID    string
	Slug     string
	Project  string
	// Parent is the slug of the env this one was forked from, if any.
	Parent string
	Ports  map[string]int
	// URLs are preview URLs by route; VolumeURLs are the volumes' url values by volume name.
	URLs       map[string]string
	VolumeURLs map[string]string
	// Tools are the MCP tools the agent can call.
	Tools []string
	// Notes is the repo's [agent] notes.
	Notes string
	// IncludeIn lists the host context files that get an import line.
	IncludeIn []string
	// LockActive is [limits].active; with 1 or more AGENT.md opens with the env lock rule (PRD 013 FR-14).
	LockActive int
	// EnvFile is the env file's path as the agent should name it (relative to the worktree when inside it) and
	// EnvFileFormat its format, "dotenv" or "json" (PRD 016 FR-9). Empty leaves the line out.
	EnvFile, EnvFileFormat string
}

// LockRule is the paragraph AGENT.md opens with when the repo caps running envs (PRD 013 FR-14), or "" when the
// lock is off. It tells the agent to lock before using the env, unlock when done, and to expect a wait.
func LockRule(active int) string {
	if active < 1 {
		return ""
	}
	n := "one env"
	if active > 1 {
		n = fmt.Sprintf("%d envs", active)
	}
	return fmt.Sprintf(`## Before you use this env: take the lock

This repo runs at most %s at a time on this machine ([limits] active = %d). Other envs are parked: their
services are stopped, their data, ports and URLs kept.

- Call `+"`env_lock`"+` before you use the env (run tests, call its URLs, query its databases). It returns when
  the env is running, with its ports and URLs. If another session holds the lock, expect to wait: the call blocks
  until the slot is yours, or returns your place in the queue with `+"`wait = false`"+`.
- Call `+"`env_unlock`"+` when your task is done, so the next session gets the slot. Your env is parked, not
  destroyed: `+"`env_lock`"+` brings it back as you left it.
- `+"`env_status`"+` tells you whether you hold the lock. If a call fails saying you lost the lock (you were idle
  too long, or a human released it), call `+"`env_lock`"+` again.
- Forks you make while holding the lock share your slot.
`, n, active)
}

// Render returns AGENT.md for in. The same input gives byte-identical output.
func Render(in Input) []byte {
	var b bytes.Buffer
	if rule := LockRule(in.LockActive); rule != "" {
		b.WriteString(rule)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "# spwn env %s\n\n", in.Slug)
	fmt.Fprintf(&b, "This worktree runs in its own spwn env `%s` (id `%s`, project `%s`)", in.Slug, in.EnvID, in.Project)
	if in.Parent != "" {
		fmt.Fprintf(&b, ", forked from `%s`", in.Parent)
	}
	b.WriteString(". Its services, volumes, ports and URLs are yours alone; other worktrees have their own.\n")

	if len(in.Ports) > 0 {
		b.WriteString("\n## Ports\n\nCode reaches services on 127.0.0.1; preview URLs are for browsers.\n\n")
		b.WriteString("| Port | Address | Preview URL |\n| --- | --- | --- |\n")
		for _, n := range sortedKeys(in.Ports) {
			fmt.Fprintf(&b, "| %s | 127.0.0.1:%d | %s |\n", n, in.Ports[n], in.URLs[n])
		}
		if in.EnvFile != "" {
			use := "`source` it, or point your framework at it"
			if in.EnvFileFormat == "json" {
				use = "read it from there"
			}
			fmt.Fprintf(&b, "\nThe same ports and URLs, with the variables `[env_file]` adds, are in `%s` (%s): %s.\n", in.EnvFile, in.EnvFileFormat, use)
		}
	}
	if len(in.VolumeURLs) > 0 {
		b.WriteString("\n## Volumes\n\n")
		for _, n := range sortedKeys(in.VolumeURLs) {
			fmt.Fprintf(&b, "- %s: `%s`\n", n, in.VolumeURLs[n])
		}
	}
	if len(in.Tools) > 0 {
		tools := append([]string(nil), in.Tools...)
		sort.Strings(tools)
		b.WriteString("\n## Tools\n\nThe `spwn` MCP server acts on this env and its forks only: ")
		for i, t := range tools {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "`%s`", t)
		}
		b.WriteString(".\n")
	}
	b.WriteString(`
## When to fork or reset

- Before a destructive change (a migration, a bulk delete, a risky script), fork the env (` + "`env_fork`" + ` or
  ` + "`spwn fork`" + `) and try it on the copy.
- After you broke the env's state, reset it (` + "`env_reset`" + ` or ` + "`spwn reset`" + `): its volumes return to their
  base snapshot.
- ` + "`spwn status`" + ` and ` + "`spwn logs`" + ` show what runs and why it failed.
`)
	if notes := strings.TrimSpace(in.Notes); notes != "" {
		b.WriteString("\n## Notes\n\n")
		b.WriteString(notes)
		b.WriteString("\n")
	}
	return b.Bytes()
}

// Import block markers in include_in files.
const (
	beginMarker = "<!-- spwn:begin (managed by spwn; edits here are replaced) -->"
	endMarker   = "<!-- spwn:end -->"
)

// Write renders AGENT.md and updates IncludeIn files with an import line. Unchanged files are not rewritten.
// .spwn/env is written by the engine's env file step, not here.
func Write(ctx context.Context, in Input) error {
	path := in.Path
	if path == "" {
		path = filepath.Join(in.Dir, "AGENT.md")
	}
	if err := writeIfChanged(path, Render(in)); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	for _, inc := range in.IncludeIn {
		target := inc
		if !filepath.IsAbs(target) {
			target = filepath.Join(in.Worktree, inc)
		}
		rel, err := filepath.Rel(filepath.Dir(target), path)
		if err != nil {
			rel = path
		}
		if err := includeIn(target, "@"+filepath.ToSlash(rel)); err != nil {
			return fmt.Errorf("adding the AGENT.md import to %s: %w", target, err)
		}
	}
	return nil
}

// includeIn puts line inside spwn's marked block of file, creating the block (or the file) once.
func includeIn(file, line string) error {
	cur, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	block := beginMarker + "\n" + line + "\n" + endMarker
	s := string(cur)
	var next string
	if i := strings.Index(s, beginMarker); i >= 0 {
		j := strings.Index(s[i:], endMarker)
		if j < 0 {
			return fmt.Errorf("%s has %q without %q", file, beginMarker, endMarker)
		}
		next = s[:i] + block + s[i+j+len(endMarker):]
	} else {
		next = s
		if next != "" && !strings.HasSuffix(next, "\n") {
			next += "\n"
		}
		if next != "" {
			next += "\n"
		}
		next += block + "\n"
	}
	return writeIfChanged(file, []byte(next))
}

func writeIfChanged(path string, b []byte) error {
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, b) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
