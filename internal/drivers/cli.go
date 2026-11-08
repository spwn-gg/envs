package drivers

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
)

// DockerCLI runs the docker CLI (or Podman's docker-compatible CLI, installed as docker).
type DockerCLI struct {
	// Bin is the CLI to run; default "docker".
	Bin string
}

// Run implements Runtime.
func (d DockerCLI) Run(ctx context.Context, c Call) ([]byte, error) {
	bin := d.Bin
	if bin == "" {
		bin = "docker"
	}
	cmd := exec.CommandContext(ctx, bin, c.Args...)
	cmd.Env = c.Env
	cmd.Stdin = c.Stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	}
	if c.Stderr != nil {
		cmd.Stderr = c.Stderr
	}
	err := cmd.Run()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return stdout.Bytes(), &RuntimeError{Args: c.Args, ExitCode: ee.ExitCode(), Stderr: strings.TrimSpace(stderr.String())}
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

var _ Runtime = DockerCLI{}
