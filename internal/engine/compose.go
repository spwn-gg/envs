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
	"github.com/spwn-gg/envs/internal/template"
)

func isCompose(svc *config.Service) bool {
	return svc != nil && svc.Driver == config.DriverCompose
}

// runsInContainer reports whether a service's process lives in a container spwn drives through the runtime.
func runsInContainer(svc *config.Service) bool {
	return isContainer(svc) || isCompose(svc)
}

func hasCompose(spec *config.Spec) bool {
	for _, svc := range spec.Services {
		if isCompose(svc) {
			return true
		}
	}
	return false
}

// composeProjectName renders [compose].project for env and normalizes it as docker compose requires (PRD 010 FR-3).
func composeProjectName(spec *config.Spec, env *registry.Env) (string, error) {
	rendered, err := template.Render(spec.Compose.Project, map[string]string{
		"name": spec.Name, "env.slug": env.Slug, "env.id": env.ID, "env.parent": env.Parent,
	})
	if err != nil {
		return "", fmt.Errorf("compose.project: %w", err)
	}
	return compose.ProjectName(rendered), nil
}

// composeOverridePath is where the env's override lives: its state directory, so a shared-worktree child gets
// .spwn/forks/<slug>/compose.override.yml (FR-5).
func composeOverridePath(env *registry.Env) string {
	return filepath.Join(stateDirOf(env), compose.OverrideFile)
}

// composeFiles resolves [compose].files against the worktree.
func composeFiles(spec *config.Spec) []string {
	out := make([]string, 0, len(spec.Compose.Files))
	for _, f := range spec.Compose.Files {
		if filepath.IsAbs(f) {
			out = append(out, filepath.Clean(f))
		} else {
			out = append(out, filepath.Join(spec.Root, filepath.FromSlash(f)))
		}
	}
	if len(out) == 0 {
		out = append(out, filepath.Join(spec.Root, "docker-compose.yml"))
	}
	return out
}

// composeState is what a session knows about its env's Compose project once prepareCompose ran.
type composeState struct {
	project  *compose.Project
	name     string
	override string
	// extra are the Compose services started only because include = "all": infra stage, no readiness (FR-4).
	extra map[string]*config.Service
}

// loadCompose loads and validates the spec's Compose project for the caller (FR-1, FR-2). A validation problem is
// reported at its spwn.toml key.
func loadCompose(ctx context.Context, spec *config.Spec, caller Caller, project string) (*compose.Project, error) {
	p, err := compose.Load(ctx, compose.Options{Worktree: spec.Root, Files: spec.Compose.Files, Env: caller.Environ, Project: project})
	if err != nil {
		return nil, err
	}
	if probs := compose.Validate(p, spec); len(probs) > 0 {
		msgs := make([]string, len(probs))
		for i, pr := range probs {
			pos := spec.Position(pr.Key)
			msgs[i] = fmt.Sprintf("%s:%d: %s: %s", pos.File, pos.Line, pr.Key, pr.Message)
		}
		return nil, errors.New(strings.Join(msgs, "\n"))
	}
	return p, nil
}

// prepareCompose loads the Compose project, names it for this env and writes the override file, so every up, fork,
// reset and adoption of a Compose env starts from the current files (FR-1 to FR-5). It does nothing for specs
// without compose services.
func (s *Session) prepareCompose(ctx context.Context) error {
	if !hasCompose(s.spec) {
		return nil
	}
	name, err := composeProjectName(s.spec, s.env)
	if err != nil {
		return err
	}
	p, err := loadCompose(ctx, s.spec, s.caller, name)
	if err != nil {
		return err
	}
	cs := &composeState{project: p, name: name, override: composeOverridePath(s.env), extra: map[string]*config.Service{}}
	named := map[string]bool{}
	for _, svc := range s.spec.Services {
		if isCompose(svc) {
			named[svc.ComposeService] = true
		}
	}
	if s.spec.Compose.Include == "all" {
		for _, n := range p.ServiceNames() {
			if named[n] {
				continue
			}
			if _, clash := s.spec.Services[n]; clash {
				return fmt.Errorf("compose.include = \"all\": Compose service %q is not named in spwn.toml but a spwn service of that name exists; name it with compose = %q", n, n)
			}
			cs.extra[n] = &config.Service{Name: n, Driver: config.DriverCompose, ComposeService: n, Stage: config.StageInfra,
				Restart: config.RestartOnFailure, StopTimeout: 10 * time.Second, Env: map[string]string{}}
		}
	}
	s.mu.Lock()
	s.compose = cs
	s.mu.Unlock()

	in := compose.Input{EnvID: s.env.ID, Project: s.env.Project}
	for _, name := range s.spec.ServiceNames() {
		svc := s.spec.Services[name]
		if !isCompose(svc) {
			continue
		}
		cin, err := s.composeServiceInput(svc)
		if err != nil {
			return err
		}
		in.Services = append(in.Services, cin)
	}
	for _, name := range sortedKeys(cs.extra) {
		cin, err := s.composeServiceInput(cs.extra[name])
		if err != nil {
			return err
		}
		in.Services = append(in.Services, cin)
	}
	out, dropped, err := compose.Override(p, in)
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
	for _, d := range dropped {
		logf(s.log, "compose  %s", d)
	}
	return nil
}

