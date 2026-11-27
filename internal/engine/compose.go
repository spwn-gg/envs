package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spwn-gg/envs/internal/compose"
	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/registry"
)

func isCompose(svc *config.Service) bool {
	return svc != nil && svc.Driver == config.DriverCompose
}

// runsInContainer reports whether a service's process lives in a container spwn drives through the runtime.
func runsInContainer(svc *config.Service) bool {
	return isContainer(svc) || isCompose(svc)
}

func hasCompose(spec *config.Spec) bool {
	return spec != nil && spec.HasCompose()
}

// composeProjectName is the env's Compose project: "{{ name }}-{{ env.slug }}" (spec, top-level name), normalized as
// docker compose requires (PRD 010 FR-3).
func composeProjectName(spec *config.Spec, env *registry.Env) string {
	return compose.ProjectName(spec.Name + "-" + env.Slug)
}

// composeOverridePath is where the env's override lives: its state directory, so a shared-worktree child gets
// .spwn/forks/<slug>/compose.override.yml (FR-5).
func composeOverridePath(env *registry.Env) string {
	return filepath.Join(stateDirOf(env), compose.OverrideFile)
}

// composeContainerName is the name docker compose gives a service's first container.
func composeContainerName(spec *config.Spec, env *registry.Env, service string) string {
	return composeProjectName(spec, env) + "-" + service + "-1"
}

// composeState is what a session knows about its env's Compose project once prepareCompose ran.
type composeState struct {
	project  *compose.Project
	name     string
	override string
}

// composeSpecFor is the driver's view of the env's Compose project for one service.
func composeSpecFor(spec *config.Spec, env *registry.Env, project, override, service string) *drivers.ComposeSpec {
	return &drivers.ComposeSpec{Project: project, ProjectDir: spec.Root, Files: spec.ComposeFiles, Override: override,
		Profiles: append([]string(nil), env.Profiles...), Service: service}
}

// loadCompose loads the spec's Compose project for the caller (FR-1), every profile enabled so a service the env's
// selection includes can be described whatever Compose's gating says; spwn.toml has already been checked against it.
func loadCompose(ctx context.Context, spec *config.Spec, caller Caller, project string) (*compose.Project, error) {
	return compose.Load(ctx, compose.Options{Worktree: spec.Root, Files: spec.ComposeFiles, Env: caller.Environ, Project: project,
		Profiles: []string{"*"}})
}

// prepareCompose loads the Compose project, names it for this env and writes the override file, so every up, fork,
// reset and adoption of a Compose env starts from the current files (FR-1 to FR-5). It does nothing for specs
// without compose services.
func (s *Session) prepareCompose(ctx context.Context) error {
	if !hasCompose(s.spec) {
		return nil
	}
	name := composeProjectName(s.spec, s.env)
	p, err := loadCompose(ctx, s.spec, s.caller, name)
	if err != nil {
		return err
	}
	cs := &composeState{project: p, name: name, override: composeOverridePath(s.env)}
	s.mu.Lock()
	s.compose = cs
	s.mu.Unlock()

	in := compose.Input{EnvID: s.env.ID, Project: s.env.Project}
	for _, svcName := range s.spec.ServiceNames() {
		svc := s.spec.Services[svcName]
		if !isCompose(svc) {
			continue
		}
		cin, err := s.composeStarted(svc)
		if err != nil {
			return err
		}
		in.Services = append(in.Services, cin)
	}
	out, err := compose.Override(p, in)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(cs.override), 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(cs.override, out); err != nil {
		return fmt.Errorf("writing %s: %w", cs.override, err)
	}
	logf(s.log, "compose  project %s, override %s", name, relToWorktree(s.env, cs.override))
	return nil
}

