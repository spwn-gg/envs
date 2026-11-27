package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// This file is the layering of spwn.yaml (PRD 014 FR-8, decision 1; design §9 config): included spwn bases merge
// before the file that lists them, spwn.local.yaml merges last. Mappings merge key by key, the lists of hooks,
// ports, post_start and pre_stop append, everything else is replaced by the later layer, and services.<name>: false
// disables a service. Every key keeps the file and line of the layer that set it (positions).

// document is the merged raw document with its positions.
type document struct {
	raw map[string]any
	pos *positions
	// include lists the main file's include entries, as written; compose the Compose files any layer included
	// (PRD 010), in order.
	include []string
	compose []composeInclude
	diags   []Diagnostic
	// broken is set when a layer is not valid YAML; the merged document is then not decoded.
	broken bool
}

// appendsAt reports the lists that layers append to instead of replacing.
func appendsAt(path string) bool {
	parts := strings.Split(path, ".")
	switch {
	case len(parts) == 2 && parts[0] == "hooks":
		return true
	case len(parts) == 3 && parts[0] == "services" && (parts[2] == "ports" || parts[2] == "post_start" || parts[2] == "pre_stop"):
		return true
	}
	return false
}

// loadDocument reads path and every layer it brings in. file is how path is shown in diagnostics. data, when set,
// is the main file's content instead of what is on disk (LoadBytes).
func loadDocument(file, path string, data []byte, local bool) (*document, error) {
	doc := &document{raw: map[string]any{}, pos: newPositions()}
	// The worktree root is absolute, so the "outside the worktree" test on includes holds for a relative path too
	// (spwn check passes the path as the user typed it).
	root := filepath.Dir(path)
	if abs, err := filepath.Abs(path); err == nil {
		root = filepath.Dir(abs)
	}
	if err := doc.addLayer(file, path, data, root, nil, true); err != nil {
		return nil, err
	}
	if local {
		lp := filepath.Join(filepath.Dir(path), LocalFileName)
		lf := filepath.Join(filepath.Dir(file), LocalFileName)
		if _, err := os.Stat(lp); err == nil {
			if err := doc.addFile(lf, lp, root, nil, false); err != nil {
				return nil, err
			}
		}
	}
	return doc, nil
}

// addFile merges the layer on disk at path.
func (doc *document) addFile(file, path, root string, stack []string, main bool) error {
	return doc.addLayer(file, path, nil, root, stack, main)
}

