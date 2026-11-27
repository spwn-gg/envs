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

// fixtures holds the spec examples every verb must accept; mixed holds this package's own fixture with one warning and
// two errors at known positions.
const (
	fixtures = "../config/testdata"
	mixed    = "testdata/check_mixed.yaml"
)

func TestCheckExitCodes(t *testing.T) {
	empty := t.TempDir()
	cases := []struct {
		name   string
		args   []string
		code   int
		stderr string
	}{
		{"valid file", []string{"check", filepath.Join(fixtures, "minimal.yaml")}, ExitOK, "minimal.yaml: ok"},
		{"full example", []string{"check", filepath.Join(fixtures, "full.yaml")}, ExitOK, "full.yaml: ok"},
		{"invalid file", []string{"check", mixed}, ExitError,
			`check_mixed.yaml:7:5: error: services.api.restart: must be one of "no", "on-failure"; got "on-failur" (did you mean "on-failure"?)`},
		{"directory without spwn.yaml", []string{"check", empty}, ExitUsage, "no spwn.yaml in"},
		{"missing path", []string{"check", filepath.Join(empty, "nope.yaml")}, ExitUsage, "no such file"},
		{"two paths", []string{"check", "a", "b"}, ExitUsage, "expected at most one path"},
		{"unknown flag after path", []string{"check", filepath.Join(fixtures, "minimal.yaml"), "--bogus"}, ExitUsage, "unknown flag --bogus"},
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
		if err := os.WriteFile(filepath.Join(dir, "spwn.yaml"), []byte("version: 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		code, _, stderr := run(t, "check")
		if code != ExitOK || !strings.Contains(stderr, "spwn.yaml: ok") {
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
		{"check", "--json", mixed},
		{"check", mixed, "--json"},
		{"--json", "check", mixed},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := run(t, args...)
			if code != ExitError {
				t.Fatalf("exit = %d, want %d", code, ExitError)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want empty with --json", stderr)
			}
			golden := "testdata/check_mixed.golden.json"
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
	code, stdout, _ := run(t, "check", "--json", filepath.Join(fixtures, "minimal.yaml"))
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

// spwn check reads an included Compose file with the spec, reports a mismatch at the spwn.yaml key's file:line, a
// broken Compose file at the include entry with the loader's message, and warns when docker compose is missing
// (PRD 010 FR-1, FR-2, NFR-3).
func TestCheckCompose(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("docker-compose.yml", "services:\n  postgres:\n    image: postgres:17\n    ports: [\"5432:5432\"]\n    volumes:\n      - pgdata:/var/lib/postgresql/data\nvolumes:\n  pgdata:\n")
	write("spwn.yaml", `version: 1
name: orders
include: [docker-compose.yml]

services:
  postgres:
    ports: ["pg:5432/tcp", "pg2:9999/tcp"]
  cache:
    healthcheck: { tcp: pg }

volumes:
  pgdata:
  nothere:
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
		`spwn.yaml:7:5: error: services.postgres.ports: Compose service "postgres" neither publishes nor exposes port 9999; it has 5432`,
		`spwn.yaml:8:3: error: services.cache: needs exactly one of run, image or url, or the name of a service in docker-compose.yml (which are "postgres")`,
		`spwn.yaml:13:3: error: volumes.nothere: is not mounted by any service`,
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}

	write("docker-compose.yml", "services:\n  postgres:\n    image: [oops\n")
	code, _, stderr = run(t, "check")
	if code != ExitError || !strings.Contains(stderr, "spwn.yaml:3:11: error: include[0]: loading docker-compose.yml:") {
		t.Errorf("broken Compose file: exit %d\n%s", code, stderr)
	}

	write("docker-compose.yml", "services:\n  postgres:\n    image: postgres:17\n    ports: [\"5432:5432\"]\n    volumes:\n      - pgdata:/var/lib/postgresql/data\n  redis:\n    image: redis:7\n    ports: [\"6379:6379\"]\nvolumes:\n  pgdata:\n")
	write("spwn.yaml", "version: 1\nname: orders\ninclude: [docker-compose.yml]\n\nservices:\n  postgres:\n    ports: [\"pg:5432/tcp\"]\n\nvolumes:\n  pgdata:\n")
	code, _, stderr = run(t, "check")
	if code != ExitOK || !strings.Contains(stderr, "spwn.yaml:3:11: warning: include[0]: spwn up will fail: docker compose is not available") {
		t.Errorf("valid spec without docker compose: exit %d\n%s", code, stderr)
	}
	composeChecker = fakeComposeChecker{}
	code, stdout, stderr := run(t, "check", "--json")
	if code != ExitOK || !strings.Contains(stdout, `"ok": true`) || strings.Contains(stdout, "warning") {
		t.Errorf("valid compose spec: exit %d\n%s%s", code, stdout, stderr)
	}
}
