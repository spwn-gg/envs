package scaffold

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// render writes the draft as TOML. Output depends only on the draft, so the same Compose input gives the same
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
		w("# spwn.toml drafted by spwn init. No Compose file was found, so this is a skeleton: one placeholder\n")
		w("# service to replace with your own. `spwn check` validates the file; `spwn up` brings the env up.\n")
	} else {
		w("# spwn.toml drafted by spwn init from %s.\n", strings.Join(d.files, " and "))
		w("# Lines marked \"spwn init:\" are guesses; check them. `spwn check` validates the file, `spwn up` brings the\n")
		w("# env up. The Compose file stays the source of truth for images and settings; spwn only adds per-env ports,\n")
		w("# readiness and forkable data on top of it.\n")
	}
	w("\nversion = 1\nname = %s\n", tomlString(d.name))

	if !d.minimal {
		w("\n[compose]\n")
		files := make([]string, len(d.files))
		for i, f := range d.files {
			files[i] = tomlString(f)
		}
		w("files = [%s]\n", strings.Join(files, ", "))
	}

	for _, p := range d.ports {
		w("\n")
		if p.protocol == "tcp" {
			w("[ports.%s]\n", p.name)
			guess(`protocol = "tcp"`, p.comment)
		} else {
			guess(fmt.Sprintf("[ports.%s]", p.name), p.comment)
		}
	}

	for _, s := range d.services {
		w("\n[services.%s]\n", s.name)
		if d.minimal {
			guess(`run = "sleep 86400"`, "placeholder that keeps the service up until you replace it")
		} else {
			w("compose = %s\n", tomlString(s.compose))
			guess(fmt.Sprintf("stage = %s", tomlString(s.stage)), s.stageC)
			if len(s.ports) > 0 {
				parts := make([]string, len(s.ports))
				for i, pm := range s.ports {
					parts[i] = strconv.Itoa(pm.container) + " = " + tomlString(pm.name)
				}
				w("ports = { %s }\n", strings.Join(parts, ", "))
			}
			if s.data != "" {
				w("data = %s\n", tomlString(s.data))
			}
			if s.ready != "" {
				guess("ready = { "+s.ready+" }", s.readyC)
			}
		}
		for _, line := range s.trailer {
			w("%s\n", line)
		}
	}

	for _, e := range d.data {
		w("\n[data.%s]\n", e.name)
		w("kind = \"dir\"\n")
		w("service = %s\n", tomlString(e.service))
		guess("mount = "+tomlString(e.mount), e.mountC)
		guess("fork = "+tomlString(e.fork), e.forkC)
		if e.url != "" {
			guess("url = "+tomlString(e.url), e.urlC)
		}
	}

	if len(d.dbData) > 0 {
		list := make([]string, len(d.dbData))
		for i, n := range d.dbData {
			list[i] = tomlString(n)
		}
		first := d.dbData[0]
		w("\n# spwn init: migrations and seeds cannot be inferred from a Compose file. To start every env, and every\n")
		w("# fork, from a seeded database, add a provision hook that migrates it and a golden snapshot keyed by the\n")
		w("# hook's inputs, then set source = \"snapshot:seeded\" on [data.%s]. spwn builds the snapshot once and\n", first)
		w("# rebuilds it only when those inputs change.\n")
		w("#\n")
		w("# [[hooks.provision]]\n")
		w("# name = \"migrate\"\n")
		w("# run = \"make migrate\"  # runs on the host; use in = %s to run inside the container instead\n", tomlString(d.data[0].service))
		w("# inputs = [\"db/migrations/**\"]\n")
		w("#\n")
		w("# [snapshots.seeded]\n")
		w("# data = [%s]\n", strings.Join(list, ", "))
		w("# inputs = [\"db/migrations/**\", \"db/seeds/**\"]\n")
	}
	return b.Bytes()
}

// tomlString quotes s as a TOML string: a literal string when that needs no escaping, else a basic string.
func tomlString(s string) string {
	if !strings.ContainsAny(s, "'\n\r\t") && strings.ContainsAny(s, `"\`) {
		return "'" + s + "'"
	}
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
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
