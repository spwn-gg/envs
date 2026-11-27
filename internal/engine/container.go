package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/hooks"
	"github.com/spwn-gg/envs/internal/probe"
	"github.com/spwn-gg/envs/internal/registry"
)

// svcDriver is what the engine needs from a service driver; process.Driver, container.Driver and compose.Driver
// implement it.
type svcDriver interface {
	Start(ctx context.Context, svc drivers.Service) (drivers.Status, error)
	Stop(ctx context.Context, svc drivers.Service) error
	Wait(ctx context.Context, svc drivers.Service) (int, error)
}

func (e *Engine) driverFor(ds drivers.Service) svcDriver {
	switch {
	case ds.Compose != nil:
		return e.compose
	case ds.Container != nil:
		return e.containers
	}
	return e.deps.Process
}

func isContainer(svc *config.Service) bool {
	return svc != nil && svc.Driver == config.DriverContainer
}

// hasContainers reports whether any service runs in a container spwn drives: image or compose services.
func hasContainers(spec *config.Spec) bool {
	for _, svc := range spec.Services {
		if runsInContainer(svc) {
			return true
		}
	}
	return false
}

// envHasContainers reports whether the env ran containers, by its records or its spec.
func envHasContainers(env *registry.Env, spec *config.Spec) bool {
	for _, rec := range env.Services {
		if rec.ContainerID != "" {
			return true
		}
	}
	return spec != nil && hasContainers(spec)
}

// networkName is the env's container network (PRD 006 FR-1).
func networkName(env *registry.Env) string { return "spwn-" + env.Slug }

// containerName is a service's container name (PRD 006 FR-1).
func containerName(env *registry.Env, service string) string {
	return "spwn-" + env.Project + "-" + env.Slug + "-" + service
}

// buildContainerService renders a container service: templates from inside the container, publishes on
// 127.0.0.1, data entries as bind mounts, and the container's environment kept off argv (PRD 006 FR-1 to FR-6).
func (s *Session) buildContainerService(svc *config.Service) (drivers.Service, error) {
	c := &drivers.ContainerSpec{
		Name: containerName(s.env, svc.Name), Network: networkName(s.env), Alias: svc.Name, Image: svc.Image,
		Volumes: svc.Volumes, CPUs: svc.CPUs, Memory: svc.Memory, Log: s.log,
		Labels: map[string]string{container.LabelEnv: s.env.ID, container.LabelService: svc.Name, container.LabelProject: s.env.Project},
	}
	if svc.Command != "" {
		cmd, err := s.wc.renderInside(svc.Command, svc.Secrets)
		if err != nil {
			return drivers.Service{}, fmt.Errorf("command: %w", err)
		}
		if c.Command, err = container.SplitCommand(cmd); err != nil {
			return drivers.Service{}, fmt.Errorf("command: %w", err)
		}
	}
	env, err := s.wc.insideEnviron(svc.Name, svc.Environment, svc.Secrets)
	if err != nil {
		return drivers.Service{}, err
	}
	c.Env = env
	for _, cport := range sortedInts(svc.PortMap) {
		c.Publish = append(c.Publish, drivers.PortPublish{Host: s.env.Ports[svc.PortMap[cport]], Container: cport})
	}
	for _, v := range s.spec.VolumesOf(svc.Name) {
		if v.Mount == "" {
			continue
		}
		c.Mounts = append(c.Mounts, drivers.Mount{Source: s.env.Data[v.Name].Path, Target: v.Mount, ReadOnly: v.ReadOnly})
	}
	return drivers.Service{Name: svc.Name, EnvID: s.env.ID, Env: s.caller.Environ, StopTimeout: svc.StopGracePeriod, Container: c}, nil
}

// containerReadyChecks are a container service's readiness checks: tcp and http dial the published host port; cmd
// and log run inside the container (PRD 006 FR-10).
func (s *Session) containerReadyChecks(svc *config.Service, ds drivers.Service) ([]probe.Check, error) {
	r := svc.Healthcheck
	base := probe.Check{Interval: r.Interval, Timeout: r.Timeout}
	var out []probe.Check
	if r.HTTP != "" {
		target := r.HTTP
		if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
			port := 0
			for _, cport := range sortedInts(svc.PortMap) {
				if p, ok := s.spec.Port(svc.PortMap[cport]); ok && p.Protocol == config.ProtocolHTTP {
					port = s.env.Ports[p.Name]
					break
				}
			}
			if port == 0 {
				return nil, fmt.Errorf("healthcheck.http %q: service %s publishes no http port", r.HTTP, svc.Name)
			}
			if !strings.HasPrefix(target, "/") {
				target = "/" + target
			}
			target = fmt.Sprintf("http://127.0.0.1:%d%s", port, target)
		} else {
			var err error
			if target, err = s.wc.render(target, nil); err != nil {
				return nil, fmt.Errorf("healthcheck.http: %w", err)
			}
		}
		c := base
		c.Kind, c.Target = probe.KindHTTP, target
		out = append(out, c)
	}
	if r.TCP != "" {
		c := base
		c.Kind, c.Target = probe.KindTCP, fmt.Sprintf("127.0.0.1:%d", s.env.Ports[r.TCP])
		out = append(out, c)
	}
	if r.Cmd != "" {
		cmd, err := s.wc.renderInside(r.Cmd, svc.Secrets)
		if err != nil {
			return nil, fmt.Errorf("healthcheck.cmd: %w", err)
		}
		c := base
		c.Kind, c.Target = probe.KindCmd, cmd
		c.Func = func(ctx context.Context) error {
			code, err := s.e.containers.Exec(ctx, ds, drivers.ExecRequest{Argv: []string{"sh", "-c", cmd}})
			if err != nil {
				return err
			}
			if code != 0 {
				return fmt.Errorf("exit status %d", code)
			}
			return nil
		}
		out = append(out, c)
	}
	if r.Log != "" {
		re, err := regexp.Compile(r.Log)
		if err != nil {
			return nil, fmt.Errorf("healthcheck.log: %w", err)
		}
		c := base
		c.Kind, c.Target = probe.KindLog, r.Log
		c.Func = func(ctx context.Context) error {
			var b bytes.Buffer
			if err := s.e.containers.Logs(ctx, ds, -1, false, &b); err != nil {
				return err
			}
			if !re.Match(b.Bytes()) {
				return errors.New("no matching line yet")
			}
			return nil
		}
		out = append(out, c)
	}
	return out, nil
}

