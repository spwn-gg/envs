package config

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// positions maps dotted key paths of the merged document to where they were set, across every layer (included
// bases, the main file, spwn.local.yaml). Paths use the same format as diagnostics: "services.api.healthcheck.http",
// "hooks.create[0].run", "services.worker.depends_on[1]". Offsets are global: each layer's bytes start at its base,
// so one integer names a file and a place in it (design §9: the side table that lets a diagnostic name the layer
// that set a value). Positions come from yaml.v4's node tree (PRD 017): every node knows its line and column.
type positions struct {
	layers []*layer
	// keys holds the offset of the key that introduced each path in the layer that set it last, or of the element
	// for list items.
	keys map[string]int
	// vals holds where each scalar value starts, for placing template errors inside a string.
	vals map[string]valueToken
}

// layer is one file of the merged document.
type layer struct {
	file string
	base int
	data []byte
	// lines holds the offset of each line's first byte, for converting node positions to offsets.
	lines []int
}

// valueToken is the start of a scalar value; raw is the layer's bytes from there on, which the template-position
// lookup searches for the placeholder it wants (quoted, plain and block scalars alike).
type valueToken struct {
	off int
	raw []byte
}

func newPositions() *positions {
	return &positions{keys: map[string]int{}, vals: map[string]valueToken{}}
}

// parsedLayer is one YAML file read into its node tree and its raw document.
type parsedLayer struct {
	root *yaml.Node
	raw  map[string]any
	// diags are the structural problems the walk found: duplicate keys, non-string keys, a `{{` value left
	// unquoted. They are errors, and the layer still yields what could be read.
	diags []Diagnostic
}

// parseLayer reads one YAML document. A syntax error comes back as a diagnostic with the parser's line and column.
func parseLayer(file string, data []byte) (*parsedLayer, *Diagnostic) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		d := syntaxDiagnostic(file, data, err)
		return nil, &d
	}
	own := newPositions()
	raw, diags := own.addLayer(file, data, &root, nil)
	return &parsedLayer{root: &root, raw: raw, diags: diags}, nil
}

var errPosition = regexp.MustCompile(`line (\d+)(?:, column (\d+))?`)

// syntaxDiagnostic turns a yaml.v4 error into a diagnostic at the line (and column) the message names. When that
// line holds "{{", the usual cause is a template at the start of a value, which YAML reads as a flow mapping, so
// the message says to quote it (PRD 017 FR-4).
func syntaxDiagnostic(file string, data []byte, err error) Diagnostic {
	msg := strings.TrimSpace(strings.TrimPrefix(err.Error(), "yaml: "))
	diag := Diagnostic{Severity: SeverityError, Position: Position{File: file, Line: 1, Column: 1}}
	// The parser names the construct it was in and then the place it gave up; the last position is the precise one.
	if all := errPosition.FindAllStringSubmatch(msg, -1); all != nil {
		m := all[len(all)-1]
		diag.Position.Line, _ = strconv.Atoi(m[1])
		if m[2] != "" {
			diag.Position.Column, _ = strconv.Atoi(m[2])
		}
		// yaml.v4 rc.4 counts lines from 1 in scanner errors and from 0 in parser errors (the types are internal to
		// the library, so they are told apart by name). TestSyntaxErrorLines pins this; drop it when the library agrees
		// with itself.
		if fmt.Sprintf("%T", err) == "libyaml.ParserError" {
			diag.Position.Line++
			msg = errPosition.ReplaceAllStringFunc(msg, func(m string) string {
				sub := errPosition.FindStringSubmatch(m)
				n, _ := strconv.Atoi(sub[1])
				return strings.Replace(m, "line "+sub[1], "line "+strconv.Itoa(n+1), 1)
			})
		}
	}
	msg = strings.ReplaceAll(msg, "construct errors:\n  ", "")
	if strings.Contains(lineText(data, diag.Position.Line), "{{") {
		msg += "; " + quoteHint
	}
	diag.Message = msg
	return diag
}

