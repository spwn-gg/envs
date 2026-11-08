package config

import (
	"context"

	"github.com/spwn-gg/envs/internal/spwnerr"
)

// Severity classifies a Diagnostic.
type Severity string

// Diagnostic severities.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Position is the file and line that set a value, carried through the layer
// merge so that diagnostics point at the right layer.
type Position struct {
	File   string
	Line   int
	Column int
}

// Diagnostic is one validation finding. Key is the dotted TOML key path.
type Diagnostic struct {
	Severity Severity
	Key      string
	Message  string
	Position Position
}

// Spec is the strictly decoded, merged environment spec. Field groups follow
// the spwn.toml v1 sections; they are filled in by the config feature PRD and
// stay empty in the skeleton.
type Spec struct {
	// Origin maps each dotted key path to the layer that set it.
	Origin map[string]Position
}

// LoadOptions selects the layers to merge.
type LoadOptions struct {
	// Profile is the [profiles.X] layer to apply, if any.
	Profile string
	// LocalOverrides enables the spwn.local.toml layer.
	LocalOverrides bool
}

// Load reads spwn.toml at path with its layers, validates it, and returns the
// spec together with every diagnostic. A non-nil error means the spec could
// not be produced at all; diagnostics of SeverityError also make the spec
// unusable.
func Load(ctx context.Context, path string, opts LoadOptions) (*Spec, []Diagnostic, error) {
	return nil, nil, spwnerr.NotImplemented("config.Load")
}
