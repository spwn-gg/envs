package scaffold

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
)

var update = flag.Bool("update", false, "rewrite golden files")

// fixtureDir copies testdata/<name> (or another source) into a temp directory named <name>, so the project name
// compose-go derives from the directory is stable.
func fixtureDir(t *testing.T, src, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	return dir
}

var goldenCases = []struct {
	name string
	src  string
}{
	{"goapi", "testdata/goapi"},
	{"nodemysql", "testdata/nodemysql"},
	{"extends", "testdata/extends"},
	{"noports", "testdata/noports"},
	{"compose-world", "../../testdata/compose-world"},
	{"minimal", ""},
}

func TestDraftGolden(t *testing.T) {
	// No docker on PATH and a fixed environment: init needs neither (NFR-2) and must not depend on the caller's env.
	t.Setenv("PATH", t.TempDir())
	for _, tc := range goldenCases {
		t.Run(tc.name, func(t *testing.T) {
			var dir string
			if tc.src == "" {
				dir = filepath.Join(t.TempDir(), "Empty Repo")
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				dir = fixtureDir(t, tc.src, tc.name)
			}
			opts := Options{ProjectDir: dir, GOOS: "linux", Env: []string{}}
			res, err := Draft(context.Background(), opts)
			if err != nil {
				t.Fatalf("Draft: %v", err)
			}
			// Deterministic: a second run gives identical bytes (NFR-1).
			again, err := Draft(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(res.YAML, again.YAML) {
				t.Fatalf("two runs differ:\n%s\n---\n%s", res.YAML, again.YAML)
			}
			// The draft passes the same loader as spwn check (FR-9).
			if _, diags, err := config.LoadBytes(context.Background(), filepath.Join(dir, "spwn.yaml"), res.YAML, config.LoadOptions{Environ: []string{}}); err != nil || config.HasErrors(diags) {
				t.Fatalf("draft does not pass check: %v %v\n%s", err, diags, res.YAML)
			}
			got := string(res.YAML) + "\n--- notes ---\n" + strings.Join(res.Notes, "\n") + "\n"
			got = strings.ReplaceAll(got, dir, "<dir>")
			golden := filepath.Join("testdata", tc.name+".golden")
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("reading golden (run with -update to create): %v", err)
			}
			if got != string(want) {
				t.Errorf("draft differs from %s:\n%s", golden, got)
			}
		})
	}
}