// quoteHint is the rule a template needs in YAML (PRD 017 FR-4): a bare { opens a flow mapping, so a value that
// starts with {{, or that sits inside a { } mapping, must be quoted.
const quoteHint = "a value must be quoted when it starts with {{ or holds {{ inside a { } mapping"

// lineText returns line n (1-based) of data, or "".
func lineText(data []byte, n int) string {
	for i, l := range bytes.Split(data, []byte{'\n'}) {
		if i+1 == n {
			return string(l)
		}
	}
	return ""
}

// addLayer walks root and records its keys over the earlier layers', so the last layer that set a key owns its
// position, and returns the layer's raw document. arrayBase, when set, returns how many elements the merged
// document already holds at a list path this layer appends to, so the layer's elements get their merged indices.
func (ps *positions) addLayer(file string, data []byte, root *yaml.Node, arrayBase func(path string) int) (map[string]any, []Diagnostic) {
	l := &layer{file: file, data: data}
	if n := len(ps.layers); n > 0 {
		prev := ps.layers[n-1]
		l.base = prev.base + len(prev.data) + 1
	}
	l.lines = []int{0}
	for i, b := range data {
		if b == '\n' {
			l.lines = append(l.lines, i+1)
		}
	}
	ps.layers = append(ps.layers, l)
	if arrayBase == nil {
		arrayBase = func(string) int { return 0 }
	}
	w := &layerWalk{ps: ps, l: l, keys: map[string]int{}, arrayBase: arrayBase}
	doc := root
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			return map[string]any{}, nil
		}
		doc = doc.Content[0]
	}
	doc = w.deref(doc)
	raw := map[string]any{}
	switch doc.Kind {
	case 0:
	case yaml.MappingNode:
		raw, _ = w.mapping("", doc).(map[string]any)
	default:
		w.diags = append(w.diags, Diagnostic{Severity: SeverityError, Position: ps.position(w.offset(doc)),
			Message: "the file must be a mapping of keys to values, got " + nodeKind(doc)})
	}
	for path, off := range w.keys {
		ps.keys[path] = off
	}
	return raw, w.diags
}

// layerWalk indexes one layer; keys are collected first-wins within the layer and then override earlier layers.
type layerWalk struct {
	ps        *positions
	l         *layer
	keys      map[string]int
	arrayBase func(path string) int
	diags     []Diagnostic
}

// offset converts a node's line and column (1-based; columns count characters) to the layer's global byte offset.
func (w *layerWalk) offset(n *yaml.Node) int {
	return w.l.base + w.l.offsetOf(n.Line, n.Column)
}

func (l *layer) offsetOf(line, col int) int {
	if line < 1 || line > len(l.lines) {
		return len(l.data)
	}
	off := l.lines[line-1]
	for c := 1; c < col && off < len(l.data) && l.data[off] != '\n'; c++ {
		_, size := utf8.DecodeRune(l.data[off:])
		off += size
	}
	return off
}

func (w *layerWalk) record(path string, off int) {
	if _, ok := w.keys[path]; !ok {
		w.keys[path] = off
	}
}

// deref follows an alias to the node it names.
func (w *layerWalk) deref(n *yaml.Node) *yaml.Node {
	for i := 0; n.Kind == yaml.AliasNode && n.Alias != nil && i < 32; i++ {
		n = n.Alias
	}
	return n
}

func (w *layerWalk) errorf(n *yaml.Node, key, format string, args ...any) {
	w.diags = append(w.diags, Diagnostic{Severity: SeverityError, Key: key, Position: w.ps.position(w.offset(n)),
		Message: fmt.Sprintf(format, args...)})
}

