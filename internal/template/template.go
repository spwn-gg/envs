package template

import "github.com/spwn-gg/envs/internal/spwnerr"

// Context holds the values placeholders resolve against, keyed by namespace
// and then by key, so {{ ports.api }} reads Context["ports"]["api"].
type Context map[string]map[string]string

// Render substitutes every {{ ns.key }} in s from ctx. It fails on an unknown
// namespace or key and on malformed placeholder syntax.
func Render(ctx Context, s string) (string, error) {
	return "", spwnerr.NotImplemented("template.Render")
}

// Validate checks the placeholder syntax of s and that every reference names
// a namespace and key present in known, without rendering. Values in known
// are ignored; only the key set matters.
func Validate(s string, known Context) error {
	return spwnerr.NotImplemented("template.Validate")
}