// addLayer merges one layer: first the spwn bases its include lists (depth first, in order), then the file itself;
// Compose files in the list are recorded for Load. stack holds the files being included, for cycle detection. main
// marks the file whose include list the Spec records. data is the layer's content, read from path when nil.
func (doc *document) addLayer(file, path string, data []byte, root string, stack []string, main bool) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolving %s: %w", path, err)
	}
	if data == nil {
		if data, err = os.ReadFile(path); err != nil {
			return fmt.Errorf("reading %s: %w", path, err)
		}
	}
	parsed, syntaxErr := parseLayer(file, data)
	if syntaxErr != nil {
		doc.diags = append(doc.diags, *syntaxErr)
		doc.broken = true
		return nil
	}
	raw := parsed.raw
	if len(parsed.diags) > 0 {
		// A duplicate key or an unquoted template is reported, and the rest of the document is still checked.
		doc.diags = append(doc.diags, parsed.diags...)
	}
	// This layer's positions are indexed before its includes merge, so include diagnostics can name their line;
	// the layer's keys then re-index over the merged document when it is merged below.
	own := newPositions()
	own.addLayer(file, data, parsed.root, nil)
	stack = append(stack, abs)
	var includes []string
	if v, ok := raw["include"]; ok {
		arr, isArr := v.([]any)
		if !isArr {
			doc.diags = append(doc.diags, Diagnostic{Severity: SeverityError, Key: "include", Position: own.position(own.keyOffset("include")),
				Message: "must be a list of paths, got " + typeName(v)})
		}
		for i, e := range arr {
			key := elem("include", i)
			inc, isStr := e.(string)
			if !isStr {
				doc.diags = append(doc.diags, Diagnostic{Severity: SeverityError, Key: "include", Position: own.position(own.keyOffset(key)),
					Message: fmt.Sprintf("element %d must be a path, got %s", i, typeName(e))})
				continue
			}
			includes = append(includes, inc)
			pos := own.position(own.keyOffset(key))
			isCompose := false
			switch strings.ToLower(filepath.Ext(inc)) {
			case ".yml", ".yaml":
				// A spwn base is told apart from a Compose file by name (PRD 017 FR-3): spwn.base.yaml, spwn-ci.yml.
				isCompose = !strings.HasPrefix(strings.ToLower(filepath.Base(inc)), "spwn")
			case ".toml":
				doc.diags = append(doc.diags, Diagnostic{Severity: SeverityError, Key: key, Position: pos,
					Message: fmt.Sprintf("%q: spwn files are YAML since PRD 017; a base is a spwn*.yaml file", inc)})
				continue
			default:
				doc.diags = append(doc.diags, Diagnostic{Severity: SeverityError, Key: key, Position: pos,
					Message: fmt.Sprintf("%q must be a spwn base (spwn*.yaml) or a Compose file (.yml, .yaml)", inc)})
				continue
			}
			incPath := inc
			if !filepath.IsAbs(incPath) {
				incPath = filepath.Join(filepath.Dir(path), inc)
			}
			incAbs, err := filepath.Abs(incPath)
			if err != nil {
				return fmt.Errorf("resolving %s: %w", incPath, err)
			}
			if i := indexOf(stack, incAbs); i >= 0 {
				chain := append(append([]string(nil), stack[i:]...), incAbs)
				for j := range chain {
					chain[j] = filepath.Base(chain[j])
				}
				doc.diags = append(doc.diags, Diagnostic{Severity: SeverityError, Key: key, Position: pos,
					Message: "include cycle: " + strings.Join(chain, " -> ")})
				continue
			}
			if _, err := os.Stat(incPath); errors.Is(err, fs.ErrNotExist) {
				doc.diags = append(doc.diags, Diagnostic{Severity: SeverityError, Key: key, Position: pos,
					Message: fmt.Sprintf("no such file: %s", incPath)})
				continue
			}
			if isCompose {
				// A Compose file is not merged: Load reads it through package compose and its services join the
				// decoded spec (PRD 010).
				doc.compose = append(doc.compose, composeInclude{key: key, pos: pos, path: incAbs})
				continue
			}
			if !within(incAbs, root) {
				doc.diags = append(doc.diags, Diagnostic{Severity: SeverityWarning, Key: key, Position: pos,
					Message: fmt.Sprintf("%s is outside the worktree, so it is not reviewed with the repo", inc)})
			}
			incFile := filepath.Clean(filepath.Join(filepath.Dir(file), inc))
			if filepath.IsAbs(inc) {
				incFile = inc
			}
			if err := doc.addFile(incFile, incPath, root, stack, false); err != nil {
				return err
			}
		}
		delete(raw, "include")
	}
	if main {
		doc.include = includes
	}
	if !main && !strings.HasSuffix(file, LocalFileName) {
		// A base contributes no version of its own: the file that includes it says which spec it is.
		delete(raw, "version")
	}
	merged := doc.raw
	doc.pos.addLayer(file, data, parsed.root, func(p string) int {
		if !appendsAt(p) {
			return 0
		}
		if arr, ok := lookup(merged, p).([]any); ok {
			return len(arr)
		}
		return 0
	})
	mergeInto(doc.raw, raw, "")
	return nil
}

// within reports whether p is root or below it.
func within(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// lookup returns the value at a dotted path in a raw document, or nil.
func lookup(raw map[string]any, path string) any {
	var cur any = raw
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = m[part]
		if !ok {
			return nil
		}
	}
	return cur
}

// mergeInto merges src into dst: mappings key by key, appendable lists by appending, anything else by replacing (so
// services.<name>: false replaces the mapping and disables the service).
func mergeInto(dst, src map[string]any, path string) {
	for k, v := range src {
		p := joinPath(path, k)
		switch sv := v.(type) {
		case map[string]any:
			if dm, ok := dst[k].(map[string]any); ok {
				mergeInto(dm, sv, p)
				continue
			}
			cp := map[string]any{}
			mergeInto(cp, sv, p)
			dst[k] = cp
		case []any:
			if da, ok := dst[k].([]any); ok && appendsAt(p) {
				dst[k] = append(append([]any(nil), da...), sv...)
				continue
			}
			dst[k] = sv
		default:
			dst[k] = v
		}
	}
}
