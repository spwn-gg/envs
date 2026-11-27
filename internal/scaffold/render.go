package scaffold

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

// render writes the draft as YAML. Output depends only on the draft, so the same Compose input gives the same
// bytes (NFR-1). Every guessed line carries a "spwn init:" comment (FR-8).
func render(d *draft) []byte {
	var b bytes.Buffer
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	guess := func(line, comment string) {
		if comment == "" {
			w("%s\n", line)
			return
		}
		w("%s  # spwn init: %s\n", line, comment)
	}

	if d.minimal {
		w("# spwn.yaml drafted by spwn init. No Compose file was found, so this is a skeleton: one placeholder\n")
		w("# service to replace with your own. `spwn check` validates the file; `spwn up` brings the env up.\n")
	} else {
		w("# spwn.yaml drafted by spwn init from %s.\n", strings.Join(d.files, " and "))
		w("# Lines marked \"spwn init:\" are guesses; check them. `spwn check` validates the file, `spwn up` brings the\n")
		w("# env up. The Compose file stays the source of truth for images and settings; spwn only adds per-env ports,\n")
		w("# readiness and forkable volumes on top of it. Every Compose service runs; an entry under services below\n")
		w("# adds spwn's keys to one of them.\n")
	}
	w("\nversion: 1\nname: %s\n", yamlString(d.name))

	if !d.minimal {
		files := make([]string, len(d.files))
		for i, f := range d.files {
			files[i] = yamlString(f)
		}
		w("include: [%s]\n", strings.Join(files, ", "))
	}

	if len(d.services) > 0 {
		w("\nservices:\n")
	}
	for _, s := range d.services {
		guess(fmt.Sprintf("  %s:", s.name), s.headerC)
		if d.minimal {
			guess("    run: sleep 86400", "placeholder that keeps the service up until you replace it")
		}
		switch len(s.ports) {
		case 0:
		case 1:
			guess("    ports: ["+portString(s.ports[0])+"]", s.ports[0].comment)
		default:
			w("    ports:\n")
			for _, p := range s.ports {
				guess("      - "+portString(p), p.comment)
			}
		}
		if s.mount != "" {
			guess("    volumes: ["+yamlString(s.mount)+"]", s.mountC)
		}
		if s.healthcheck != "" {
			guess("    healthcheck: { "+s.healthcheck+" }", s.healthC)
		}
		for _, line := range s.trailer {
			w("    %s\n", line)
		}
	}

	if len(d.volumes) > 0 {
		w("\nvolumes:\n")
	}
	for _, v := range d.volumes {
		guess(fmt.Sprintf("  %s:", v.name), v.headerC)
		guess("    fork: "+yamlString(v.fork), v.forkC)
		if v.url != "" {
			guess("    url: "+yamlString(v.url), v.urlC)
		}
	}

	if len(d.dbVolumes) > 0 {
		list := make([]string, len(d.dbVolumes))
		for i, n := range d.dbVolumes {
			list[i] = yamlString(n)
		}
		first := d.dbVolumes[0]
		owner := ""
		for _, s := range d.services {
			if s.volume == first {
				owner = s.name
			}
		}
		w("\n# spwn init: migrations and seeds cannot be inferred from a Compose file. To start every env, and every\n")
		w("# fork, from a seeded database, add a provision hook that migrates it and a golden snapshot keyed by the\n")
		w("# hook's inputs, then set source: snapshot:seeded on volumes.%s. spwn builds the snapshot once and\n", first)
		w("# rebuilds it only when those inputs change.\n")
		w("#\n")
		w("# hooks:\n")
		w("#   provision:\n")
		w("#     - name: migrate\n")
		w("#       run: make migrate  # runs on the host; a post_start entry on services.%s runs inside the container instead\n", owner)
		w("#       depends_on: [%s]\n", yamlString(owner))
		w("#       inputs: [\"db/migrations/**\"]\n")
		w("#\n")
		w("# snapshots:\n")
		w("#   seeded:\n")
		w("#     volumes: [%s]\n", strings.Join(list, ", "))
		w("#     inputs: [\"db/migrations/**\", \"db/seeds/**\"]\n")
	}
	return b.Bytes()
}

// portString renders a port as the short form "name[:target][/protocol]", always quoted so the colon never reads
// as a key.
func portString(p portDecl) string {
	s := p.name
	if p.container != 0 {
		s += ":" + fmt.Sprint(p.container)
	}
	if p.protocol == "tcp" {
		s += "/tcp"
	}
	return quoteYAML(s)
}

// plainScalar matches strings that read back as the same string when written bare, in block and flow context
// alike: a word start, then letters, digits, and a few safe punctuation marks, never ": " or " #".
var plainScalar = regexp.MustCompile(`^[A-Za-z_/][A-Za-z0-9_./@+=-]*(?: [A-Za-z0-9_./@+=-]+)*$`)

// yamlReserved are the bare words YAML reads as something other than a string.
var yamlReserved = map[string]bool{"true": true, "false": true, "yes": true, "no": true, "on": true, "off": true, "null": true, "y": true, "n": true}

// yamlString writes s as a YAML scalar: bare when that reads back unchanged, else double-quoted.
func yamlString(s string) string {
	if plainScalar.MatchString(s) && !yamlReserved[strings.ToLower(s)] {
		return s
	}
	return quoteYAML(s)
}

// quoteYAML writes s as a double-quoted YAML scalar.
func quoteYAML(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\x%02X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
