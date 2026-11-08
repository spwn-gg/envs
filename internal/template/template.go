package template

import (
	"fmt"
	"strconv"
	"strings"
)

// Expr is one name placeholder in a string. Start and End are the byte offsets
// of the whole placeholder, from the first "{" to just past the last "}".
type Expr struct {
	Name       string
	Start, End int
}

// SyntaxError reports a malformed placeholder. Offset is the byte offset of
// its opening "{{".
type SyntaxError struct {
	Offset int
	Msg    string
}

// Error implements error.
func (e *SyntaxError) Error() string {
	return "malformed template: " + e.Msg
}

// UnknownNameError reports a placeholder whose name has no value.
type UnknownNameError struct {
	Name string
}

// Error implements error.
func (e *UnknownNameError) Error() string {
	return fmt.Sprintf("unknown template name %q", e.Name)
}

type token struct {
	expr    Expr
	literal string
	isLit   bool
}

// Parse returns the name placeholders in s, in order. String literals such as
// {{ "{{" }} are syntax-checked but not returned. A string with no "{{" has no
// placeholders. Errors are *SyntaxError.
func Parse(s string) ([]Expr, error) {
	toks, err := scan(s)
	if err != nil {
		return nil, err
	}
	var out []Expr
	for _, t := range toks {
		if !t.isLit {
			out = append(out, t.expr)
		}
	}
	return out, nil
}

// Render substitutes every placeholder in s. vars is keyed by dotted name, such
// as "ports.api" or "services.redis.host". A name missing from vars is an
// *UnknownNameError; s is returned unchanged when it has no "{{".
func Render(s string, vars map[string]string) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	toks, err := scan(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	last := 0
	for _, t := range toks {
		b.WriteString(s[last:t.expr.Start])
		if t.isLit {
			b.WriteString(t.literal)
		} else {
			v, ok := vars[t.expr.Name]
			if !ok {
				return "", &UnknownNameError{Name: t.expr.Name}
			}
			b.WriteString(v)
		}
		last = t.expr.End
	}
	b.WriteString(s[last:])
	return b.String(), nil
}

func scan(s string) ([]token, error) {
	var toks []token
	i := 0
	for {
		j := strings.Index(s[i:], "{{")
		if j < 0 {
			return toks, nil
		}
		start := i + j
		k := skipSpaces(s, start+2)
		if k < len(s) && s[k] == '"' {
			q, err := quotedEnd(s, k)
			if err != nil {
				return nil, &SyntaxError{Offset: start, Msg: err.Error()}
			}
			lit, err := strconv.Unquote(s[k:q])
			if err != nil {
				return nil, &SyntaxError{Offset: start, Msg: fmt.Sprintf("bad string literal %s", s[k:q])}
			}
			e := skipSpaces(s, q)
			if !strings.HasPrefix(s[e:], "}}") {
				return nil, &SyntaxError{Offset: start, Msg: `expected "}}" after string literal`}
			}
			toks = append(toks, token{expr: Expr{Start: start, End: e + 2}, literal: lit, isLit: true})
			i = e + 2
			continue
		}
		c := strings.Index(s[start+2:], "}}")
		if c < 0 {
			return nil, &SyntaxError{Offset: start, Msg: `unclosed "{{"`}
		}
		end := start + 2 + c + 2
		inner := strings.TrimSpace(s[start+2 : end-2])
		switch {
		case inner == "":
			return nil, &SyntaxError{Offset: start, Msg: `empty "{{ }}"`}
		case !ValidName(inner):
			return nil, &SyntaxError{Offset: start, Msg: fmt.Sprintf("%q is not a name such as ports.api", inner)}
		}
		toks = append(toks, token{expr: Expr{Name: inner, Start: start, End: end}})
		i = end
	}
}

func skipSpaces(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// quotedEnd returns the offset just past the closing quote of the
// double-quoted literal starting at s[k].
func quotedEnd(s string, k int) (int, error) {
	for i := k + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("unterminated string literal")
}

// ValidName reports whether name is a dotted placeholder name: segments of
// letters, digits, "_" and "-", the first starting with a letter or "_".
func ValidName(name string) bool {
	if name == "" {
		return false
	}
	for i, seg := range strings.Split(name, ".") {
		if seg == "" {
			return false
		}
		for j, r := range seg {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_':
			case r >= '0' && r <= '9', r == '-':
				if i == 0 && j == 0 {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}
