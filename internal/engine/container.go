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
	env, err := s.wc.insideEnviron(svc.Env, svc.Secrets)
	if err != nil {
		return drivers.Service{}, err
	}
	c.Env = env
	for _, cport := range sortedInts(svc.PortMap) {
		c.Publish = append(c.Publish, drivers.PortPublish{Host: s.env.Ports[svc.PortMap[cport]], Container: cport})
	}
	for _, name := range sortedKeys(s.spec.Data) {
		d := s.spec.Data[name]
		if d.Mount == "" || (d.Service != svc.Name && svc.Data != name) {
			continue
		}
		c.Mounts = append(c.Mounts, drivers.Mount{Source: s.env.Data[name].Path, Target: d.Mount})
	}
	return drivers.Service{Name: svc.Name, EnvID: s.env.ID, Env: s.caller.Environ, StopTimeout: svc.StopTimeout, Container: c}, nil
}

// containerReadyChecks are a container service's readiness checks: tcp and http dial the published host port; cmd
// and log run inside the container (PRD 006 FR-10).
func (s *Session) containerReadyChecks(svc *config.Service, ds drivers.Service) ([]probe.Check, error) {
	r := svc.Ready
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
				return nil, fmt.Errorf("ready.http %q: service %s publishes no http port", r.HTTP, svc.Name)
			}
			if !strings.HasPrefix(target, "/") {
				target = "/" + target
			}
			target = fmt.Sprintf("http://127.0.0.1:%d%s", port, target)
		} else {
			var err error
			if target, err = s.wc.render(target, false); err != nil {
				return nil, fmt.Errorf("ready.http: %w", err)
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
			return nil, fmt.Errorf("ready.cmd: %w", err)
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
			return nil, fmt.Errorf("ready.log: %w", err)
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
		if svc, ok := spec.Services[name]; ok && svc.StopTimeout > 0 {
			ds.StopTimeout = svc.StopTimeout
		}
	}
	return ds
}

// inHookExec runs a hook inside a service's container (PRD 006 FR-11).
func (e *Engine) inHookExec(wc *worldContext, h config.Hook, caller Caller) (func(ctx context.Context, out io.Writer) (int, error), error) {
	rec, ok := wc.env.Services[h.In]
	if !ok || rec.ContainerID == "" {
		return nil, fmt.Errorf("hook %q runs in %s, which is not running", h.Name, h.In)
	}
	run, err := wc.renderInside(h.Run, h.Secrets)
	if err != nil {
		return nil, fmt.Errorf("hook %q run: %w", h.Name, err)
	}
	env, err := wc.insideEnviron(h.Env, h.Secrets)
	if err != nil {
		return nil, fmt.Errorf("hook %q: %w", h.Name, err)
	}
	ds := recordedContainer(wc.env, h.In, rec, caller.Environ, wc.spec)
	return func(ctx context.Context, out io.Writer) (int, error) {
		return e.containers.Exec(ctx, ds, drivers.ExecRequest{Argv: []string{"sh", "-c", run},
			Env: append(env, "SPWN_PHASE="+string(h.Point)), Stdout: out, Stderr: out})
	}, nil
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
