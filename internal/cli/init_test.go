package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/api"
)

const scaffoldFixtures = "../scaffold/testdata"

func initRepo(t *testing.T, fixture string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "orders")
	if fixture == "" {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	} else if err := os.CopyFS(dir, os.DirFS(filepath.Join(scaffoldFixtures, fixture))); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	return dir
}

func TestInitWritesDraftAndSummary(t *testing.T) {
	dir := initRepo(t, "goapi")
	code, stdout, stderr := run(t, "init")
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty without --stdout or --json", stdout)
	}
	for _, want := range []string{
		"spwn: drafted spwn.toml from docker-compose.yml",
		"  services  postgres (postgres, volume pgdata), redis (redis, volume redisdata, fork empty), api, worker",
		"  ports     pg 5432, redis 6379, api-8080 8080, api-9090 9090",
		"  notes     api: readiness guessed as http \"/\" on port api-8080; check it",
		"            worker: no published port and unknown image; no readiness check",
		"next: spwn up",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("summary lacks %q:\n%s", want, stderr)
		}
	}
	written, err := os.ReadFile(filepath.Join(dir, "spwn.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(written), "# spwn.toml drafted by spwn init from docker-compose.yml.") {
		t.Errorf("unexpected file:\n%s", written)
	}
	// The written file passes spwn check.
	if code, _, stderr := run(t, "check"); code != ExitOK {
		t.Errorf("spwn check on the draft: exit %d\n%s", code, stderr)
	}
}

func TestInitNeverOverwrites(t *testing.T) {
	dir := initRepo(t, "goapi")
	existing := []byte("version = 1\nname = \"keep\"\n")
	if err := os.WriteFile(filepath.Join(dir, "spwn.toml"), existing, 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := run(t, "init")
	if code != ExitError {
		t.Fatalf("exit = %d, want %d", code, ExitError)
	}
	if !strings.Contains(stderr, "spwn.toml already exists") {
		t.Errorf("stderr = %q, want it to name the file", stderr)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "spwn.toml"))
	if string(got) != string(existing) {
		t.Errorf("spwn.toml changed to:\n%s", got)
	}
	// --stdout still prints the draft and does not touch the file.
	code, stdout, stderr := run(t, "init", "--stdout")
	if code != ExitOK || !strings.Contains(stdout, "[services.postgres]") {
		t.Fatalf("--stdout: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "printed, not written") {
		t.Errorf("summary = %q", stderr)
	}
	if again, _ := os.ReadFile(filepath.Join(dir, "spwn.toml")); string(again) != string(existing) {
		t.Errorf("--stdout changed spwn.toml")
	}
	// The JSON form reports the conflict as an error.
	code, stdout, _ = run(t, "init", "--json")
	var resp api.Response
	if code != ExitError || json.Unmarshal([]byte(stdout), &resp) != nil || resp.Error == nil || resp.Error.Code != api.CodeExists {
		t.Fatalf("--json: exit %d, stdout %s", code, stdout)
	}
}

func TestInitStdoutIsDeterministic(t *testing.T) {
	initRepo(t, "extends")
	_, first, _ := run(t, "init", "--stdout")
	_, second, _ := run(t, "init", "--stdout")
	if first == "" || first != second {
		t.Fatalf("two runs differ:\n%s\n---\n%s", first, second)
	}
}

func TestInitJSON(t *testing.T) {
	dir := initRepo(t, "nodemysql")
	code, stdout, stderr := run(t, "init", "--json")
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty with --json", stderr)
	}
	var report initReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if report.Path != "spwn.toml" || len(report.Services) != 2 || report.Services[0].Name != "db" || len(report.Notes) == 0 || report.Draft != "" {
		t.Errorf("report = %+v", report)
	}
	if _, err := os.Stat(filepath.Join(dir, "spwn.toml")); err != nil {
		t.Errorf("spwn.toml not written: %v", err)
	}
	// --stdout --json carries the draft instead of a path.
	code, stdout, _ = run(t, "init", "--json", "--stdout")
	if err := json.Unmarshal([]byte(stdout), &report); code != ExitOK || err != nil || report.Path != "" || !strings.Contains(report.Draft, "[services.db]") {
		t.Fatalf("--stdout --json: exit %d, %v\n%s", code, err, stdout)
	}
}

func TestInitWithoutComposeFile(t *testing.T) {
	dir := initRepo(t, "")
	code, _, stderr := run(t, "init")
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, stderr)
	}
	if !strings.Contains(stderr, "drafted a minimal spwn.toml (no Compose file found)") {
		t.Errorf("summary = %q", stderr)
	}
	if code, _, stderr := run(t, "check", dir); code != ExitOK {
		t.Errorf("minimal draft fails check: %s", stderr)
	}
}

func TestInitExplicitComposeFiles(t *testing.T) {
	dir := initRepo(t, "goapi")
	if err := os.Rename(filepath.Join(dir, "docker-compose.yml"), filepath.Join(dir, "deploy", "stack.yml")); err != nil {
		if err := os.MkdirAll(filepath.Join(dir, "deploy"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, "docker-compose.yml"), filepath.Join(dir, "deploy", "stack.yml")); err != nil {
			t.Fatal(err)
		}
	}
	code, stdout, stderr := run(t, "init", "--stdout", "--compose", "deploy/stack.yml")
	if code != ExitOK || !strings.Contains(stdout, `include = ["deploy/stack.yml"]`) {
		t.Fatalf("exit %d, stderr %q\n%s", code, stderr, stdout)
	}
	code, _, stderr = run(t, "init", "--compose", "missing.yml")
	if code != ExitError || !strings.Contains(stderr, "missing.yml") {
		t.Fatalf("missing file: exit %d, stderr %q", code, stderr)
	}
	if code, _, stderr := run(t, "init", "extra"); code != ExitUsage || !strings.Contains(stderr, initUsage) {
		t.Fatalf("positional: exit %d, stderr %q", code, stderr)
	}
}
