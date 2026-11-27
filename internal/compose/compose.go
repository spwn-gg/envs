package compose

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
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
	// Profiles are the Compose profiles to enable; "*" enables every service. Empty enables only services with no
	// profiles, as docker compose does.
	Profiles []string
}

// Load reads the Compose files with compose-go the way `docker compose` does: the project directory's .env,
// interpolation from Env, extends and override merging. It runs no docker command and writes nothing.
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
	if len(o.Profiles) > 0 {
		fns = append(fns, cli.WithProfiles(o.Profiles))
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

// DisabledBy returns the profiles that disable service name, when it exists only behind profiles the load did not
// enable.
func (p *Project) DisabledBy(name string) []string {
	if s, ok := p.model.DisabledServices[name]; ok {
		return s.Profiles
	}
	return nil
}

// Name is the project name docker compose would use for these files without -p (the directory name, or
// COMPOSE_PROJECT_NAME).
func (p *Project) Name() string { return p.model.Name }

// FileList names the project's files relative to the working directory, comma separated, for messages.
func (p *Project) FileList() string { return relFiles(p.WorkingDir, p.Files) }

// Service is what spwn reads of one Compose service: enough to name its ports, own its volumes and mirror its
// health check and dependencies, without the rest of compose-go's model.
type Service struct {
	Name string
	// Image is the image reference; Build is set when the service is built from source.
	Image string
	Build bool
	// NetworkMode is the Compose network_mode (host networking defeats per-env ports).
	NetworkMode string
	// Profiles gate the service, as in Compose.
	Profiles []string
	// DependsOn names the services this one depends on, sorted.
	DependsOn []string
	// Ports are the published ports in file order; Expose the exposed-only container ports (ranges expanded).
	Ports  []PublishedPort
	Expose []int
	// Volumes are the service's mounts in file order.
	Volumes []Mount
	// Healthcheck is the Compose health check as one shell command, or "" when the service has none or it is
	// disabled.
	Healthcheck string
	// Environment is the service's interpolated environment; a nil value is a variable passed through from the
	// caller.
	Environment map[string]*string
	// EnvFiles are the env_file paths the service reads.
	EnvFiles []string
}

// PublishedPort is one published port of a Compose service.
type PublishedPort struct {
	Target int
	// Published is the host port as written: a number, a range such as "8000-8010", or "" for a random port.
	Published string
	// Protocol is tcp or udp.
	Protocol string
}

// Mount is one volume entry of a Compose service.
type Mount struct {
	// Type is volume, bind, tmpfs, npipe, cluster or image.
	Type string
	// Source is the named volume or host path; Target the path inside the container.
	Source, Target string
	ReadOnly       bool
}

// Service returns the view of an enabled Compose service.
func (p *Project) Service(name string) (Service, bool) {
	cs, ok := p.model.Services[name]
	if !ok {
		return Service{}, false
	}
	s := Service{Name: name, Image: cs.Image, Build: cs.Build != nil, NetworkMode: cs.NetworkMode,
		Profiles: append([]string(nil), cs.Profiles...), Environment: map[string]*string{}}
	for dep := range cs.DependsOn {
		s.DependsOn = append(s.DependsOn, dep)
	}
	sort.Strings(s.DependsOn)
	for _, pc := range cs.Ports {
		proto := pc.Protocol
		if proto == "" {
			proto = "tcp"
		}
		s.Ports = append(s.Ports, PublishedPort{Target: int(pc.Target), Published: pc.Published, Protocol: proto})
	}
	for _, e := range cs.Expose {
		for _, port := range exposedPorts(e) {
			s.Expose = append(s.Expose, port)
		}
	}
	for _, v := range cs.Volumes {
		s.Volumes = append(s.Volumes, Mount{Type: v.Type, Source: v.Source, Target: v.Target, ReadOnly: v.ReadOnly})
	}
	s.Healthcheck = healthcheckCommand(cs.HealthCheck)
	for k, v := range cs.Environment {
		s.Environment[k] = v
	}
	for _, ef := range cs.EnvFiles {
		s.EnvFiles = append(s.EnvFiles, ef.Path)
	}
	return s, true
}

// ContainerPorts maps every container port a service publishes or exposes to its protocol.
func (p *Project) ContainerPorts(name string) map[int]string {
	out := map[int]string{}
	s, ok := p.Service(name)
	if !ok {
		return out
	}
	for _, pc := range s.Ports {
		out[pc.Target] = pc.Protocol
	}
	for _, port := range s.Expose {
		if _, set := out[port]; !set {
			out[port] = "tcp"
		}
	}
	return out
}

// exposedPorts expands one expose entry ("9090", "9090/tcp", "9000-9002") into container ports.
func exposedPorts(e string) []int {
	spec, _, _ := strings.Cut(e, "/")
	lo, hi, isRange := strings.Cut(spec, "-")
	a, err := strconv.Atoi(lo)
	if err != nil {
		return nil
	}
	b := a
	if isRange {
		if b, err = strconv.Atoi(hi); err != nil {
			return nil
		}
	}
	var out []int
	for port := a; port <= b && port-a < 65536; port++ {
		out = append(out, port)
	}
	return out
}

// healthcheckCommand renders a Compose health check as the shell command spwn runs inside the container: CMD-SHELL
// as written, CMD with its words quoted; NONE, disable and an empty test give "".
func healthcheckCommand(hc *types.HealthCheckConfig) string {
	if hc == nil || hc.Disable || len(hc.Test) == 0 {
		return ""
	}
	switch hc.Test[0] {
	case "CMD-SHELL":
		if len(hc.Test) < 2 {
			return ""
		}
		return hc.Test[1]
	case "CMD":
		words := hc.Test[1:]
		if len(words) == 0 {
			return ""
		}
		quoted := make([]string, len(words))
		for i, w := range words {
			quoted[i] = shellQuote(w)
		}
		return strings.Join(quoted, " ")
	case "NONE":
		return ""
	}
	// A bare string test is a shell command, as in Compose.
	return strings.Join(hc.Test, " ")
}

var plainWord = func(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("-_./:=@%+,", r)) {
			return false
		}
	}
	return true
}

func shellQuote(s string) string {
	if plainWord(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// VolumeNames lists the project's named volumes, sorted.
func (p *Project) VolumeNames() []string {
	names := p.model.VolumeNames()
	sort.Strings(names)
	return names
}

// HasVolume reports whether name is a named volume of the project.
func (p *Project) HasVolume(name string) bool {
	_, ok := p.model.Volumes[name]
	return ok
}

// ExternalVolume reports whether a named volume is marked external: spwn never labels or removes it.
func (p *Project) ExternalVolume(name string) bool {
	v, ok := p.model.Volumes[name]
	return ok && bool(v.External)
}

// VolumeMount is one service's mount of a named volume.
type VolumeMount struct {
	Service, Target string
	ReadOnly        bool
}

// MountsOf lists the enabled services that mount the named volume, sorted by service name.
func (p *Project) MountsOf(volume string) []VolumeMount {
	var out []VolumeMount
	for _, name := range p.ServiceNames() {
		for _, v := range p.model.Services[name].Volumes {
			if v.Type == types.VolumeTypeVolume && v.Source == volume {
				out = append(out, VolumeMount{Service: name, Target: v.Target, ReadOnly: v.ReadOnly})
			}
		}
	}
	return out
}

// ProjectName turns a rendered project name into one docker compose accepts: lower case, letters, digits, dashes
// and underscores, starting with a letter or digit (FR-3).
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
