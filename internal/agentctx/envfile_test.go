package agentctx

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sampleEnvVars() []EnvVar {
	return []EnvVar{
		{"SPWN_ENV_ID", "01JF0000000000000000000000"}, {"SPWN_ENV_SLUG", "k7mq"}, {"SPWN_PARENT_ID", ""},
		{"SPWN_WORKTREE", "/Users/dev/code/orders"}, {"SPWN_PORT_WEB", "41000"}, {"WEB_PORT", "41000"},
		{"SPWN_PORT_PG", "41001"}, {"PGPORT", "41001"}, {"SPWN_URL_WEB", "http://web.k7mq.localhost:8642"},
		{"DATABASE_URL", "postgres://postgres:dev@127.0.0.1:41001/orders?sslmode=disable"},
		{"GREETING", "hello world # not a comment"},
	}
}

// TestRenderEnvFileGolden: dotenv keeps the order and quotes what needs it; JSON sorts keys and carries the marker.
func TestRenderEnvFileGolden(t *testing.T) {
	for _, format := range []string{"dotenv", "json"} {
		t.Run(format, func(t *testing.T) {
			got, err := RenderEnvFile("01JF0000000000000000000000", format, sampleEnvVars())
			if err != nil {
				t.Fatal(err)
			}
			golden := filepath.Join("testdata", "envfile."+format)
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("env file differs from %s (go test -update rewrites it):\n%s", golden, got)
			}
			if !IsEnvFile(got) {
				t.Error("rendered file is not recognised as spwn's")
			}
		})
	}
	if _, err := RenderEnvFile("x", "yaml", nil); err == nil {
		t.Error("unknown format accepted")
	}
}

// TestDotenvRoundTrip is PRD 016 FR-5: a value with a space, a #, quotes, a backslash, a $ and a newline comes back
// unchanged from `. ./env` in sh.
func TestDotenvRoundTrip(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	cases := map[string]string{
		"PLAIN":  "postgres://u:p@127.0.0.1:5432/db?sslmode=disable",
		"SPACE":  "hello world",
		"HASH":   "a # b",
		"QUOTES": `say "hi" and 'bye'`,
		"SLASH":  `C:\path\to`,
		"DOLLAR": "cost $5 and `date`",
		"LINES":  "line one\nline two",
		"EMPTY":  "",
	}
	var vars []EnvVar
	for _, k := range sortedKeys(cases) {
		vars = append(vars, EnvVar{k, cases[k]})
	}
	b, err := RenderEnvFile("id", "dotenv", vars)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "env"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	for k, want := range cases {
		cmd := exec.Command(sh, "-c", `. ./env && printf %s "$`+k+`"`)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: sh: %v\n%s\nfile:\n%s", k, err, out, b)
		}
		if string(out) != want {
			t.Errorf("%s: sh read %q, want %q\nfile:\n%s", k, out, want, b)
		}
	}
}

// TestWriteEnvFile: a user's file is never replaced, spwn's own is, the mode is applied, and remove only takes
// spwn's (FR-6, FR-7, FR-8).
func TestWriteEnvFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", ".env.local")
	content, _ := RenderEnvFile("id1", "dotenv", sampleEnvVars())

	if err := WriteEnvFile(path, content, 0o600); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", st.Mode().Perm())
	}
	// Same content, new mode: only the mode changes.
	if err := WriteEnvFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o644 {
		t.Errorf("mode after rewrite = %o, want 644", st.Mode().Perm())
	}
	// Another env's marked file is overwritten.
	other, _ := RenderEnvFile("id2", "json", sampleEnvVars()[:2])
	if err := WriteEnvFile(path, other, 0o644); err != nil {
		t.Fatalf("overwrite of a marked file: %v", err)
	}
	var m map[string]string
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &m); err != nil || m["_spwn"] != "id2" {
		t.Errorf("file after overwrite = %q", b)
	}
	// A user's file stays, and the error names it.
	mine := filepath.Join(dir, "mine.env")
	if err := os.WriteFile(mine, []byte("MINE=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := WriteEnvFile(mine, content, 0o644)
	if err == nil || !strings.Contains(err.Error(), "not written by spwn") || !strings.Contains(err.Error(), mine) {
		t.Errorf("writing over a user's file: %v", err)
	}
	if b, _ := os.ReadFile(mine); string(b) != "MINE=1\n" {
		t.Errorf("user's file changed: %q", b)
	}
	if err := RemoveEnvFile(mine); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Error("remove took a user's file")
	}
	if err := RemoveEnvFile(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("remove left spwn's file")
	}
	if err := RemoveEnvFile(path); err != nil {
		t.Errorf("removing a missing file: %v", err)
	}
	if IsEnvFile([]byte("# spwn env\n")) || IsEnvFile([]byte(`{"x": 1}`)) || !IsEnvFile([]byte(`{"_spwn": "id"}`)) {
		t.Error("marker detection")
	}
}
