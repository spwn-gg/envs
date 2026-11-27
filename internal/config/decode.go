package config

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spwn-gg/envs/internal/compose"
)

// decoder collects diagnostics for one merged document. file is the main spwn.yaml; pos knows every layer.
type decoder struct {
	file  string
	pos   *positions
	diags []Diagnostic
	// raw is the decoded document, for diagnostics that look across tables.
	raw map[string]any
	// profiles are the selected profiles (LoadOptions.Profiles).
	profiles []string
	// explicit records list keys the file set itself (snapshots.<n>.volumes, snapshots.<n>.services,
	// agent.exec_services), as opposed to defaults the decoder computed, so applyProfiles can recompute defaults.
	explicit map[string]bool
	// compose is the project the file's Compose includes load into (PRD 010); nil when there are none.
	// composeInclude is the key of the include entry that brought it in, where diagnostics about a Compose service
	// with no table of its own are placed. composeDeps records the depends_on entries copied from the Compose file,
	// which applyProfiles drops quietly when they name an unselected service.
	compose        *compose.Project
	composeInclude string
	composeDeps    map[string]map[string]bool
	// unownedReported names the volumes whose missing owner decodeCompose already reported.
	unownedReported map[string]bool
}

func (d *decoder) position(off int) Position {
	return d.pos.position(off)
}

// setInMain reports whether path was set by the main file rather than an included base or spwn.local.yaml.
func (d *decoder) setInMain(path string) bool {
	f := d.pos.fileOf(path)
	return f == "" || f == d.file
}

// at returns the position of path's key, or of its nearest ancestor.
func (d *decoder) at(path string) Position {
	return d.position(d.pos.keyOffset(path))
}

func (d *decoder) add(sev Severity, key string, pos Position, format string, args ...any) {
	d.diags = append(d.diags, Diagnostic{Severity: sev, Key: key, Message: fmt.Sprintf(format, args...), Position: pos})
}

// errorf reports an error about key, placed at key's position.
func (d *decoder) errorf(key, format string, args ...any) {
	d.add(SeverityError, key, d.at(key), format, args...)
}

// errorAt reports an error about key, placed at the position of another path (such as one list element).
func (d *decoder) errorAt(key, posPath, format string, args ...any) {
	d.add(SeverityError, key, d.at(posPath), format, args...)
}

func (d *decoder) warnf(key, format string, args ...any) {
	d.add(SeverityWarning, key, d.at(key), format, args...)
}

// tbl reads one mapping. Every accessor declares its key as known, whether or not it is present, so finish can
// report the keys nobody asked for.
type tbl struct {
	d     *decoder
	path  string
	m     map[string]any
	known map[string]bool
	order []string
}

// table wraps v, which must be a mapping or nil (a key with no value). Anything else is reported and treated as empty.
func (d *decoder) table(path string, v any) *tbl {
	t := &tbl{d: d, path: path, known: map[string]bool{}}
	switch m := v.(type) {
	case nil:
	case map[string]any:
		t.m = m
	default:
		d.errorf(path, "must be a mapping, got %s", typeName(v))
	}
	return t
}

func (t *tbl) key(k string) string { return joinPath(t.path, k) }

func (t *tbl) declare(k string) (any, bool) {
	if !t.known[k] {
		t.known[k] = true
		t.order = append(t.order, k)
	}
	v, ok := t.m[k]
	if v == nil {
		// A key with no value (`redisdata:`) is the same as no key: the YAML spelling of an empty table (PRD 017 FR-5).
		return nil, false
	}
	return v, ok
}

func (t *tbl) has(k string) bool {
	_, ok := t.declare(k)
	return ok
}

// require reports a missing key at the table's own position.
func (t *tbl) require(k string) bool {
	if t.has(k) {
		return true
	}
	t.d.errorAt(t.key(k), t.path, "is required")
	return false
}

func (t *tbl) str(k, def string) string {
	v, ok := t.declare(k)
	if !ok {
		return def
	}
	s, isStr := v.(string)
	if !isStr {
		t.d.errorf(t.key(k), "must be a string, got %s", typeName(v))
		return def
	}
	return s
}

func (t *tbl) enum(k, def string, allowed ...string) string {
	v, ok := t.declare(k)
	if !ok {
		return def
	}
	s, isStr := v.(string)
	if !isStr {
		t.d.errorf(t.key(k), "must be one of %s, got %s", quoteList(allowed), typeName(v))
		return def
	}
	for _, a := range allowed {
		if s == a {
			return s
		}
	}
	t.d.errorf(t.key(k), "must be one of %s; got %q%s", quoteList(allowed), s, suggest(s, allowed))
	return def
}

func (t *tbl) integer(k string, def, min, max int) int {
	v, ok := t.declare(k)
	if !ok {
		return def
	}
	n, isInt := v.(int64)
	if !isInt {
		t.d.errorf(t.key(k), "must be an integer, got %s", typeName(v))
		return def
	}
	if n < int64(min) || n > int64(max) {
		t.d.errorf(t.key(k), "must be between %d and %d, got %d", min, max, n)
		return def
	}
	return int(n)
}

func (t *tbl) boolean(k string, def bool) bool {
	v, ok := t.declare(k)
	if !ok {
		return def
	}
	b, isBool := v.(bool)
	if !isBool {
		t.d.errorf(t.key(k), "must be true or false, got %s", typeName(v))
		return def
	}
	return b
}

