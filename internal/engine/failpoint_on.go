//go:build spwn_failpoints

package engine

import (
	"context"
	"os"
)

// failpoint stops the engine at a named step for crash tests (PRD 009's kill -9 table). It exists only in binaries
// built with -tags spwn_failpoints. When the caller's SPWN_FAILPOINT names this point, it creates the file named by
// SPWN_FAILPOINT_FILE and blocks until ctx ends, so the test can kill -9 the process at exactly this step.
func failpoint(ctx context.Context, caller Caller, point string) {
	if v, _ := caller.Getenv("SPWN_FAILPOINT"); v != point {
		return
	}
	if f, ok := caller.Getenv("SPWN_FAILPOINT_FILE"); ok {
		_ = os.WriteFile(f, nil, 0o644)
	}
	<-ctx.Done()
}
