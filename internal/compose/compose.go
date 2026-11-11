package compose

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/types"
)

// Project is a Compose project loaded exactly as docker compose loads it (PRD 010 FR-1).
type Project struct {
	// Files are the Compose files that were loaded, absolute, in order.
	Files []string
	// WorkingDir is the project directory relative paths resolve against: the worktree.
	WorkingDir string
	model      *types.Project
}

// Options selects what Load reads.
type Options struct {
	// Worktree is the project directory; Files are the Compose files, relative to it unless absolute (default
	// docker-compose.yml).
	Worktree string
	Files    []string
	// Env is the environment variables are interpolated from: the caller's, as for docker compose.
	Env []string
	// Project, when set, is the project name interpolation sees as COMPOSE_PROJECT_NAME.
	Project string
}

// Load reads the Compose files with compose-go the way `docker compose` does: the project directory's .env,
// interpolation from Env, extends and override merging, profiles off. It runs no docker command and writes nothing.
func Load(ctx context.Context, o Options) (*Project, error) {
	files := o.Files
	if len(files) == 0 {
		files = []string{"docker-compose.yml"}
	}
	abs := make([]string, len(files))
	for i, f := range files {
		if filepath.IsAbs(f) {
			abs[i] = filepath.Clean(f)
		} else {
			abs[i] = filepath.Join(o.Worktree, filepath.FromSlash(f))
		}
	}
	fns := []cli.ProjectOptionsFn{
		cli.WithWorkingDirectory(o.Worktree),
		cli.WithEnv(o.Env),
		cli.WithEnvFiles(),
		cli.WithDotEnv,
	}
	if o.Project != "" {
		fns = append(fns, cli.WithName(o.Project))
	}
	opts, err := cli.NewProjectOptions(abs, fns...)
	if err != nil {
		return nil, fmt.Errorf("preparing Compose options: %w", err)
	}
	model, err := opts.LoadProject(ctx)
	if err != nil {
		return nil, fmt.Errorf("loading %s: %w", relFiles(o.Worktree, abs), err)
	}
	return &Project{Files: abs, WorkingDir: o.Worktree, model: model}, nil
}

// ServiceNames lists the project's enabled services, sorted.
func (p *Project) ServiceNames() []string {
	names := p.model.ServiceNames()
	sort.Strings(names)
	return names
}

// HasService reports whether name is an enabled service of the project.
func (p *Project) HasService(name string) bool {
	_, ok := p.model.Services[name]
	return ok
}

// disabledBy returns the profiles that disable service name, when it exists only behind profiles.
func (p *Project) disabledBy(name string) []string {
	if s, ok := p.model.DisabledServices[name]; ok {
		return s.Profiles
	}
	return nil
}

// Name is the project name docker compose would use for these files without -p (the directory name, or
// COMPOSE_PROJECT_NAME).
func (p *Project) Name() string { return p.model.Name }

// ProjectName turns a rendered [compose].project template into a name docker compose accepts: lower case, letters,
// digits, dashes and underscores, starting with a letter or digit (FR-3).
func ProjectName(rendered string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(rendered) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	name := strings.TrimLeft(b.String(), "-_")
	if name == "" {
		return "spwn"
	}
	return name
}

func relFiles(dir string, files []string) string {
	out := make([]string, len(files))
	for i, f := range files {
		rel, err := filepath.Rel(dir, f)
		if err != nil || strings.HasPrefix(rel, "..") {
			rel = f
		}
		out[i] = filepath.ToSlash(rel)
	}
	return strings.Join(out, ", ")
}
