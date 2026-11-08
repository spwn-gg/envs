package paths

import "github.com/spwn-gg/envs/internal/spwnerr"

// Dirs is the set of directories and paths spwn uses on one machine. All
// fields are absolute paths.
type Dirs struct {
	// Config is $XDG_CONFIG_HOME/spwn, which holds config.toml.
	Config string
	// State is $XDG_STATE_HOME/spwn, which holds envs/, worktrees/ and the
	// singleton lock.
	State string
	// Runtime is $XDG_RUNTIME_DIR/spwn when available, else State.
	Runtime string
	// DataRoot holds envs/<id>/<data-name> and snapshots/<project>/<name>@<hash>.
	DataRoot string
	// WorktreeRoot is where hook-created worktrees are placed.
	WorktreeRoot string
	// Socket is the daemon's Unix socket path, under Runtime.
	Socket string
}

// Resolve computes Dirs from the environment given by getenv (usually
// os.Getenv) and the optional overrides in config.toml. Nothing is created.
func Resolve(getenv func(string) string) (Dirs, error) {
	return Dirs{}, spwnerr.NotImplemented("paths.Resolve")
}