func (t *tbl) number(k string) float64 {
	v, ok := t.declare(k)
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case int64:
		if n > 0 {
			return float64(n)
		}
	case float64:
		if n > 0 && !math.IsInf(n, 0) && !math.IsNaN(n) {
			return n
		}
	default:
		t.d.errorf(t.key(k), "must be a number, got %s", typeName(v))
		return 0
	}
	t.d.errorf(t.key(k), "must be greater than zero")
	return 0
}

func (t *tbl) duration(k string, def time.Duration) time.Duration {
	v, ok := t.declare(k)
	if !ok {
		return def
	}
	s, isStr := v.(string)
	if !isStr {
		t.d.errorf(t.key(k), `must be a duration string such as "10s", "5m" or "7d", got %s`, typeName(v))
		return def
	}
	dur, err := parseDuration(s)
	if err != nil {
		t.d.errorf(t.key(k), `must be a duration such as "10s", "5m" or "7d"; got %q`, s)
		return def
	}
	if dur <= 0 {
		t.d.errorf(t.key(k), "must be greater than zero, got %q", s)
		return def
	}
	return dur
}

var daysRE = regexp.MustCompile(`^(\d+(?:\.\d+)?)d(.*)$`)

// parseDuration accepts Go durations plus a leading day count: "7d", "1d12h".
func parseDuration(s string) (time.Duration, error) {
	if m := daysRE.FindStringSubmatch(s); m != nil {
		days, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return 0, err
		}
		total := time.Duration(days * float64(24*time.Hour))
		if m[2] != "" {
			rest, err := time.ParseDuration(m[2])
			if err != nil {
				return 0, err
			}
			total += rest
		}
		return total, nil
	}
	return time.ParseDuration(s)
}

func (t *tbl) list(k string) []string {
	v, ok := t.declare(k)
	if !ok {
		return nil
	}
	arr, isArr := v.([]any)
	if !isArr {
		t.d.errorf(t.key(k), "must be a list of strings, got %s", typeName(v))
		return nil
	}
	out := make([]string, 0, len(arr))
	for i, e := range arr {
		s, isStr := e.(string)
		if !isStr {
			t.d.errorAt(t.key(k), elem(t.key(k), i), "element %d must be a string, got %s", i, typeName(e))
			continue
		}
		out = append(out, s)
	}
	return out
}

func (t *tbl) strMap(k string) map[string]string {
	v, ok := t.declare(k)
	if !ok {
		return map[string]string{}
	}
	m, isMap := v.(map[string]any)
	if !isMap {
		t.d.errorf(t.key(k), "must be a mapping of strings, got %s", typeName(v))
		return map[string]string{}
	}
	out := make(map[string]string, len(m))
	for name, e := range m {
		s, isStr := e.(string)
		if !isStr {
			t.d.errorf(joinPath(t.key(k), name), "must be a string, got %s", typeName(e))
			continue
		}
		out[name] = s
	}
	return out
}

func (t *tbl) sub(k string) *tbl {
	v, _ := t.declare(k)
	return t.d.table(t.key(k), v)
}

// entries returns the mapping's keys in declaration order (by position in the file), declaring them all.
func (t *tbl) entries() []string {
	names := make([]string, 0, len(t.m))
	for n := range t.m {
		names = append(names, n)
		t.declare(n)
	}
	t.d.sortByPosition(t.path, names)
	return names
}

func (d *decoder) sortByPosition(parent string, names []string) {
	sort.SliceStable(names, func(i, j int) bool {
		oi, iok := d.pos.keys[joinPath(parent, names[i])]
		oj, jok := d.pos.keys[joinPath(parent, names[j])]
		switch {
		case iok && jok:
			return oi < oj
		case iok != jok:
			return iok
		default:
			return names[i] < names[j]
		}
	})
}

// finish reports every key of the mapping that no accessor declared.
func (t *tbl) finish() {
	var unknown []string
	for k := range t.m {
		if !t.known[k] {
			unknown = append(unknown, k)
		}
	}
	t.d.sortByPosition(t.path, unknown)
	for _, k := range unknown {
		where := "here"
		if t.path != "" {
			where = "in " + t.path
		}
		t.d.errorf(t.key(k), "unknown key %q %s%s", k, where, suggest(k, t.order))
	}
}

func elem(path string, i int) string { return path + "[" + strconv.Itoa(i) + "]" }

func typeName(v any) string {
	switch v.(type) {
	case string:
		return "a string"
	case int64:
		return "an integer"
	case float64:
		return "a float"
	case bool:
		return "a boolean"
	case []any:
		return "a list"
	case map[string]any:
		return "a mapping"
	case nil:
		return "nothing"
	default:
		return "a date or time"
	}
}

func quoteList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = strconv.Quote(x)
	}
	return strings.Join(q, ", ")
}

// suggest returns ` (did you mean "x"?)` for the closest candidate within edit distance 2, or "".
func suggest(s string, candidates []string) string {
	best, bestDist := "", 3
	for _, c := range candidates {
		if c == s {
			continue
		}
		if dist := editDistance(strings.ToLower(s), strings.ToLower(c)); dist < bestDist || (dist == bestDist && best != "" && c < best) {
			best, bestDist = c, dist
		}
	}
	if best == "" {
		return ""
	}
	return fmt.Sprintf(" (did you mean %q?)", best)
}

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
