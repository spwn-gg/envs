package compose

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Project is a loaded Compose project. It wraps the compose-go model once that
// dependency is added; the skeleton keeps only the identifying fields.
type Project struct {
	// Name is the project name as docker compose would compute it.
	Name string
	// Files are the Compose files that were loaded, in order.
	Files []string
	// WorkingDir is the project directory.
	WorkingDir string
}

// Remap describes the per-env substitutions the override applies.
type Remap struct {
	// ProjectName replaces the project name so envs never share resources.
	ProjectName string
	// Ports maps "<service>:<container-port>" to the host port in the env's
	// block.
	Ports map[string]int
	// Volumes maps a named volume to the env's data directory that replaces it.
	Volumes map[string]string
}

// Load reads the Compose files for projectDir exactly as docker compose does,
// including the default file discovery when files is empty.
func Load(ctx context.Context, projectDir string, files []string) (*Project, error) {
	return nil, spwnerr.NotImplemented("compose.Load")
}

// Override renders the YAML for .spwn/compose.override.yml applying remap to p.
func Override(p *Project, remap Remap) ([]byte, error) {
	return nil, spwnerr.NotImplemented("compose.Override")
}
