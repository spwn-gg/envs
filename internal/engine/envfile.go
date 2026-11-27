package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spwn-gg/envs/internal/agentctx"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/registry"
)

// The env file (PRD 016): written at ready next to AGENT.md, removed on down.

// envFilePath is where the env's env file goes (FR-2): [env_file].path under the worktree, or a shared-worktree
// child's own state directory, since two envs cannot own one file.
func envFilePath(spec *config.Spec, env *registry.Env) string {
	if env.ForkMode == "shared" {
		return filepath.Join(stateDirOf(env), "env")
	}
	p := ".spwn/env"
	if spec != nil && spec.EnvFile.Path != "" {
		p = spec.EnvFile.Path
	}
	return filepath.Join(env.Worktree, p)
}

// envFileRecordedPath is the file an env wrote, from its record, or where it would have gone for a record from
// before the file existed.
func envFileRecordedPath(spec *config.Spec, env *registry.Env) string {
	if env.EnvFile != "" {
		return env.EnvFile
	}
	return envFilePath(spec, env)
}

// envFileDisplayPath names the env file the way status and AGENT.md show it: relative to the worktree when inside
// it, absolute otherwise.
func envFileDisplayPath(env *registry.Env) string {
	if rel, err := filepath.Rel(env.Worktree, env.EnvFile); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return rel
	}
	return env.EnvFile
}

// envFileVars is the file's content (FR-3): the variables a host process receives from spwn, in order (ids, ports,
// preview URLs), then [env_file].environment and the secrets it lists. A later entry replaces an earlier one with the same key, in
// place, so `environment` can override an automatic variable.
func (s *Session) envFileVars(env *registry.Env) ([]agentctx.EnvVar, error) {
	var out []agentctx.EnvVar
	add := func(k, v string) {
		for i := range out {
			if out[i].Key == k {
				out[i].Value = v
				return
			}
		}
		out = append(out, agentctx.EnvVar{Key: k, Value: v})
	}
	add("SPWN_ENV_ID", env.ID)
	add("SPWN_ENV_SLUG", env.Slug)
	add("SPWN_PARENT_ID", env.Parent)
	add("SPWN_WORKTREE", env.Worktree)
	for _, p := range s.spec.Ports {
		port := strconv.Itoa(env.Ports[p.Name])
		add("SPWN_PORT_"+envName(p.Name), port)
		add(p.Env, port)
	}
	for _, kv := range s.e.urlEnv(s.spec, env) {
		k, v, _ := strings.Cut(kv, "=")
		add(k, v)
	}
	extra, err := s.wc.envFileVars(s.wc.secretVars)
	if err != nil {
		return nil, err
	}
	for _, kv := range extra {
		k, v, _ := strings.Cut(kv, "=")
		add(k, v)
	}
	return out, nil
}

// writeEnvFile writes the env file at ready (FR-1) and records where. With secrets listed the path must be ignored
// by git (FR-4) and the file is 0600 (FR-8).
func (s *Session) writeEnvFile(ctx context.Context) error {
	s.mu.Lock()
	env := cloneEnv(s.env)
	s.mu.Unlock()
	path := envFilePath(s.spec, env)
	vars, err := s.envFileVars(env)
	if err != nil {
		return err
	}
	format := s.spec.EnvFile.Format
	if format == "" {
		format = "dotenv"
	}
	mode := os.FileMode(0o644)
	if len(s.spec.EnvFile.Secrets) > 0 {
		mode = 0o600
		if err := gitIgnores(ctx, env.Worktree, path); err != nil {
			return err
		}
	}
	content, err := agentctx.RenderEnvFile(env.ID, format, vars)
	if err != nil {
		return err
	}
	if err := agentctx.WriteEnvFile(path, content, mode); err != nil {
		return err
	}
	s.mu.Lock()
	s.env.EnvFile, s.env.EnvFileFormat = path, format
	s.mu.Unlock()
	return nil
}

// gitIgnores fails unless git ignores path in worktree: an env file that holds secrets must never be committed
// (FR-4). git is a declared host dependency (design §0), so its absence is an error, not a pass.
func gitIgnores(ctx context.Context, worktree, path string) error {
	rel, err := filepath.Rel(worktree, path)
	if err != nil {
		rel = path
	}
	cmd := exec.CommandContext(ctx, "git", "check-ignore", "-q", "--", rel)
	cmd.Dir = worktree
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return fmt.Errorf("[env_file] lists secrets but git does not ignore %s: add it to .gitignore, or drop [env_file] secrets", rel)
	default:
		return fmt.Errorf("checking that git ignores %s (an env file with secrets must not be committed): %v %s",
			rel, err, strings.TrimSpace(stderr.String()))
	}
}
