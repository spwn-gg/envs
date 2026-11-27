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

	"github.com/spwn-gg/envs/internal/compose"
)

// FileName is the name of the committed spec file (YAML since PRD 017).
const FileName = "spwn.yaml"

// LocalFileName is the gitignored, machine-specific layer next to spwn.yaml.
const LocalFileName = "spwn.local.yaml"

// legacyFileName is the TOML file spwn read before PRD 017; Find names it when it is all a worktree has.
const legacyFileName = "spwn.toml"

// ErrNotFound is returned by Find when there is no spwn.yaml.
var ErrNotFound = errors.New("no spwn.yaml found")

// ErrLegacyFile is wrapped together with ErrNotFound when the worktree has a spwn.toml and no spwn.yaml (PRD 017
// FR-8), so a verb that tolerates a missing file can still pass the conversion hint on.
var ErrLegacyFile = errors.New("spwn.toml is not read since PRD 017")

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

// Diagnostic is one validation finding. Key is the dotted key path, such as "services.api.healthcheck.http" or
// "hooks.create[0].run"; it is empty for YAML syntax errors that have no key.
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
	// LocalOverrides merges spwn.local.yaml next to spwn.yaml, when it exists, as the last layer: the machine's
	// overrides, playing the role of compose.override.yml (PRD 014 FR-8, decision 1).
	LocalOverrides bool
	// Environ is the environment an included Compose file is interpolated from, as docker compose would read it
	// (PRD 010 FR-1): the caller's. nil means this process's.
	Environ []string
}

// Find locates spwn.yaml for dir: at the git root of the worktree that contains dir, or in dir itself when dir is
// not inside a git repository. It returns an error wrapping ErrNotFound when the file does not exist.
func Find(ctx context.Context, dir string) (string, error) {
	root, err := WorktreeRoot(ctx, dir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(root, FileName)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, lerr := os.Stat(filepath.Join(root, legacyFileName)); lerr == nil {
				return "", &legacyFileError{root: root}
			}
			return "", fmt.Errorf("%w in %s", ErrNotFound, root)
		}
		return "", fmt.Errorf("finding %s: %w", FileName, err)
	}
	return path, nil
}

// legacyFileError is Find's error for a worktree with a spwn.toml and no spwn.yaml. It is both ErrNotFound and
// ErrLegacyFile to errors.Is.
type legacyFileError struct{ root string }

func (e *legacyFileError) Error() string {
	return fmt.Sprintf("%v in %s: it has a %s, but spwn reads %s since PRD 017 (same keys, YAML syntax); convert it by hand",
		ErrNotFound, e.root, legacyFileName, FileName)
}

func (e *legacyFileError) Is(target error) bool {
	return target == ErrNotFound || target == ErrLegacyFile
}

// WorktreeRoot returns the directory spwn.yaml belongs in for dir: the top level of the git worktree containing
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

// Load reads the spwn.yaml at path with the spwn bases its include lists, the Compose files it includes (PRD 010)
// and, with opts.LocalOverrides, spwn.local.yaml next to it (PRD 014 FR-8), validates the merged document and
// returns the spec with every default applied, together with every diagnostic sorted by file and position. The
// error is reserved for I/O failures; validation problems are diagnostics. When any diagnostic is an error the
// returned spec is nil. Positions report path as given, so pass a path relative to the user's directory to get
// short messages.
func Load(ctx context.Context, path string, opts LoadOptions) (*Spec, []Diagnostic, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return load(ctx, path, nil, opts)
}

// LoadBytes parses and validates a spwn.yaml document held in memory, as Load does for a file at path: path is the
// name diagnostics report and its directory is the worktree root, where included files are looked for. It is what
// `spwn init` uses to prove a draft passes `spwn check` before writing it.
func LoadBytes(ctx context.Context, path string, data []byte, opts LoadOptions) (*Spec, []Diagnostic, error) {
	if data == nil {
		data = []byte{}
	}
	return load(ctx, path, data, opts)
}

func load(ctx context.Context, path string, data []byte, opts LoadOptions) (*Spec, []Diagnostic, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolving %s: %w", path, err)
	}
	root := filepath.Dir(abs)
	doc, err := loadDocument(path, path, data, opts.LocalOverrides)
	if err != nil {
		return nil, nil, err
	}
	diags := doc.diags
	var spec *Spec
	if !doc.broken {
		project, composeDiag := loadCompose(ctx, root, doc.compose, opts.Environ)
		if composeDiag != nil {
			// A Compose file that does not load is the one thing to fix first: without its services the rest of
			// the file cannot be read.
			diags = append(diags, *composeDiag)
		} else {
			var more []Diagnostic
			spec, more = parse(path, root, doc, opts, project)
			diags = append(diags, more...)
		}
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

// loadCompose loads the Compose files the document includes as one project, every profile enabled so each service
// is seen (spwn's profiles decide what starts). A load error is reported at the first include entry with the Compose
// loader's own message (PRD 010 FR-1).
func loadCompose(ctx context.Context, root string, includes []composeInclude, environ []string) (*compose.Project, *Diagnostic) {
	if len(includes) == 0 {
		return nil, nil
	}
	files := make([]string, len(includes))
	for i, inc := range includes {
		files[i] = inc.path
	}
	if environ == nil {
		environ = os.Environ()
	}
	p, err := compose.Load(ctx, compose.Options{Worktree: root, Files: files, Env: environ, Profiles: []string{"*"}})
	if err != nil {
		return nil, &Diagnostic{Severity: SeverityError, Key: includes[0].key, Position: includes[0].pos, Message: err.Error()}
	}
	return p, nil
}

// parse decodes and validates the merged document.
func parse(file, root string, doc *document, opts LoadOptions, project *compose.Project) (*Spec, []Diagnostic) {
	d := &decoder{file: file, pos: doc.pos, profiles: opts.Profiles, explicit: map[string]bool{},
		compose: project, composeDeps: map[string]map[string]bool{}, unownedReported: map[string]bool{}}
	if len(doc.compose) > 0 {
		d.composeInclude = doc.compose[0].key
	}
	s := d.decodeSpec(doc.raw, root)
	if s != nil {
		s.Include = doc.include
		for _, inc := range doc.compose {
			s.ComposeFiles = append(s.ComposeFiles, inc.path)
		}
		s.Origin = make(map[string]Position, len(d.pos.keys))
		for k, off := range d.pos.keys {
			s.Origin[k] = d.pos.position(off)
		}
	}
	return s, d.diags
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
// diagnostic has no key, as for a YAML syntax error.
func FormatDiagnostic(d Diagnostic) string {
	if d.Key == "" {
		return fmt.Sprintf("%s:%d:%d: %s: %s", d.Position.File, d.Position.Line, d.Position.Column, d.Severity, d.Message)
	}
	return fmt.Sprintf("%s:%d:%d: %s: %s: %s", d.Position.File, d.Position.Line, d.Position.Column, d.Severity, d.Key, d.Message)
}
