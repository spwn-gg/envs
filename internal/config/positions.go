package config

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2/unstable"
)

// positions maps dotted key paths of the merged document to where they were set, across every layer (included
// bases, the main file, spwn.local.toml). Paths use the same format as diagnostics: "services.api.healthcheck.http",
// "hooks.create[0].run", "services.worker.depends_on[1]". Offsets are global: each layer's bytes start at its base,
// so one integer names a file and a place in it (design §9: the side table that lets a diagnostic name the layer
// that set a value).
type positions struct {
	layers []*layer
	// keys holds the offset of the key token that introduced each path in the layer that set it last, or of the
	// element for array items.
	keys map[string]int
	// vals holds the raw token of each scalar value, for placing template errors inside a string.
	vals map[string]valueToken
}

// layer is one file of the merged document.
type layer struct {
	file string
	base int
	data []byte
}

type valueToken struct {
	off int
	raw []byte
}

func newPositions() *positions {
	return &positions{keys: map[string]int{}, vals: map[string]valueToken{}}
}

// indexPositions indexes a single document, as the layered loader does for each layer.
func indexPositions(file string, data []byte) *positions {
	ps := newPositions()
	ps.addLayer(file, data, nil)
	return ps
}

// addLayer walks data with the go-toml AST parser and records its keys over the earlier layers', so the last
// layer that set a key owns its position. arrayBase, when set, returns how many elements the merged document
// already holds at an array path this layer appends to, so the layer's elements get their merged indices. The
// document must already have decoded without error; a parse error simply stops the walk.
func (ps *positions) addLayer(file string, data []byte, arrayBase func(path string) int) {
	l := &layer{file: file, data: data}
	if n := len(ps.layers); n > 0 {
		prev := ps.layers[n-1]
		l.base = prev.base + len(prev.data) + 1
	}
	ps.layers = append(ps.layers, l)
	if arrayBase == nil {
		arrayBase = func(string) int { return 0 }
	}
	w := &layerWalk{ps: ps, l: l, keys: map[string]int{}, arrayBase: arrayBase, counts: map[string]int{}, latest: map[string]string{}}
	var p unstable.Parser
	p.Reset(data)
	prefix := ""
	for p.NextExpression() {
		e := p.Expression()
		switch e.Kind {
		case unstable.Table, unstable.ArrayTable:
			var parts []*unstable.Node
			it := e.Key()
			for it.Next() {
				parts = append(parts, it.Node())
			}
			path := ""
			for i, k := range parts {
				path = joinPath(path, string(k.Data))
				off := int(k.Raw.Offset)
				last := i == len(parts)-1
				if last && e.Kind == unstable.ArrayTable {
					w.record(path, off)
					indexed := path + "[" + strconv.Itoa(w.count(path)) + "]"
					w.counts[path]++
					w.latest[path] = indexed
					path = indexed
				}
				w.record(path, off)
				if l, ok := w.latest[path]; ok && !last {
					path = l
				}
			}
			prefix = path
		case unstable.KeyValue:
			w.keyValue(prefix, e)
		}
	}
	for path, off := range w.keys {
		ps.keys[path] = off
	}
}

// layerWalk indexes one layer; keys are collected first-wins within the layer and then override earlier layers.
type layerWalk struct {
	ps        *positions
	l         *layer
	keys      map[string]int
	arrayBase func(path string) int
	counts    map[string]int    // array-of-tables base path -> elements seen in this layer
	latest    map[string]string // array-of-tables base path -> path of its last element
}

// count is the merged index of the next element of the array at path.
func (w *layerWalk) count(path string) int {
	return w.arrayBase(path) + w.counts[path]
}

func (w *layerWalk) record(path string, off int) {
	if _, ok := w.keys[path]; !ok {
		w.keys[path] = w.l.base + off
	}
}

func (w *layerWalk) keyValue(prefix string, kv *unstable.Node) {
	path := prefix
	it := kv.Key()
	for it.Next() {
		k := it.Node()
		path = joinPath(path, string(k.Data))
		w.record(path, int(k.Raw.Offset))
	}
	w.value(path, kv.Value())
}

func (w *layerWalk) value(path string, v *unstable.Node) {
	switch v.Kind {
	case unstable.InlineTable:
		it := v.Children()
		for it.Next() {
			if c := it.Node(); c.Kind == unstable.KeyValue {
				w.keyValue(path, c)
			}
		}
	case unstable.Array:
		i := w.arrayBase(path)
		it := v.Children()
		for it.Next() {
			c := it.Node()
			if c.Kind == unstable.Comment {
				continue
			}
			ep := path + "[" + strconv.Itoa(i) + "]"
			if c.Raw.Length > 0 {
				w.record(ep, int(c.Raw.Offset))
			} else if off, ok := w.keys[path]; ok {
				w.keys[ep] = off
			}
			w.value(ep, c)
			i++
		}
	default:
		if v.Raw.Length > 0 {
			off := int(v.Raw.Offset)
			w.ps.vals[path] = valueToken{off: w.l.base + off, raw: w.l.data[off : off+int(v.Raw.Length)]}
		}
	}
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

// position converts a global offset to a file, line and column (1-based; columns count bytes, as go-toml does).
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

// mainBase is the offset of the main file's first byte: the last layer that is not spwn.local.toml, else the last.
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
// occurrences before start in the decoded value and finds the same occurrence in the raw token, which survives
// escapes and multi-line strings. It falls back to the key.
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
