package engine

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spwn-gg/envs/internal/agentctx"
	"github.com/spwn-gg/envs/internal/config"
)

// writeAgentContext writes AGENT.md at ready, so a resumed env refreshes it too (R10; PRD 013 FR-2, FR-14). A
// shared-worktree child writes its own next to its state and leaves include_in to the primary env.
func (s *Session) writeAgentContext(ctx context.Context) error {
	s.mu.Lock()
	env := cloneEnv(s.env)
	s.mu.Unlock()
	in := agentctx.Input{Dir: stateDirOf(env), Worktree: env.Worktree, EnvID: env.ID, Slug: env.Slug, Project: env.Project,
		Ports: env.Ports, URLs: urls(s.spec, env, s.e), DataURLs: map[string]string{}, Tools: agentTools(s.spec),
		Notes: s.spec.Agent.Notes, LockActive: s.spec.Limits.Active}
	if env.Parent != "" {
		if p, err := s.e.deps.Store.Get(ctx, env.Parent); err == nil {
			in.Parent = p.Slug
		}
	}
	for k, v := range s.wc.vars {
		if strings.HasPrefix(k, "data.") && strings.HasSuffix(k, ".url") {
			in.DataURLs[strings.TrimSuffix(strings.TrimPrefix(k, "data."), ".url")] = v
		}
	}
	if env.ForkMode != "shared" {
		in.Path = s.spec.Agent.ContextFile
		if in.Path == "" {
			in.Path = filepath.Join(stateDirName, "AGENT.md")
		}
		if !filepath.IsAbs(in.Path) {
			in.Path = filepath.Join(env.Worktree, in.Path)
		}
		in.IncludeIn = s.spec.Agent.IncludeIn
	}
	return agentctx.Write(ctx, in)
}

// agentTools are the MCP tools [agent].tools exposes: env_destroy only on request, the lock tools only with
// [limits].active >= 1.
func agentTools(spec *config.Spec) []string {
	var out []string
	for _, t := range spec.Agent.Tools {
		if t == "env_destroy" || ((t == "env_lock" || t == "env_unlock") && spec.Limits.Active < 1) {
			continue
		}
		out = append(out, t)
	}
	return slices.Clip(out)
}