// value converts a node to the raw document's representation: map[string]any, []any, string, int64, float64,
// bool, time.Time or nil, the types the decoder reads.
func (w *layerWalk) value(path string, n *yaml.Node) any {
	n = w.deref(n)
	switch n.Kind {
	case yaml.MappingNode:
		if w.unquotedTemplate(path, n) {
			return nil
		}
		return w.mapping(path, n)
	case yaml.SequenceNode:
		i := w.arrayBase(path)
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			ep := path + "[" + strconv.Itoa(i) + "]"
			w.record(ep, w.offset(c))
			out = append(out, w.value(ep, c))
			i++
		}
		return out
	case yaml.ScalarNode:
		off := w.offset(n)
		w.ps.vals[path] = valueToken{off: off, raw: w.l.data[off-w.l.base:]}
		return scalar(n)
	}
	return nil
}

// unquotedTemplate reports a mapping that is really an unquoted template (`url: {{ x }}` parses as a mapping whose
// key is a mapping) at the template's position and says to quote it. The value then counts as missing, so the one
// error is the one that matters.
func (w *layerWalk) unquotedTemplate(path string, n *yaml.Node) bool {
	if len(n.Content) < 2 || n.Content[0].Kind != yaml.MappingNode || !strings.Contains(lineText(w.l.data, n.Line), "{{") {
		return false
	}
	w.errorf(n, path, "%s", quoteHint)
	return true
}

// mapping converts a mapping node, recording each key's position. Duplicate keys are an error and the later one is
// dropped, and so is a key that is not a plain value. `<<` merges the aliased mapping's entries under the explicit
// ones, as YAML's merge key does.
func (w *layerWalk) mapping(path string, n *yaml.Node) any {
	out := map[string]any{}
	where := map[string]int{}
	var mergeNodes []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		kn, vn := n.Content[i], n.Content[i+1]
		if kn.Tag == "!!merge" {
			mergeNodes = append(mergeNodes, vn)
			continue
		}
		if kn.Kind != yaml.ScalarNode {
			w.errorf(kn, path, "keys must be plain names, got %s", nodeKind(kn))
			continue
		}
		key := kn.Value
		p := joinPath(path, key)
		if line, dup := where[key]; dup {
			w.errorf(kn, p, "key %q is already set on line %d", key, line)
			continue
		}
		where[key] = kn.Line
		w.record(p, w.offset(kn))
		out[key] = w.value(p, vn)
	}
	// Merge sources are walked after the explicit keys, so an explicit key keeps its own position.
	for _, vn := range mergeNodes {
		for _, m := range w.mergeSources(path, vn) {
			for k, v := range m {
				if _, set := out[k]; !set {
					out[k] = v
				}
			}
		}
	}
	return out
}

// mergeSources returns the mappings a `<<` value names: one mapping, or a list of them.
func (w *layerWalk) mergeSources(path string, vn *yaml.Node) []map[string]any {
	vn = w.deref(vn)
	var nodes []*yaml.Node
	switch vn.Kind {
	case yaml.MappingNode:
		nodes = []*yaml.Node{vn}
	case yaml.SequenceNode:
		nodes = vn.Content
	default:
		w.errorf(vn, path, "<< must name a mapping or a list of mappings, got %s", nodeKind(vn))
		return nil
	}
	var out []map[string]any
	for _, c := range nodes {
		if m, ok := w.value(path, c).(map[string]any); ok {
			out = append(out, m)
		} else {
			w.errorf(c, path, "<< must name a mapping or a list of mappings, got %s", nodeKind(w.deref(c)))
		}
	}
	return out
}

// scalar converts a scalar node by its resolved tag. Integers are int64, as the decoder expects; an integer too
// large for int64 becomes a float so the decoder can say "an integer" is wanted rather than mistype it.
func scalar(n *yaml.Node) any {
	switch n.Tag {
	case "!!null":
		return nil
	case "!!bool":
		b, err := strconv.ParseBool(n.Value)
		if err != nil {
			return n.Value
		}
		return b
	case "!!int":
		var v any
		if err := n.Decode(&v); err != nil {
			return n.Value
		}
		switch i := v.(type) {
		case int:
			return int64(i)
		case int64:
			return i
		case uint64:
			if i <= math.MaxInt64 {
				return int64(i)
			}
			return float64(i)
		}
		return n.Value
	case "!!float":
		f, err := strconv.ParseFloat(strings.ReplaceAll(n.Value, "_", ""), 64)
		if err != nil {
			var v any
			if n.Decode(&v) == nil {
				if f, ok := v.(float64); ok {
					return f
				}
			}
			return n.Value
		}
		return f
	case "!!timestamp":
		var t time.Time
		if err := n.Decode(&t); err == nil {
			return t
		}
		return n.Value
	}
	return n.Value
}

