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

// LoadOptions selects the layers to merge.
type LoadOptions struct {
	// Profile is the [profiles.X] layer to apply. Merging profiles arrives with R22; until then a non-empty Profile
	// is reported as an error diagnostic.
	Profile string
	// LocalOverrides reads spwn.local.toml next to spwn.toml when it exists. Until R22 merges it, the file is only
	// checked for known top-level keys and a warning says it is not applied.
	LocalOverrides bool
}

// Find locates spwn.toml for dir: at the git root of the worktree that contains dir, or in dir itself when dir is
// not inside a git repository. It returns an error wrapping ErrNotFound when the file does not exist.
func Find(ctx context.Context, dir string) (string, error) {
	root, err := WorktreeRoot(ctx, dir)
	if err != nil {
		return "", err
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

// WorktreeRoot returns the directory spwn.toml belongs in for dir: the top level of the git worktree containing
// dir, or dir itself when it is not inside a git repository.
func WorktreeRoot(ctx context.Context, dir string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err == nil {
		if top := strings.TrimSpace(string(out)); top != "" {
			return top, nil
		}
	} else if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return dir, nil
}

// Load reads the spwn.toml at path, validates it and returns the spec with every default applied, together with
// every diagnostic sorted by file and position. The error is reserved for I/O failures; validation problems are
// diagnostics. When any diagnostic is an error the returned spec is nil. Positions report path as given, so pass a
// path relative to the user's directory to get short messages.
func Load(ctx context.Context, path string, opts LoadOptions) (*Spec, []Diagnostic, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving %s: %w", path, err)
	}
	root := filepath.Dir(abs)
	spec, diags := parse(path, root, data)
	if spec != nil {
		spec.File = path
	}

	if opts.Profile != "" {
		diags = append(diags, Diagnostic{
			Severity: SeverityError, Key: "profiles." + opts.Profile, Position: Position{File: path, Line: 1, Column: 1},
			Message: "selecting a profile is not supported yet; it arrives with R22",
		})
	}
	if opts.LocalOverrides {
		local := filepath.Join(filepath.Dir(path), LocalFileName)
		ldiags, err := checkLocal(local)
		if err != nil {
			return nil, nil, err
		}
		diags = append(diags, ldiags...)
	}

	sortDiagnostics(diags)
	if HasErrors(diags) {
		return nil, diags, nil
	}
	return spec, diags, nil
}

// parse decodes and validates one spwn.toml document.
func parse(file, root string, data []byte) (*Spec, []Diagnostic) {
	raw := map[string]any{}
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, []Diagnostic{syntaxDiagnostic(file, err)}
	}
	d := &decoder{file: file, pos: indexPositions(data)}
	s := d.decodeSpec(raw, root)
	if s != nil {
		s.Origin = make(map[string]Position, len(d.pos.keys))
		for k, off := range d.pos.keys {
			s.Origin[k] = d.position(off)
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

// checkLocal checks spwn.local.toml, when present, for syntax and known top-level keys. It is not merged yet.
func checkLocal(path string) ([]Diagnostic, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	raw := map[string]any{}
	if err := toml.Unmarshal(data, &raw); err != nil {
		return []Diagnostic{syntaxDiagnostic(path, err)}, nil
	}
	d := &decoder{file: path, pos: indexPositions(data)}
	allowed := make([]string, 0, len(topLevelKeys))
	for _, k := range topLevelKeys {
		if k != "version" && k != "extends" {
			allowed = append(allowed, k)
		}
	}
	keys := sortedKeys(raw)
	d.sortByPosition("", keys)
	for _, k := range keys {
		if !contains(allowed, k) {
			d.errorf(k, "unknown key %q in %s%s", k, LocalFileName, suggest(k, allowed))
		}
	}
	d.add(SeverityWarning, "", Position{File: path, Line: 1, Column: 1}, "%s is not applied yet; layering arrives with R22", LocalFileName)
	return d.diags, nil
}

// SortDiagnostics orders diagnostics by file and position, as Load returns them.
func SortDiagnostics(diags []Diagnostic) { sortDiagnostics(diags) }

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

// LoadBytes parses and validates a spwn.toml document held in memory, as Load does for a file. path is the name
// diagnostics report and whose directory is the worktree root for defaults such as name. No layers are read from
// disk. It is what `spwn init` uses to prove a draft passes `spwn check` before writing it.
func LoadBytes(path string, data []byte) (*Spec, []Diagnostic, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving %s: %w", path, err)
	}
	spec, diags := parse(path, filepath.Dir(abs), data)
	if spec != nil {
		spec.File = path
	}
	sortDiagnostics(diags)
	if HasErrors(diags) {
		return nil, diags, nil
	}
	return spec, diags, nil
}
