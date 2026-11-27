package scaffold

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

// composeProject is what the drafter needs from a loaded Compose project: compose-go's model, the services in the
// order the files declare them, and the uninterpolated environment values, which tell a literal credential from one
// pulled in through ${…} interpolation.
type composeProject struct {
	project *types.Project
	// files are the Compose files loaded, relative to the project directory with forward slashes.
	files []string
	// order lists the service names as the files declare them, the first file first and override files appended.
	order []string
	// rawEnv is service -> variable -> value as written in the files, before interpolation. A variable set only
	// through env_file is absent.
	rawEnv map[string]map[string]string
}

// discoverComposeFiles finds the Compose file in dir the way `docker compose` does: the first of compose.yaml,
// compose.yml, docker-compose.yml, docker-compose.yaml, plus the first matching override file. It looks only in
// dir, since spwn.yaml is written there. It returns nil when there is none.
func discoverComposeFiles(dir string) ([]string, error) {
	var files []string
	for _, names := range [][]string{cli.DefaultFileNames, cli.DefaultOverrideFileNames} {
		for _, n := range names {
			p := filepath.Join(dir, n)
			fi, err := os.Stat(p)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("looking for %s: %w", n, err)
			}
			if fi.IsDir() {
				continue
			}
			files = append(files, p)
			break
		}
		if len(files) == 0 {
			return nil, nil
		}
	}
	return files, nil
}

// loadCompose loads files (absolute paths) with compose-go exactly as docker compose would: the project
// directory's .env, interpolation from env, extends and merging, no profiles. It runs no docker command.
func loadCompose(ctx context.Context, dir string, files []string, env []string) (*composeProject, error) {
	opts, err := cli.NewProjectOptions(files,
		cli.WithWorkingDirectory(dir),
		cli.WithEnv(env),
		cli.WithEnvFiles(),
		cli.WithDotEnv,
		cli.WithResolvedPaths(false),
		cli.WithoutEnvironmentResolution,
	)
	if err != nil {
		return nil, fmt.Errorf("preparing Compose options: %w", err)
	}
	project, err := opts.LoadProject(ctx)
	if err != nil {
		return nil, fmt.Errorf("loading %s: %w", relFiles(dir, files), err)
	}
	cp := &composeProject{project: project, rawEnv: map[string]map[string]string{}}
	for _, f := range files {
		cp.files = append(cp.files, relFile(dir, f))
	}
	seen := map[string]bool{}
	visited := map[string]bool{}
	for _, f := range files {
		if err := cp.scanRaw(f, dir, seen, visited, true); err != nil {
			return nil, err
		}
	}
	// Services only compose-go knows about (declared in a way the raw scan missed) go last, sorted.
	for _, name := range project.ServiceNames() {
		if !seen[name] {
			cp.order = append(cp.order, name)
			seen[name] = true
		}
	}
	return cp, nil
}

// scanRaw walks one Compose file's YAML for service order and uninterpolated environment values. A service that
// extends one in another file inherits that service's raw environment first; only files are followed, not
// recursive includes, so a value the scan cannot see is treated as not literal.
func (cp *composeProject) scanRaw(path, dir string, seen, visited map[string]bool, record bool) error {
	if visited[path] {
		return nil
	}
	visited[path] = true
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading %s: %w", relFile(dir, path), err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parsing %s: %w", relFile(dir, path), err)
	}
	root := &doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	services := mappingValue(root, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(services.Content); i += 2 {
		name := services.Content[i].Value
		svc := services.Content[i+1]
		if record && !seen[name] {
			seen[name] = true
			cp.order = append(cp.order, name)
		}
		env := map[string]string{}
		if ext := mappingValue(svc, "extends"); ext != nil {
			base, file := extendsTarget(ext, name)
			if file != "" {
				abs := file
				if !filepath.IsAbs(abs) {
					abs = filepath.Join(filepath.Dir(path), file)
				}
				sub := &composeProject{rawEnv: map[string]map[string]string{}}
				if err := sub.scanRaw(abs, dir, map[string]bool{}, map[string]bool{}, false); err == nil {
					for k, v := range sub.rawEnv[base] {
						env[k] = v
					}
				}
			} else if cur := cp.rawEnv[base]; cur != nil {
				for k, v := range cur {
					env[k] = v
				}
			}
		}
		for k, v := range rawEnvironment(mappingValue(svc, "environment")) {
			env[k] = v
		}
		if cp.rawEnv[name] == nil {
			cp.rawEnv[name] = map[string]string{}
		}
		for k, v := range env {
			cp.rawEnv[name][k] = v
		}
	}
	return nil
}

// extendsTarget reads `extends: <service>` or `extends: { service, file }`.
func extendsTarget(n *yaml.Node, self string) (service, file string) {
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Value, ""
	case yaml.MappingNode:
		service = self
		if s := mappingValue(n, "service"); s != nil {
			service = s.Value
		}
		if f := mappingValue(n, "file"); f != nil {
			file = f.Value
		}
	}
	return service, file
}

// rawEnvironment reads a Compose `environment` block in map or list form as written, without interpolation.
func rawEnvironment(n *yaml.Node) map[string]string {
	out := map[string]string{}
	if n == nil {
		return out
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			out[n.Content[i].Value] = n.Content[i+1].Value
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if k, v, ok := strings.Cut(item.Value, "="); ok {
				out[k] = v
			} else {
				out[item.Value] = "$" // pass-through from the caller's environment: never literal
			}
		}
	}
	return out
}

func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// mountedByOthers reports whether another enabled service also mounts the named volume, which spwn cannot own.
func (cp *composeProject) mountedByOthers(volume, service string) bool {
	for name, svc := range cp.project.Services {
		if name == service {
			continue
		}
		for _, v := range svc.Volumes {
			if v.Type == types.VolumeTypeVolume && v.Source == volume {
				return true
			}
		}
	}
	return false
}

// literalEnv returns the interpolated value of a service's variable when the Compose file states it literally,
// with ok=false when the variable is absent, comes from env_file, or is interpolated from the environment.
func (cp *composeProject) literalEnv(service, key string) (string, bool) {
	svc, ok := cp.project.Services[service]
	if !ok {
		return "", false
	}
	v, ok := svc.Environment[key]
	if !ok || v == nil {
		return "", false
	}
	raw, ok := cp.rawEnv[service][key]
	if !ok || strings.Contains(raw, "$") {
		return "", false
	}
	return *v, true
}

func relFile(dir, path string) string {
	rel, err := filepath.Rel(dir, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(rel)
}

func relFiles(dir string, files []string) string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = relFile(dir, f)
	}
	return strings.Join(out, ", ")
}
