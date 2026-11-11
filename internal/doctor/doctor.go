package doctor

import (
	"context"
	"time"

	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/registry"
)

// Severity orders findings.
type Severity string

// Severities.
const (
	SeverityInfo    Severity = "info"    // host health; never fixed
	SeverityWarning Severity = "warning" // something leaked or is stuck; fixable
	SeverityError   Severity = "error"   // the registry is inconsistent in a way doctor will not fix (port overlap)
)

// Kind names a check (PRD 009 FR-1 to FR-11).
type Kind string

// Finding kinds.
const (
	KindOrphanEnv   Kind = "orphan-env"   // FR-1: owner gone, services alive
	KindDeadEnv     Kind = "dead-env"     // FR-2: owner gone, services dead, state says running
	KindFrozen      Kind = "frozen"       // FR-3: SIGSTOPped process or paused container
	KindContainer   Kind = "container"    // FR-4: labelled container with no record
	KindNetwork     Kind = "network"      // FR-4: labelled network with no record
	KindVolume      Kind = "volume"       // FR-4, PRD 010: labelled Compose volume with no record
	KindDataRoot    Kind = "data-root"    // FR-5: data root with no record
	KindForkPoint   Kind = "fork-point"   // FR-5: fork@<id> whose env is gone
	KindStaging     Kind = "staging"      // FR-6: snapshot staging whose creator is gone
	KindDeadBuild   Kind = "dead-build"   // FR-7: golden-build env whose owner is gone
	KindIndex       Kind = "index"        // FR-8: worktree index entry to a missing record
	KindLink        Kind = "link"         // FR-8: children or parent naming a missing env
	KindDaemonFile  Kind = "daemon-file"  // FR-9: socket or lock with no daemon
	KindPortOverlap Kind = "port-overlap" // FR-10: two records with overlapping blocks (not fixed)
	KindHost        Kind = "host"         // FR-11: informational host health
	KindRegistry    Kind = "registry"     // an unreadable record file (moved aside by --fix)
	KindParkedLive  Kind = "parked-live"  // PRD 013 NFR-2: an env parked by the env lock with services still running
)

// Finding is one mismatch between the registry and the machine.
type Finding struct {
	Kind     Kind     `json:"kind"`
	Severity Severity `json:"severity"`
	// Env is the env id the finding is about, when there is one; Slug its slug when known.
	Env  string `json:"env,omitempty"`
	Slug string `json:"slug,omitempty"`
	// Path is the file, directory, container or network concerned.
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
	// Fix describes what --fix does; empty means nothing (informational, or not fixable).
	Fix string `json:"fix,omitempty"`
	// Destructive fixes remove data, containers or snapshots and need confirmation (PRD 009 FR-14).
	Destructive bool `json:"destructive,omitempty"`
	// Size is the bytes a destructive fix frees, when known.
	Size int64 `json:"size,omitempty"`
}

// Engine is what doctor needs from the engine for fixes only it can do.
type Engine interface {
	// Adopt brings an orphaned env under a supervising daemon (PRD 007 FR-10).
	Adopt(ctx context.Context, envID string) error
	// BringDown brings an env down without teardown hooks, as `spwn down --force` (dead builds, FR-7).
	BringDown(ctx context.Context, envID string) error
	// Park stops a parked env's services and keeps it parked, data kept (PRD 013 NFR-2).
	Park(ctx context.Context, envID string) error
}

// ComposeChecker reports whether docker compose is available; drivers/compose.Driver implements it.
type ComposeChecker interface {
	Available(ctx context.Context, cliEnv []string) error
}

// Store is the registry as doctor uses it; registry.FileStore implements it.
type Store interface {
	Get(ctx context.Context, id string) (*registry.Env, error)
	List(ctx context.Context) ([]*registry.Env, error)
	Put(ctx context.Context, env *registry.Env) error
	Delete(ctx context.Context, id string) error
	ByWorktree(ctx context.Context, path string) (string, error)
	Unindex(ctx context.Context, path string) error
}

// Options configures Check and Fix.
type Options struct {
	// Dirs locates the state directory, data root and socket.
	Dirs  paths.Dirs
	Store Store
	// Containers lists, unpauses and removes containers and networks; nil skips container checks.
	Containers *container.Driver
	// CLIEnv is the environment the container CLI runs with (nil: the current process's).
	CLIEnv []string
	// Compose, when set, is asked whether docker compose answers, for the host check (PRD 010 NFR-3).
	Compose ComposeChecker
	// Engine performs adopt and bring-down fixes; nil makes those fixes report "needs the engine".
	Engine Engine
	// DaemonAlive reports whether a daemon answers on Dirs.Socket (for daemon-file checks); nil means "no".
	DaemonAlive func(ctx context.Context) bool
	// ProxyAddr is the proxy's address, for the host check.
	ProxyAddr string
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
}

// Report is the result of a check.
type Report struct {
	Findings []Finding `json:"findings"`
}

// OK reports whether nothing needs fixing (informational findings do not count).
func (r Report) OK() bool {
	for _, f := range r.Findings {
		if f.Severity != SeverityInfo {
			return false
		}
	}
	return true
}

// Check compares the registry with the machine and reports every mismatch. It changes nothing, takes no lock and
// starts no daemon (PRD 009 FR-12).
func Check(ctx context.Context, opts Options) (Report, error) {
	items, err := scan(ctx, opts)
	if err != nil {
		return Report{}, err
	}
	return report(items), nil
}

// FixOptions configures Fix.
type FixOptions struct {
	// Destructive allows fixes that remove data, containers or snapshots (PRD 009 FR-14).
	Destructive bool
}

// Fix applies the fixes for a fresh Check, in dependency order, then checks again (PRD 009 FR-13). The caller
// holds whatever lock makes it the only registry writer. fixed lists what was fixed; after is the re-check.
//
// Destructive fixes are skipped unless fo.Destructive, and fixes that need the engine are skipped when
// opts.Engine is nil; both stay in after. A fix that fails also stays in after, and its error is returned (joined
// with the others) alongside fixed and after.
func Fix(ctx context.Context, opts Options, fo FixOptions) (fixed []Finding, after Report, err error) {
	return fix(ctx, opts, fo)
}