func relToWorktree(env *registry.Env, path string) string {
	if rel, err := filepath.Rel(env.Worktree, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// composeStarted renders one Compose service's per-env settings from the consumer's point of view (PRD 006 FR-9):
// container ports, service aliases and mounts. A variable whose value carries a secret is listed by name only, and
// the value travels in the compose CLI's environment (FR-5).
func (s *Session) composeStarted(svc *config.Service) (compose.Started, error) {
	cin := compose.Started{Name: svc.Name, Ports: map[int]int{}}
	for cport, pname := range svc.PortMap {
		cin.Ports[cport] = s.env.Ports[pname]
	}
	for _, v := range s.spec.VolumesOf(svc.Name) {
		if v.Mount == "" {
			continue
		}
		cin.Mounts = append(cin.Mounts, compose.Bind{Source: s.env.Data[v.Name].Path, Target: v.Mount, ReadOnly: v.ReadOnly})
	}
	env, err := s.wc.insideEnviron(svc.Name, svc.Environment, svc.Secrets)
	if err != nil {
		return compose.Started{}, err
	}
	for _, kv := range env {
		if s.wc.carriesSecret(kv) {
			name, _, _ := strings.Cut(kv, "=")
			cin.PassEnv = append(cin.PassEnv, name)
			continue
		}
		cin.Env = append(cin.Env, kv)
	}
	return cin, nil
}

// composePassEnv returns the NAME=value pairs the compose CLI gets in its environment for svc: the secret-bearing
// variables the override lists by name.
func (s *Session) composePassEnv(svc *config.Service) ([]string, error) {
	env, err := s.wc.insideEnviron(svc.Name, svc.Environment, svc.Secrets)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, kv := range env {
		if s.wc.carriesSecret(kv) {
			out = append(out, kv)
		}
	}
	return out, nil
}

// carriesSecret reports whether a NAME=value pair's value contains a secret's value, so it must not be written to disk.
func (wc *worldContext) carriesSecret(kv string) bool {
	_, val, _ := strings.Cut(kv, "=")
	for _, sv := range wc.secrets {
		if sv != "" && strings.Contains(val, sv) {
			return true
		}
	}
	return false
}

// buildComposeService renders a compose service for the driver (FR-6).
func (s *Session) buildComposeService(svc *config.Service) (drivers.Service, error) {
	s.mu.Lock()
	cs := s.compose
	s.mu.Unlock()
	if cs == nil {
		return drivers.Service{}, errors.New("compose project not prepared")
	}
	pass, err := s.composePassEnv(svc)
	if err != nil {
		return drivers.Service{}, err
	}
	c := composeSpecFor(s.spec, s.env, cs.name, cs.override, svc.Name)
	c.PassEnv = pass
	return drivers.Service{
		Name: svc.Name, EnvID: s.env.ID, Env: s.caller.Environ, StopTimeout: svc.StopGracePeriod,
		Container: &drivers.ContainerSpec{Name: cs.name + "-" + svc.Name + "-1", Log: s.log,
			Labels: map[string]string{compose.LabelEnv: s.env.ID, compose.LabelService: svc.Name, compose.LabelProject: s.env.Project}},
		Compose: c,
	}, nil
}

// composeDown removes the env's Compose project: containers, networks and project-scoped volumes (FR-7). The
// override is passed when it still exists; otherwise compose works from the project's labels. Failures are warnings:
// the label sweep that follows is the backstop.
func (e *Engine) composeDown(ctx context.Context, spec *config.Spec, env *registry.Env, cliEnv []string, log io.Writer) {
	if !hasCompose(spec) {
		return
	}
	name := composeProjectName(spec, env)
	c := composeSpecFor(spec, env, name, composeOverridePath(env), "")
	timeout := 10 * time.Second
	for _, svc := range spec.Services {
		if isCompose(svc) && svc.StopGracePeriod > timeout {
			timeout = svc.StopGracePeriod
		}
	}
	logf(log, "compose  down %s", name)
	if err := e.compose.Down(ctx, cliEnv, c, timeout); err != nil {
		logf(log, "warning: %v; removing by label instead", err)
	}
}
