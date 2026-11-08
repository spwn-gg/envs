// Package spwnerr holds the few sentinel errors shared by every spwn package.
//
// It exists so that callers can test for a condition with errors.Is without
// importing the package that produced it. It must stay tiny: no logic, no
// dependencies beyond the standard library, and no package that does work may
// be imported from here.
package spwnerr

import (
	"errors"
	"fmt"
)

// ErrNotImplemented marks a verb or method that exists in the skeleton but
// has no behavior yet. It wraps errors.ErrUnsupported, so
// errors.Is(err, errors.ErrUnsupported) is also true.
var ErrNotImplemented = fmt.Errorf("not implemented: %w", errors.ErrUnsupported)

// NotImplemented returns the error every unimplemented operation reports,
// formatted as "spwn: <verb>: not implemented: ..." and wrapping
// ErrNotImplemented.
func NotImplemented(verb string) error {
	return fmt.Errorf("spwn: %s: %w", verb, ErrNotImplemented)
}
