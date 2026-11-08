package doctor

import (
	"context"

	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/registry"
	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Severity classifies a Finding.
type Severity string

// Finding severities.
const (
	SeverityInfo    Severity = "info"
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

// Finding is one invariant violation or notice.
type Finding struct {
	Severity Severity `json:"severity"`
	// Code is a stable identifier such as "leaked_port" or "orphan_data_dir".
	Code    string `json:"code"`
	Message string `json:"message"`
	// EnvID is set when the finding concerns one env.
	EnvID string `json:"env_id,omitempty"`
	// Fixable is true when Fix can repair it.
	Fixable bool `json:"fixable"`
}

// Options configures Check and Fix.
type Options struct {
	Dirs     paths.Dirs
	Registry registry.Store
	Locker   registry.Locker
}

// Check inspects the machine and returns every finding without changing
// anything.
func Check(ctx context.Context, opts Options) ([]Finding, error) {
	return nil, spwnerr.NotImplemented("doctor")
}

// Fix repairs the fixable findings under the singleton lock and returns what
// it did.
func Fix(ctx context.Context, opts Options) ([]Finding, error) {
	return nil, spwnerr.NotImplemented("doctor --fix")
}