// nodeKind names a node's kind for a message.
func nodeKind(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	case yaml.ScalarNode:
		return typeName(scalar(n))
	case yaml.AliasNode:
		return "an alias"
	}
	return "nothing"
}

// layerAt returns the layer a global offset falls in.
func (ps *positions) layerAt(off int) *layer {
	for i := len(ps.layers) - 1; i >= 0; i-- {
		if off >= ps.layers[i].base {
			return ps.layers[i]
		}
	}
	if len(ps.layers) > 0 {
		return ps.layers[0]
	}
	return &layer{}
}

// position converts a global offset to a file, line and column (1-based; columns count bytes).
func (ps *positions) position(off int) Position {
	l := ps.layerAt(off)
	local := off - l.base
	if local > len(l.data) {
		local = len(l.data)
	}
	if local < 0 {
		local = 0
	}
	before := l.data[:local]
	line := 1 + bytes.Count(before, []byte{'\n'})
	col := local + 1
	if nl := bytes.LastIndexByte(before, '\n'); nl >= 0 {
		col = local - nl
	}
	return Position{File: l.file, Line: line, Column: col}
}

// fileOf returns the file that set path (or its nearest ancestor); "" when nothing did.
func (ps *positions) fileOf(path string) string {
	for p := path; ; p = parentPath(p) {
		if off, ok := ps.keys[p]; ok {
			return ps.layerAt(off).file
		}
		if p == "" {
			return ""
		}
	}
}

// keyOffset returns the offset for path, falling back to the nearest ancestor that has one, then to the start of
// the main document.
func (ps *positions) keyOffset(path string) int {
	for p := path; ; p = parentPath(p) {
		if off, ok := ps.keys[p]; ok {
			return off
		}
		if p == "" {
			return ps.mainBase()
		}
	}
}

// mainBase is the offset of the main file's first byte: the last layer that is not spwn.local.yaml, else the last.
func (ps *positions) mainBase() int {
	for i := len(ps.layers) - 1; i >= 0; i-- {
		if !ps.layers[i].local() {
			return ps.layers[i].base
		}
	}
	return 0
}

func (l *layer) local() bool { return strings.HasSuffix(l.file, LocalFileName) }

// templateOffset places the placeholder that starts at byte start of the decoded value at path. It counts the "{{"
// occurrences before start in the decoded value and finds the same occurrence in the layer's bytes from the value's
// start, which works for plain, quoted and block scalars alike. It falls back to the key.
func (ps *positions) templateOffset(path, decoded string, start int) int {
	tok, ok := ps.vals[path]
	if !ok {
		return ps.keyOffset(path)
	}
	n := strings.Count(decoded[:start], "{{")
	raw := string(tok.raw)
	idx := 0
	for i := 0; i <= n; i++ {
		j := strings.Index(raw[idx:], "{{")
		if j < 0 {
			return tok.off
		}
		if i == n {
			return tok.off + idx + j
		}
		idx += j + 2
	}
	return tok.off
}

func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// parentPath strips the last segment ("a.b[2]" -> "a.b", "a.b" -> "a", "a" -> "").
func parentPath(p string) string {
	if strings.HasSuffix(p, "]") {
		if i := strings.LastIndexByte(p, '['); i >= 0 {
			return p[:i]
		}
	}
	if i := strings.LastIndexByte(p, '.'); i >= 0 {
		return p[:i]
	}
	return ""
}
