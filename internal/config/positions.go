package config

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2/unstable"
)

// positions maps dotted key paths in one TOML document to byte offsets. Paths use the same format as diagnostics:
// "services.api.ready.http", "hooks.create[0].run", "services.worker.depends_on[1]".
type positions struct {
	data []byte
	// keys holds the offset of the first key token that introduced each path, or of the element for array items.
	keys map[string]int
	// vals holds the raw token of each scalar value, for placing template errors inside a string.
	vals map[string]valueToken
}

type valueToken struct {
	off int
	raw []byte
}

// indexPositions walks data with the go-toml AST parser. It must only be called on a document that already decoded
// without error; a parse error simply stops the walk.
func indexPositions(data []byte) *positions {
	ps := &positions{data: data, keys: map[string]int{}, vals: map[string]valueToken{}}
	var p unstable.Parser
	p.Reset(data)
	prefix := ""
	counts := map[string]int{}    // array-of-tables base path -> elements seen
	latest := map[string]string{} // array-of-tables base path -> path of its last element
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
					ps.record(path, off)
					indexed := path + "[" + strconv.Itoa(counts[path]) + "]"
					counts[path]++
					latest[path] = indexed
					path = indexed
				}
				ps.record(path, off)
				if l, ok := latest[path]; ok && !last {
					path = l
				}
			}
			prefix = path
		case unstable.KeyValue:
			ps.keyValue(prefix, e)
		}
	}
	return ps
}

func (ps *positions) keyValue(prefix string, kv *unstable.Node) {
	path := prefix
	it := kv.Key()
	for it.Next() {
		k := it.Node()
		path = joinPath(path, string(k.Data))
		ps.record(path, int(k.Raw.Offset))
	}
	ps.value(path, kv.Value())
}

func (ps *positions) value(path string, v *unstable.Node) {
	switch v.Kind {
	case unstable.InlineTable:
		it := v.Children()
		for it.Next() {
			if c := it.Node(); c.Kind == unstable.KeyValue {
				ps.keyValue(path, c)
			}
		}
	case unstable.Array:
		i := 0
		it := v.Children()
		for it.Next() {
			c := it.Node()
			if c.Kind == unstable.Comment {
				continue
			}
			ep := path + "[" + strconv.Itoa(i) + "]"
			if c.Raw.Length > 0 {
				ps.record(ep, int(c.Raw.Offset))
			} else if off, ok := ps.keys[path]; ok {
				ps.record(ep, off)
			}
			ps.value(ep, c)
			i++
		}
	default:
		if v.Raw.Length > 0 {
			off := int(v.Raw.Offset)
			ps.vals[path] = valueToken{off: off, raw: ps.data[off : off+int(v.Raw.Length)]}
		}
	}
}

func (ps *positions) record(path string, off int) {
	if _, ok := ps.keys[path]; !ok {
		ps.keys[path] = off
	}
}

// lineCol converts a byte offset to a 1-based line and column (columns count bytes, as go-toml does).
func (ps *positions) lineCol(off int) (int, int) {
	if off > len(ps.data) {
		off = len(ps.data)
	}
	before := ps.data[:off]
	line := 1 + bytes.Count(before, []byte{'\n'})
	col := off + 1
	if nl := bytes.LastIndexByte(before, '\n'); nl >= 0 {
		col = off - nl
	}
	return line, col
}

// keyOffset returns the offset for path, falling back to the nearest ancestor that has one, then to the start of
// the document.
func (ps *positions) keyOffset(path string) int {
	for p := path; ; p = parentPath(p) {
		if off, ok := ps.keys[p]; ok {
			return off
		}
		if p == "" {
			return 0
		}
	}
}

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
