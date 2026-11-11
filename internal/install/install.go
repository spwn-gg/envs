package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Host is an agent host spwn can integrate with.
type Host string

// Supported hosts.
const (
	HostClaudeCode Host = "claude-code"
	HostHerdr      Host = "herdr"
	HostCursor     Host = "cursor"
)

// Options configures Install.
type Options struct {
	Host       Host
	ProjectDir string
	// DryRun prints the planned edits and writes nothing.
	DryRun bool
}

// Change describes one edit Install made or would make.
type Change struct {
	File    string `json:"file"`
	Summary string `json:"summary"`
}

// Files Install edits for Claude Code, relative to the project.
const (
	ClaudeSettingsFile = ".claude/settings.json"
	MCPConfigFile      = ".mcp.json"
)

// Install configures the host for the project and returns the changes. For Claude Code it registers spwn's hooks
// in .claude/settings.json and the spwn server in .mcp.json; a second run changes nothing. Herdr and Cursor arrive
// with R12 and R22.
func Install(ctx context.Context, opts Options) ([]Change, error) {
	if opts.ProjectDir == "" {
		return nil, errors.New("install: no project directory")
	}
	switch opts.Host {
	case "", HostClaudeCode:
	default:
		return nil, spwnerr.NotImplemented("install --host " + string(opts.Host))
	}
	var changes []Change
	edits := []struct {
		file    string
		summary string
		merge   func([]byte) ([]byte, bool, error)
	}{
		{ClaudeSettingsFile, "SessionStart runs `spwn up --no-wait --json`; SessionEnd runs `spwn unlock --json --detach`",
			MergeClaudeSettings},
		{MCPConfigFile, "mcpServers.spwn runs `spwn mcp`", MergeMCPConfig},
	}
	for _, ed := range edits {
		path := filepath.Join(opts.ProjectDir, ed.file)
		cur, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return changes, err
		}
		next, changed, err := ed.merge(cur)
		if err != nil {
			return changes, fmt.Errorf("%s: %w", path, err)
		}
		if !changed {
			continue
		}
		changes = append(changes, Change{File: path, Summary: ed.summary})
		if opts.DryRun {
			continue
		}
		if err := writeFile(path, next); err != nil {
			return changes, err
		}
	}
	return changes, nil
}

// MergeMCPConfig adds spwn's server to the contents of a .mcp.json, keeping every other server and key in order.
func MergeMCPConfig(existing []byte) ([]byte, bool, error) {
	root := &object{}
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := json.Unmarshal(existing, root); err != nil {
			return nil, false, fmt.Errorf("reading .mcp.json: %w", err)
		}
	}
	servers := &object{}
	if raw, ok := root.get("mcpServers"); ok {
		if err := json.Unmarshal(raw, servers); err != nil {
			return nil, false, fmt.Errorf("reading .mcp.json: mcpServers: %w", err)
		}
	}
	want, _ := json.Marshal(map[string]any{"command": "spwn", "args": []string{"mcp"}})
	if cur, ok := servers.get("spwn"); ok {
		var a, b any
		if json.Unmarshal(cur, &a) == nil && json.Unmarshal(want, &b) == nil && fmt.Sprint(a) == fmt.Sprint(b) {
			return existing, false, nil
		}
	}
	servers.set("spwn", want)
	sb, err := json.Marshal(servers)
	if err != nil {
		return nil, false, err
	}
	root.set("mcpServers", sb)
	return indent(root)
}

func writeFile(path string, b []byte) error {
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
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
