package engine

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/registry"
)

// ErrLimit marks an up or fork refused by [limits].max_envs or [agent].max_forks.
var ErrLimit = errors.New("limit reached")

// limitError carries the "limit" error code over the daemon's wire protocol.
type limitError struct{ msg string }

func (e *limitError) Error() string        { return e.msg }
func (e *limitError) Is(target error) bool { return target == ErrLimit }

// Code is the error code jobs report (job.ErrorOf).
func (e *limitError) Code() string { return "limit" }

// liveState reports whether an env in state s holds running resources: anything but stopped, failed or being
// destroyed. Stopped envs keep only their data, which the limits do not count.
func liveState(s registry.State) bool {
	switch s {
	case registry.StateStopped, registry.StateFailed, registry.StateDestroying:
		return false
	}
	return true
}

func isBuildEnv(env *registry.Env) bool { return strings.HasPrefix(env.Label, "build ") }

// checkMaxEnvs refuses a new live env of spec's project past [limits].max_envs (spec "[limits]"). self is the env
// being brought up, which never counts against itself. Golden build envs do not count: they are short-lived and
// spwn's own. Callers hold the registry lock, so two ups cannot both take the last slot.
func checkMaxEnvs(spec *config.Spec, all []*registry.Env, self string) error {
	max := spec.Limits.MaxEnvs
	if max <= 0 {
		return nil
	}
	var live []string
	for _, x := range all {
		if x.ID == self || x.Project != spec.Name || isBuildEnv(x) || !liveState(x.State) {
			continue
		}
		live = append(live, x.Slug)
	}
	if len(live) < max {
		return nil
	}
	sort.Strings(live)
	return &limitError{fmt.Sprintf("%s already has %d live envs (%s) and [limits].max_envs is %d; "+
		"`spwn down --env <slug>` one of them or raise the limit", spec.Name, len(live), strings.Join(live, ", "), max)}
}

// checkMaxForks refuses a fork of parent when parent or any of its ancestors already has [agent].max_forks live
// descendants, so a fork of a fork cannot get around a limit set to stop runaway fan-out (spec "[agent]").
func checkMaxForks(spec *config.Spec, all []*registry.Env, parent *registry.Env) error {
	max := spec.Agent.MaxForks
	byID := map[string]*registry.Env{}
	children := map[string][]*registry.Env{}
	for _, x := range all {
		byID[x.ID] = x
		if x.Parent != "" {
			children[x.Parent] = append(children[x.Parent], x)
		}
	}
	var liveUnder func(id string) []string
	liveUnder = func(id string) []string {
		var out []string
		for _, c := range children[id] {
			if liveState(c.State) {
				out = append(out, c.Slug)
			}
			out = append(out, liveUnder(c.ID)...)
		}
		return out
	}
	seen := map[string]bool{}
	for anc := parent; anc != nil && !seen[anc.ID]; anc = byID[anc.Parent] {
		seen[anc.ID] = true
		if d := liveUnder(anc.ID); len(d) >= max {
			sort.Strings(d)
			if max == 0 {
				return &limitError{"forks are disabled: [agent].max_forks is 0"}
			}
			return &limitError{fmt.Sprintf("env %s already has %d live forks (%s) and [agent].max_forks is %d; "+
				"`spwn down --env <slug>` one of them or raise the limit", anc.Slug, len(d), strings.Join(d, ", "), max)}
		}
	}
	return nil
}
