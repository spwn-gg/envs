//go:build !spwn_failpoints

package engine

import "context"

// failpoint is a no-op in release builds; see failpoint_on.go.
func failpoint(context.Context, Caller, string) {}
