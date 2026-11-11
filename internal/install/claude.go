package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// HookEntry is one Claude Code hook spwn registers (design §8.1, PRD 013 FR-8, FR-15).
type HookEntry struct {
	Event   string
	Matcher string
	// Command is what runs; its first two words ("spwn up") identify spwn's own entry when it is updated.
	Command string
}

// ClaudeCodeHooks are the hooks `spwn install` registers for Claude Code. SessionStart passes --no-wait, so with
// the env lock on a session starts at once and its agent waits for the lock itself; with the lock off the flag
// changes nothing. SessionEnd gives the lock back without blocking the 1.5 s hook budget (PRD 013 FR-8, FR-15).
func ClaudeCodeHooks() []HookEntry {
	return []HookEntry{
		{Event: "SessionStart", Matcher: "startup|resume", Command: "spwn up --no-wait --json"},
		{Event: "SessionEnd", Command: "spwn unlock --json --detach"},
	}
}

// WorktreeHooks are the worktree hooks design §8.1 calls for, with --no-wait on creation (FR-8). They are not
// registered yet: Claude Code's WorktreeCreate replaces its own worktree creation, and `spwn worktree create` does
// not exist until R11, so registering them now would break `claude --worktree`.
func WorktreeHooks() []HookEntry {
	return []HookEntry{
		{Event: "WorktreeCreate", Command: "spwn worktree create --no-wait"},
		{Event: "WorktreeRemove", Command: "spwn worktree remove"},
	}
}

// MergeClaudeSettings adds or updates spwn's hook entries in the contents of a Claude Code settings file and
// returns the new contents and whether anything changed. Every other key, event and hook is kept in its order;
// an existing spwn entry (same event, same first two words) is updated in place, so running it twice is a no-op.
// The output is indented with two spaces.
func MergeClaudeSettings(existing []byte) ([]byte, bool, error) {
	return mergeHooks(existing, ClaudeCodeHooks())
}

func mergeHooks(existing []byte, entries []HookEntry) ([]byte, bool, error) {
	root := &object{}
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := json.Unmarshal(existing, root); err != nil {
			return nil, false, fmt.Errorf("reading Claude Code settings: %w", err)
		}
	}
	hooks := &object{}
	if raw, ok := root.get("hooks"); ok {
		if err := json.Unmarshal(raw, hooks); err != nil {
			return nil, false, fmt.Errorf("reading Claude Code settings: hooks: %w", err)
		}
	}
	changed := false
	for _, h := range entries {
		var groups []hookGroup
		if raw, ok := hooks.get(h.Event); ok {
			if err := json.Unmarshal(raw, &groups); err != nil {
				return nil, false, fmt.Errorf("reading Claude Code settings: hooks.%s: %w", h.Event, err)
			}
		}
		if mergeHook(&groups, h) {
			changed = true
			b, err := json.Marshal(groups)
			if err != nil {
				return nil, false, err
			}
			hooks.set(h.Event, b)
		}
	}
	if !changed {
		return existing, false, nil
	}
	hb, err := json.Marshal(hooks)
	if err != nil {
		return nil, false, err
	}
	root.set("hooks", hb)
	return indent(root)
}

// indent encodes o with two-space indentation and a trailing newline.
func indent(o *object) ([]byte, bool, error) {
	flat, err := json.Marshal(o)
	if err != nil {
		return nil, false, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, flat, "", "  "); err != nil {
		return nil, false, err
	}
	out.WriteByte('\n')
	return out.Bytes(), true, nil
}

// hookGroup is one matcher group of an event. Unknown fields are kept.
type hookGroup struct {
	Matcher string                       `json:"matcher,omitempty"`
	Hooks   []map[string]json.RawMessage `json:"hooks"`
	Extra   map[string]json.RawMessage   `json:"-"`
}

func (g *hookGroup) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if raw, ok := m["matcher"]; ok {
		if err := json.Unmarshal(raw, &g.Matcher); err != nil {
			return err
		}
		delete(m, "matcher")
	}
	if raw, ok := m["hooks"]; ok {
		if err := json.Unmarshal(raw, &g.Hooks); err != nil {
			return err
		}
		delete(m, "hooks")
	}
	g.Extra = m
	return nil
}

func (g hookGroup) MarshalJSON() ([]byte, error) {
	m := map[string]any{"hooks": g.Hooks}
	if g.Matcher != "" {
		m["matcher"] = g.Matcher
	}
	for k, v := range g.Extra {
		m[k] = v
	}
	return json.Marshal(m)
}

// mergeHook puts h into groups, updating spwn's existing entry if there is one. It reports whether anything changed.
func mergeHook(groups *[]hookGroup, h HookEntry) bool {
	key := strings.Join(strings.Fields(h.Command)[:2], " ")
	for gi := range *groups {
		g := &(*groups)[gi]
		for hi, hook := range g.Hooks {
			var cmd string
			if raw, ok := hook["command"]; !ok || json.Unmarshal(raw, &cmd) != nil {
				continue
			}
			f := strings.Fields(cmd)
			if len(f) < 2 || strings.Join(f[:2], " ") != key {
				continue
			}
			if cmd == h.Command && g.Matcher == h.Matcher {
				return false
			}
			b, _ := json.Marshal(h.Command)
			g.Hooks[hi]["command"] = b
			g.Matcher = h.Matcher
			return true
		}
	}
	typ, _ := json.Marshal("command")
	cmd, _ := json.Marshal(h.Command)
	*groups = append(*groups, hookGroup{Matcher: h.Matcher, Hooks: []map[string]json.RawMessage{{"type": typ, "command": cmd}}})
	return true
}

// object is a JSON object that keeps its keys in order.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

func (o *object) get(k string) (json.RawMessage, bool) {
	v, ok := o.vals[k]
	return v, ok
}

func (o *object) set(k string, v json.RawMessage) {
	if o.vals == nil {
		o.vals = map[string]json.RawMessage{}
	}
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func (o *object) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return errors.New("not a JSON object")
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		k, ok := tok.(string)
		if !ok {
			return errors.New("bad object key")
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return err
		}
		o.set(k, v)
	}
	if _, err := dec.Token(); err != nil && err != io.EOF {
		return err
	}
	return nil
}

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		b.Write(o.vals[k])
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}