// containerTail returns the last n lines of a container's output, for failure messages.
func (e *Engine) containerTail(ds drivers.Service, n int) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var b bytes.Buffer
	if err := e.containers.Logs(ctx, ds, n, false, &b); err != nil {
		return nil
	}
	s := strings.TrimRight(b.String(), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// recordedContainer is a driver service for a container the registry recorded, for stops, pauses and checks from
// a process that did not start it.
func recordedContainer(env *registry.Env, name string, rec registry.ServiceRecord, cliEnv []string, spec *config.Spec) drivers.Service {
	ds := drivers.Service{Name: name, EnvID: env.ID, Env: cliEnv, StopTimeout: 10 * time.Second,
		Container: &drivers.ContainerSpec{ID: rec.ContainerID, Name: containerName(env, name)}}
	if spec != nil {
		if svc, ok := spec.Services[name]; ok {
			if svc.StopGracePeriod > 0 {
				ds.StopTimeout = svc.StopGracePeriod
			}
			if isCompose(svc) {
				ds.Container.Name = composeContainerName(spec, env, name)
			}
		}
	}
	return ds
}

// Pseudo hook points for a service's lifecycle hooks: post_start hashes live with the data (hashDir), pre_stop
// hashes in the state directory.
const (
	postStartPoint config.HookPoint = "post_start"
	preStopPoint   config.HookPoint = "pre_stop"
)

// serviceHooks renders a service's post_start or pre_stop entries into hooks that exec inside its container
// (PRD 014 FR-15): templates and environment are the container's view, SPWN_PHASE names the kind.
func (e *Engine) serviceHooks(wc *worldContext, svc *config.Service, kind config.ServiceHookKind, caller Caller) ([]hooks.Hook, error) {
	list := svc.PostStart
	if kind == config.PreStop {
		list = svc.PreStop
	}
	if len(list) == 0 {
		return nil, nil
	}
	rec, ok := wc.env.Services[svc.Name]
	if !ok || rec.ContainerID == "" {
		return nil, fmt.Errorf("%s of %s: the service has no running container", kind, svc.Name)
	}
	ds := recordedContainer(wc.env, svc.Name, rec, caller.Environ, wc.spec)
	var out []hooks.Hook
	for _, h := range list {
		cmd, err := wc.renderInside(h.Command, h.Secrets)
		if err != nil {
			return nil, fmt.Errorf("%s %q of %s: command: %w", kind, h.Name, svc.Name, err)
		}
		env, err := wc.insideEnviron(svc.Name, h.Environment, h.Secrets)
		if err != nil {
			return nil, fmt.Errorf("%s %q of %s: %w", kind, h.Name, svc.Name, err)
		}
		env = append(env, "SPWN_PHASE="+string(kind))
		out = append(out, hooks.Hook{
			Name: svc.Name + "/" + h.Name, Run: cmd, HashKey: h.Command, Inputs: h.Inputs, Timeout: h.Timeout,
			OnFail: hooks.OnFail(h.OnFail), Secrets: len(h.Secrets) > 0,
			Exec: func(ctx context.Context, out io.Writer) (int, error) {
				return e.containers.Exec(ctx, ds, drivers.ExecRequest{Argv: []string{"sh", "-c", cmd}, Env: env, Stdout: out, Stderr: out})
			},
		})
	}
	return out, nil
}

// runServiceHooks runs a service's post_start (after its health check) or pre_stop (before it stops) entries.
func (s *Session) runServiceHooks(ctx context.Context, svc *config.Service, kind config.ServiceHookKind) error {
	// Services start concurrently and each start writes its own record into the shared env, so reading this
	// service's record takes the session lock like every other access to s.env does.
	s.mu.Lock()
	list, err := s.e.serviceHooks(s.wc, svc, kind, s.caller)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return nil
	}
	return s.e.execHooks(ctx, s.spec, s.wc, config.HookPoint(kind), list, s.log)
}

// checkpointInContainer runs CHECKPOINT with the container's own psql (PRD 006 FR-12).
func (e *Engine) checkpointInContainer(ctx context.Context, ds drivers.Service, user string) error {
	if user == "" {
		user = "postgres"
	}
	var out bytes.Buffer
	code, err := e.containers.Exec(ctx, ds, drivers.ExecRequest{Argv: []string{"psql", "-U", user, "-X", "-q", "-c", "CHECKPOINT"},
		Stdout: &out, Stderr: &out})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("psql CHECKPOINT exited %d: %s", code, strings.TrimSpace(out.String()))
	}
	return nil
}

// containerState reports whether a recorded container is running and whether it is paused; errors read as gone.
func (e *Engine) containerState(ctx context.Context, cliEnv []string, id string) (running, paused bool) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	running, paused, err := e.containers.State(cctx, cliEnv, id)
	if err != nil {
		return false, false
	}
	return running, paused
}

func sortedInts(m map[int]string) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
