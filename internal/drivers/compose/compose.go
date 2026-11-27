package compose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/drivers/container"
)

// Driver runs compose services: `docker compose` starts and removes them as one project per env, and once a
// service's container exists everything else (stop, pause, exec, wait, logs, state) is the container driver's
// (PRD 010 FR-6 to FR-10).
type Driver struct {
	rt         drivers.Runtime
	containers *container.Driver
}

// New returns a compose Driver over rt, sharing the container driver's machinery.
func New(rt drivers.Runtime) *Driver {
	return &Driver{rt: rt, containers: container.New(rt)}
}

// Containers returns the container driver this driver delegates to.
func (d *Driver) Containers() *container.Driver { return d.containers }

func spec(svc drivers.Service) (*drivers.ComposeSpec, error) {
	if svc.Compose == nil {
		return nil, fmt.Errorf("service %s is not a compose service", svc.Name)
	}
	if svc.Container == nil {
		return nil, fmt.Errorf("service %s has no container spec", svc.Name)
	}
	return svc.Compose, nil
}

// cliEnv is the compose CLI's environment: the caller's, plus the pass-through variables the override names.
func cliEnv(svc drivers.Service, c *drivers.ComposeSpec) []string {
	if len(c.PassEnv) == 0 {
		return svc.Env
	}
	return append(append([]string(nil), svc.Env...), c.PassEnv...)
}

// Args returns the docker compose invocation prefix for c: project name, project directory, the selected profiles
// and the files in order, the override last. A file that does not exist is left out, so `down` still works after
// the state directory is gone.
func Args(c *drivers.ComposeSpec) []string {
	args := []string{"compose", "-p", c.Project}
	if c.ProjectDir != "" {
		args = append(args, "--project-directory", c.ProjectDir)
	}
	for _, p := range c.Profiles {
		args = append(args, "--profile", p)
	}
	for _, f := range append(append([]string(nil), c.Files...), c.Override) {
		if f == "" {
			continue
		}
		if _, err := os.Stat(f); err != nil {
			continue
		}
		args = append(args, "-f", f)
	}
	return args
}

// Available reports whether Docker Compose v2 answers through the container CLI (NFR-3).
func (d *Driver) Available(ctx context.Context, env []string) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := d.rt.Run(cctx, drivers.Call{Args: []string{"compose", "version", "--short"}, Env: env})
	if err != nil {
		return fmt.Errorf("docker compose is not available (compose services need Docker Compose v2, part of Docker Desktop "+
			"and the docker-compose-plugin package): %w", err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return errors.New("docker compose is not available: `docker compose version` printed nothing")
	}
	return nil
}

// Start brings the service up with `docker compose up -d --no-deps` and returns its container's id (FR-6). Compose
// recreates a container whose configuration changed and reuses one that is up to date; spwn's own stop removes
// the container, so a restart creates it afresh.
func (d *Driver) Start(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	c, err := spec(svc)
	if err != nil {
		return drivers.Status{}, err
	}
	env := cliEnv(svc, c)
	args := append(Args(c), "up", "--detach", "--no-deps", c.Service)
	call := drivers.Call{Args: args, Env: env}
	if svc.Container.Log != nil {
		// Compose prints pulls, builds and container creation on stderr as it goes.
		call.Stderr = svc.Container.Log
	}
	if _, err := d.rt.Run(ctx, call); err != nil {
		return drivers.Status{}, fmt.Errorf("starting compose service %s: %w", c.Service, err)
	}
	id, err := d.containerID(ctx, env, c)
	if err != nil {
		return drivers.Status{}, err
	}
	return drivers.Status{State: drivers.ServiceRunning, ContainerID: id}, nil
}

// containerID finds the service's container by Compose's own labels.
func (d *Driver) containerID(ctx context.Context, env []string, c *drivers.ComposeSpec) (string, error) {
	out, err := d.rt.Run(ctx, drivers.Call{Args: []string{"ps", "--all", "--quiet",
		"--filter", "label=com.docker.compose.project=" + c.Project,
		"--filter", "label=com.docker.compose.service=" + c.Service}, Env: env})
	if err != nil {
		return "", fmt.Errorf("finding the container of compose service %s: %w", c.Service, err)
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return "", fmt.Errorf("compose service %s started but no container of project %s carries its labels", c.Service, c.Project)
	}
	return ids[0], nil
}

// Stop stops the service's container within its stop timeout and removes it, as the container driver does; its
// data stays in the bind mounts and the next up recreates it (FR-7).
func (d *Driver) Stop(ctx context.Context, svc drivers.Service) error {
	if _, err := spec(svc); err != nil {
		return err
	}
	return d.containers.Stop(ctx, svc)
}

// Pause freezes the service's container.
func (d *Driver) Pause(ctx context.Context, svc drivers.Service) error {
	return d.containers.Pause(ctx, svc)
}

// Resume thaws it.
func (d *Driver) Resume(ctx context.Context, svc drivers.Service) error {
	return d.containers.Resume(ctx, svc)
}

// Status reports the container's state.
func (d *Driver) Status(ctx context.Context, svc drivers.Service) (drivers.Status, error) {
	return d.containers.Status(ctx, svc)
}

// Exec runs argv inside the service's container (health checks, post_start and pre_stop entries, checkpoints).
func (d *Driver) Exec(ctx context.Context, svc drivers.Service, req drivers.ExecRequest) (int, error) {
	return d.containers.Exec(ctx, svc, req)
}

// Wait blocks until the container exits and returns its exit code.
func (d *Driver) Wait(ctx context.Context, svc drivers.Service) (int, error) {
	return d.containers.Wait(ctx, svc)
}

// Logs writes the container's output to w (FR-10).
func (d *Driver) Logs(ctx context.Context, svc drivers.Service, tail int, follow bool, w io.Writer) error {
	return d.containers.Logs(ctx, svc, tail, follow, w)
}

// Down removes the project: `docker compose down --volumes --remove-orphans` takes its containers, networks and
// project-scoped volumes (an external volume is never removed); the caller then sweeps by label (FR-7).
func (d *Driver) Down(ctx context.Context, env []string, c *drivers.ComposeSpec, timeout time.Duration) error {
	args := append(Args(c), "down", "--volumes", "--remove-orphans")
	if timeout > 0 {
		args = append(args, "--timeout", strconv.Itoa(int((timeout+time.Second-1)/time.Second)))
	}
	if _, err := d.rt.Run(ctx, drivers.Call{Args: args, Env: env}); err != nil {
		return fmt.Errorf("docker compose down for project %s: %w", c.Project, err)
	}
	return nil
}

var _ drivers.Driver = (*Driver)(nil)