func relToWorktree(env *registry.Env, path string) string {
	if rel, err := filepath.Rel(env.Worktree, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// composeServiceInput renders one Compose service's per-env settings from the consumer's point of view (PRD 006
// FR-9): container ports, service aliases and mounts. A variable whose value carries a secret is listed by name
// only, and the value travels in the compose CLI's environment (FR-5).
func (s *Session) composeServiceInput(svc *config.Service) (compose.Service, error) {
	cin := compose.Service{Compose: svc.ComposeService, Name: svc.Name, Ports: map[int]int{}}
	for cport, pname := range svc.PortMap {
		cin.Ports[cport] = s.env.Ports[pname]
	}
	for _, name := range sortedKeys(s.spec.Data) {
		d := s.spec.Data[name]
		if d.Mount == "" || (d.Service != svc.Name && svc.Data != name) {
			continue
		}
		cin.Mounts = append(cin.Mounts, compose.Mount{Source: s.env.Data[name].Path, Target: d.Mount})
	}
	env, err := s.wc.insideEnviron(svc.Env, svc.Secrets)
	if err != nil {
		return compose.Service{}, err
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
	env, err := s.wc.insideEnviron(svc.Env, svc.Secrets)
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
	return drivers.Service{
		Name: svc.Name, EnvID: s.env.ID, Env: s.caller.Environ, StopTimeout: svc.StopTimeout,
		Container: &drivers.ContainerSpec{Name: cs.name + "-" + svc.ComposeService + "-1", Log: s.log,
			Labels: map[string]string{compose.LabelEnv: s.env.ID, compose.LabelService: svc.Name, compose.LabelProject: s.env.Project}},
		Compose: &drivers.ComposeSpec{Project: cs.name, ProjectDir: s.spec.Root, Files: cs.project.Files, Override: cs.override,
			Service: svc.ComposeService, PassEnv: pass},
	}, nil
}

// service returns the spec's service by name, or one started because include = "all".
func (s *Session) service(name string) *config.Service {
	if svc, ok := s.spec.Services[name]; ok {
		return svc
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.compose != nil {
		return s.compose.extra[name]
	}
	return nil
}

// composeDown removes the env's Compose project: containers, networks and project-scoped volumes (FR-7). The
// override is passed when it still exists; otherwise compose works from the project's labels. Failures are warnings:
// the label sweep that follows is the backstop.
func (e *Engine) composeDown(ctx context.Context, spec *config.Spec, env *registry.Env, cliEnv []string, log io.Writer) {
	if spec == nil || !hasCompose(spec) {
		return
	}
	name, err := composeProjectName(spec, env)
	if err != nil {
		logf(log, "warning: %v", err)
		return
	}
	c := &drivers.ComposeSpec{Project: name, ProjectDir: spec.Root, Files: composeFiles(spec), Override: composeOverridePath(env)}
	timeout := 10 * time.Second
	for _, svc := range spec.Services {
		if isCompose(svc) && svc.StopTimeout > timeout {
			timeout = svc.StopTimeout
		}
	}
	logf(log, "compose  down %s", name)
	if err := e.compose.Down(ctx, cliEnv, c, timeout); err != nil {
		logf(log, "warning: %v; removing by label instead", err)
	}
}