func TestDraftDetails(t *testing.T) {
	dir := fixtureDir(t, "testdata/goapi", "orders")
	res, err := Draft(context.Background(), Options{ProjectDir: dir, GOOS: "darwin", Env: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != "orders" {
		t.Errorf("name = %q, want the directory name", res.Name)
	}
	if got := strings.Join(res.Files, ","); got != "docker-compose.yml" {
		t.Errorf("files = %q", got)
	}
	var names []string
	for _, s := range res.Services {
		names = append(names, s.Name)
	}
	if got := strings.Join(names, ","); got != "postgres,redis,api,worker" {
		t.Errorf("services = %q, want Compose order", got)
	}
	var ports []string
	for _, p := range res.Ports {
		ports = append(ports, p.Name)
	}
	if got := strings.Join(ports, ","); got != "pg,redis,api-8080,api-9090" {
		t.Errorf("ports = %q", got)
	}
	yaml := string(res.YAML)
	for _, want := range []string{
		`include: [docker-compose.yml]`,
		`ports: ["pg:5432/tcp"]`,
		`url: "postgres://app:devpass@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable"`,
		"\n  redisdata:",
		`fork: empty`,
		"\n# snapshots:\n#   seeded:\n",
		`#       depends_on: [postgres]`,
		`# TODO secrets: STRIPE_KEY is not copied`,
	} {
		if !strings.Contains(yaml, want) {
			t.Errorf("draft lacks %q:\n%s", want, yaml)
		}
	}
	if strings.Contains(yaml, "sk_test_123") || strings.Contains(yaml, "xyz") {
		t.Errorf("draft copied a secret value:\n%s", yaml)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "macOS") {
		t.Errorf("no macOS note (FR-11): %q", res.Notes)
	}
}

func TestDraftExplicitFilesAndErrors(t *testing.T) {
	dir := fixtureDir(t, "testdata/goapi", "orders")
	if err := os.Rename(filepath.Join(dir, "docker-compose.yml"), filepath.Join(dir, "stack.yml")); err != nil {
		t.Fatal(err)
	}
	t.Run("explicit file", func(t *testing.T) {
		res, err := Draft(context.Background(), Options{ProjectDir: dir, ComposeFiles: []string{"stack.yml"}, Env: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(res.YAML), `include: [stack.yml]`) {
			t.Errorf("draft does not list stack.yml:\n%s", res.YAML)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		if _, err := Draft(context.Background(), Options{ProjectDir: dir, ComposeFiles: []string{"nope.yml"}, Env: []string{}}); err == nil {
			t.Fatal("want an error for a missing --compose file")
		}
	})
	t.Run("broken yaml", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(dir, "bad.yml"), []byte("services:\n  api:\n    image: [\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Draft(context.Background(), Options{ProjectDir: dir, ComposeFiles: []string{"bad.yml"}, Env: []string{}}); err == nil || !strings.Contains(err.Error(), "bad.yml") {
			t.Fatalf("err = %v, want one naming bad.yml", err)
		}
	})
}

func TestDraftThirtyServicesUnderASecond(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "big")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("services:\n")
	for i := 0; i < 30; i++ {
		img := "ghcr.io/acme/svc:latest"
		if i%5 == 0 {
			img = "postgres:16"
		}
		b.WriteString("  svc" + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('0'+i/26)) + ":\n    image: " + img + "\n    ports:\n      - \"" + itoa(8000+i) + ":" + itoa(8000+i) + "\"\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res, err := Draft(context.Background(), Options{ProjectDir: dir, Env: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("Draft took %v, want under a second (NFR-3)", d)
	}
	if len(res.Services) != 30 {
		t.Errorf("services = %d, want 30", len(res.Services))
	}
}

func itoa(i int) string {
	return strings.TrimSpace(strings.Join([]string{string(rune('0' + i/1000%10)), string(rune('0' + i/100%10)), string(rune('0' + i/10%10)), string(rune('0' + i%10))}, ""))
}

// yamlString writes a scalar bare only when YAML reads it back as the same string; anything with a colon, a hash,
// a quote, a leading brace or digit, or a word YAML 1.1 reads as a boolean or null is double-quoted.
func TestYAMLString(t *testing.T) {
	cases := map[string]string{
		"plain":            `plain`,
		"two words":        `two words`,
		"db/migrations":    `db/migrations`,
		"ghcr.io/acme/svc": `ghcr.io/acme/svc`,
		"postgres:17":      `"postgres:17"`,
		"pg:5432/tcp":      `"pg:5432/tcp"`,
		"a: b":             `"a: b"`,
		"a #b":             `"a #b"`,
		`say "hi"`:         `"say \"hi\""`,
		"it's":             `"it's"`,
		"tab\tnew\nline":   `"tab\tnew\nline"`,
		`back\slash`:       `"back\\slash"`,
		"{{ ports.pg }}":   `"{{ ports.pg }}"`,
		"postgres://u:p@h:{{ ports.pg }}/d?sslmode=disable": `"postgres://u:p@h:{{ ports.pg }}/d?sslmode=disable"`,
		"yes":    `"yes"`,
		"No":     `"No"`,
		"on":     `"on"`,
		"off":    `"off"`,
		"true":   `"true"`,
		"null":   `"null"`,
		"8080":   `"8080"`,
		"1.5":    `"1.5"`,
		"-flag":  `"-flag"`,
		"":       `""`,
		" lead":  `" lead"`,
		"trail ": `"trail "`,
	}
	for in, want := range cases {
		if got := yamlString(in); got != want {
			t.Errorf("yamlString(%q) = %s, want %s", in, got, want)
		}
	}
	// quoteYAML always quotes, even a plain word.
	if got := quoteYAML("plain"); got != `"plain"` {
		t.Errorf("quoteYAML(plain) = %s", got)
	}
}
