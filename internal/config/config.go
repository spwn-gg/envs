package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
)

// FileName is the name of the committed spec file.
const FileName = "spwn.toml"

// LocalFileName is the gitignored, machine-specific layer next to spwn.toml.
const LocalFileName = "spwn.local.toml"

// ErrNotFound is returned by Find when there is no spwn.toml.
var ErrNotFound = errors.New("no spwn.toml found")

// Severity classifies a Diagnostic.
type Severity string

// Diagnostic severities.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Position is the file, line and column (1-based; columns count bytes) that set a value.
type Position struct {
	File   string
	Line   int
	Column int
}

// Diagnostic is one validation finding. Key is the dotted TOML key path, such as "services.api.ready.http" or
// "hooks.create[0].run"; it is empty for TOML syntax errors that have no key.
type Diagnostic struct {
	Severity Severity
	Key      string
	Message  string
	Position Position
}

// LoadOptions selects the profiles and layers to apply.
type LoadOptions struct {
	// Profiles are the selected profiles (spwn up --profile, SPWN_PROFILE). A service whose profiles list names
	// none of them is dropped from the spec, as in Compose (PRD 014 FR-9).
	Profiles []string
	// LocalOverrides merges spwn.local.toml next to spwn.toml, when it exists, as the last layer: the machine's
	// overrides, playing the role of compose.override.yml (PRD 014 FR-8, decision 1).
	LocalOverrides bool
}

// Find locates spwn.toml for dir: at the git root of the worktree that contains dir, or in dir itself when dir is
// not inside a git repository. It returns an error wrapping ErrNotFound when the file does not exist.
func Find(ctx context.Context, dir string) (string, error) {
	root := dir
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err == nil {
		if top := strings.TrimSpace(string(out)); top != "" {
			root = top
		}
	} else if ctx.Err() != nil {
		return "", ctx.Err()
	}
	path := filepath.Join(root, FileName)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w in %s", ErrNotFound, root)
		}
		return "", fmt.Errorf("finding %s: %w", FileName, err)
	}
	return path, nil
}

// Load reads the spwn.toml at path with the .toml bases its include lists and, with opts.LocalOverrides,
// spwn.local.toml next to it (PRD 014 FR-8), validates the merged document and returns the spec with every default
// applied, together with every diagnostic sorted by file and position. The error is reserved for I/O failures;
// validation problems are diagnostics. When any diagnostic is an error the returned spec is nil. Positions report
// path as given, so pass a path relative to the user's directory to get short messages.
func Load(ctx context.Context, path string, opts LoadOptions) (*Spec, []Diagnostic, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if _, err := os.Stat(path); err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving %s: %w", path, err)
	}
	root := filepath.Dir(abs)
	doc, err := loadDocument(path, path, opts.LocalOverrides)
	if err != nil {
		return nil, nil, err
	}
	diags := doc.diags
	var spec *Spec
	if !doc.broken {
		var more []Diagnostic
		spec, more = parse(path, root, doc, opts)
		diags = append(diags, more...)
	}
	if spec != nil {
		spec.File = path
	}
	sortDiagnostics(diags)
	if HasErrors(diags) {
		return nil, diags, nil
	}
	return spec, diags, nil
}

// parse decodes and validates the merged document.
func parse(file, root string, doc *document, opts LoadOptions) (*Spec, []Diagnostic) {
	d := &decoder{file: file, pos: doc.pos, profiles: opts.Profiles, explicit: map[string]bool{}}
	s := d.decodeSpec(doc.raw, root)
	if s != nil {
		s.Include = doc.include
		s.Origin = make(map[string]Position, len(d.pos.keys))
		for k, off := range d.pos.keys {
			s.Origin[k] = d.pos.position(off)
		}
	}
	return s, d.diags
}

func syntaxDiagnostic(file string, err error) Diagnostic {
	diag := Diagnostic{Severity: SeverityError, Position: Position{File: file, Line: 1, Column: 1}}
	var de *toml.DecodeError
	if errors.As(err, &de) {
		line, col := de.Position()
		diag.Position.Line, diag.Position.Column = line, col
		diag.Key = strings.Join(de.Key(), ".")
	}
	diag.Message = strings.TrimPrefix(err.Error(), "toml: ")
	return diag
}

func sortDiagnostics(diags []Diagnostic) {
	sort.SliceStable(diags, func(i, j int) bool {
		a, b := diags[i].Position, diags[j].Position
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})
}

// HasErrors reports whether any diagnostic is an error.
func HasErrors(diags []Diagnostic) bool {
	for _, d := range diags {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}

// FormatDiagnostic renders d as "file:line:col: severity: key: message". The key part is omitted when the
// diagnostic has no key, as for a TOML syntax error.
func FormatDiagnostic(d Diagnostic) string {
	if d.Key == "" {
		return fmt.Sprintf("%s:%d:%d: %s: %s", d.Position.File, d.Position.Line, d.Position.Column, d.Severity, d.Message)
	}
	return fmt.Sprintf("%s:%d:%d: %s: %s: %s", d.Position.File, d.Position.Line, d.Position.Column, d.Severity, d.Key, d.Message)
}
