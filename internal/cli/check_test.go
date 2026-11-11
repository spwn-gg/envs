package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/api"
)

var update = flag.Bool("update", false, "rewrite golden files")

const fixtures = "../config/testdata"

func TestCheckExitCodes(t *testing.T) {
	empty := t.TempDir()
	cases := []struct {
		name   string
		args   []string
		code   int
		stderr string
	}{
		{"valid file", []string{"check", filepath.Join(fixtures, "minimal.toml")}, ExitOK, "minimal.toml: ok"},
		{"full example", []string{"check", filepath.Join(fixtures, "full.toml")}, ExitOK, "full.toml: ok"},
		{"invalid file", []string{"check", filepath.Join(fixtures, "check_mixed.toml")}, ExitError,
			`check_mixed.toml:8:1: error: services.api.stage: must be one of "infra", "app"; got "infr" (did you mean "infra"?)`},
		{"directory without spwn.toml", []string{"check", empty}, ExitUsage, "no spwn.toml in"},
		{"missing path", []string{"check", filepath.Join(empty, "nope.toml")}, ExitUsage, "no such file"},
		{"two paths", []string{"check", "a", "b"}, ExitUsage, "expected at most one path"},
		{"unknown flag after path", []string{"check", filepath.Join(fixtures, "minimal.toml"), "--bogus"}, ExitUsage, "unknown flag --bogus"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := run(t, tc.args...)
			if code != tc.code {
				t.Fatalf("exit = %d, want %d (stderr %q)", code, tc.code, stderr)
			}
			if !strings.Contains(stderr, tc.stderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tc.stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty without --json", stdout)
			}
		})
	}
}

func TestCheckFindsFileFromWorkingDirectory(t *testing.T) {
	t.Run("found", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "spwn.toml"), []byte("version = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		code, _, stderr := run(t, "check")
		if code != ExitOK || !strings.Contains(stderr, "spwn.toml: ok") {
			t.Fatalf("exit = %d, stderr = %q", code, stderr)
		}
	})
	t.Run("not found", func(t *testing.T) {
		t.Chdir(t.TempDir())
		code, stdout, _ := run(t, "check", "--json")
		if code != ExitUsage {
			t.Fatalf("exit = %d, want %d", code, ExitUsage)
		}
		var resp api.Response
		if err := json.Unmarshal([]byte(stdout), &resp); err != nil || resp.Error == nil || resp.Error.Code != api.CodeNotFound {
			t.Fatalf("stdout = %q, want a not_found error (%v)", stdout, err)
		}
	})
}

func TestCheckJSONGolden(t *testing.T) {
	for _, args := range [][]string{
		{"check", "--json", filepath.Join(fixtures, "check_mixed.toml")},
		{"check", filepath.Join(fixtures, "check_mixed.toml"), "--json"},
		{"--json", "check", filepath.Join(fixtures, "check_mixed.toml")},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := run(t, args...)
			if code != ExitError {
				t.Fatalf("exit = %d, want %d", code, ExitError)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want empty with --json", stderr)
			}
			golden := filepath.Join(fixtures, "check_mixed.golden.json")
			if *update {
				if err := os.WriteFile(golden, []byte(stdout), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("reading golden file (run with -update to create it): %v", err)
			}
			if stdout != string(want) {
				t.Fatalf("stdout differs from %s:\n%s\nwant:\n%s", golden, stdout, want)
			}
		})
	}
}

func TestCheckJSONValid(t *testing.T) {
	code, stdout, _ := run(t, "check", "--json", filepath.Join(fixtures, "minimal.toml"))
	if code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	var report checkReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatal(err)
	}
	if !report.OK || report.Diagnostics == nil || len(report.Diagnostics) != 0 {
		t.Fatalf("report = %+v, want ok with an empty (not null) diagnostics list", report)
	}
	if !strings.Contains(stdout, `"diagnostics": []`) {
		t.Errorf("diagnostics must encode as [], got %s", stdout)
	}
}

type fakeComposeChecker struct{ err error }

func (f fakeComposeChecker) Available(context.Context, []string) error { return f.err }

// spwn check validates compose services against the Compose project, at the spwn.toml key's file:line, and warns
// when docker compose is missing (PRD 010 FR-1, FR-2, NFR-3).
func TestCheckCompose(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("docker-compose.yml", "services:\n  postgres:\n    image: postgres:17\n    ports: [\"5432:5432\"]\n    volumes:\n      - pgdata:/var/lib/postgresql/data\nvolumes:\n  pgdata:\n")
	write("spwn.toml", `version = 1
name = "orders"

[ports.pg]
protocol = "tcp"

[services.db]
compose = "postgres"
ports = { 5432 = "pg", 9999 = "pg" }
data = "pgdata"

[services.cache]
compose = "redis"

[data.pgdata]
kind = "dir"
service = "db"
mount = "/wrong"
`)
	old := composeChecker
	composeChecker = fakeComposeChecker{err: errors.New("docker compose is not available")}
	t.Cleanup(func() { composeChecker = old })
	t.Chdir(dir)

	code, _, stderr := run(t, "check")
	if code != ExitError {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitError, stderr)
	}
	for _, want := range []string{
		`spwn.toml:9:24: error: services.db.ports.9999: Compose service "postgres" neither publishes nor exposes port 9999; it has 5432`,
		`spwn.toml:13:1: error: services.cache.compose: unknown Compose service "redis" in docker-compose.yml; services are "postgres"`,
		`spwn.toml:18:1: error: data.pgdata.mount: "/wrong" is not a volume target of Compose service "postgres"; its volume targets are "/var/lib/postgresql/data"`,
		`spwn.toml:1:1: warning: compose: spwn up will fail: docker compose is not available`,
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}

	write("docker-compose.yml", "services:\n  postgres:\n    image: [oops\n")
	code, _, stderr = run(t, "check")
	if code != ExitError || !strings.Contains(stderr, "error: compose.files: loading docker-compose.yml:") {
		t.Errorf("broken Compose file: exit %d\n%s", code, stderr)
	}

	write("docker-compose.yml", "services:\n  postgres:\n    image: postgres:17\n    ports: [\"5432:5432\"]\n    volumes:\n      - pgdata:/var/lib/postgresql/data\n  redis:\n    image: redis:7\nvolumes:\n  pgdata:\n")
	write("spwn.toml", "version = 1\nname = \"orders\"\n\n[ports.pg]\nprotocol = \"tcp\"\n\n[services.db]\ncompose = \"postgres\"\nports = { 5432 = \"pg\" }\ndata = \"pgdata\"\n\n[services.cache]\ncompose = \"redis\"\n\n[data.pgdata]\nkind = \"dir\"\nservice = \"db\"\nmount = \"/var/lib/postgresql/data\"\n")
	composeChecker = fakeComposeChecker{}
	code, stdout, stderr := run(t, "check", "--json")
	if code != ExitOK || !strings.Contains(stdout, `"ok": true`) {
		t.Errorf("valid compose spec: exit %d\n%s%s", code, stdout, stderr)
	}
}
