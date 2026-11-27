package config

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite golden files")

func writeSpec(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadString(t *testing.T, src string) (*Spec, []Diagnostic) {
	t.Helper()
	s, diags, err := Load(context.Background(), writeSpec(t, src), LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return s, diags
}

func mustLoad(t *testing.T, src string) *Spec {
	t.Helper()
	s, diags := loadString(t, src)
	if s == nil || len(diags) != 0 {
		t.Fatalf("want a clean spec, got:%s", dump(diags))
	}
	return s
}

func errorsOf(diags []Diagnostic) []Diagnostic {
	var out []Diagnostic
	for _, d := range diags {
		if d.Severity == SeverityError {
			out = append(out, d)
		}
	}
	return out
}

func dump(diags []Diagnostic) string {
	var b strings.Builder
	for _, d := range diags {
		b.WriteString("\n  " + FormatDiagnostic(d))
	}
	return b.String()
}

func TestExamplesPass(t *testing.T) {
	for _, name := range []string{"minimal.toml", "full.toml", filepath.Join("..", "..", "testdata", "bench-world", "spwn.toml")} {
		t.Run(filepath.Base(filepath.Dir(name))+"/"+filepath.Base(name), func(t *testing.T) {
			if !filepath.IsAbs(name) && !strings.HasPrefix(name, "..") {
				name = filepath.Join("testdata", name)
			}
			s, diags, err := Load(context.Background(), name, LoadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(diags) != 0 {
				t.Fatalf("want no diagnostics, got:%s", dump(diags))
			}
			if s == nil {
				t.Fatal("spec is nil")
			}
		})
	}
}

func TestMinimalDefaults(t *testing.T) {
	s, diags, err := Load(context.Background(), filepath.Join("testdata", "minimal.toml"), LoadOptions{})
	if err != nil || len(diags) != 0 {
		t.Fatalf("Load: %v%s", err, dump(diags))
	}
	abs, _ := filepath.Abs("testdata")
	check := func(name string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", name, got, want)
		}
	}
	check("File", s.File, filepath.Join("testdata", "minimal.toml"))
	check("Root", s.Root, abs)
	check("Version", s.Version, 1)
	check("Name", s.Name, "testdata")
	check("Include", s.Include, []string(nil))
	check("Shell", s.Shell, []string{"sh", "-c"})
	check("Ports", s.Ports, []Port{{Name: "web", Service: "web", Env: "PORT", Offset: 0, Protocol: ProtocolHTTP, Route: "web"}})
	check("BlockSize", s.BlockSize(), 10)
	check("Proxy", s.Proxy, Proxy{Enabled: true, Domain: "localhost", Host: "{{ route }}.{{ env.slug }}.{{ domain }}", Listen: 8642})
	check("Hooks", s.Hooks, map[HookPoint][]Hook{HookCreate: {{
		Point: HookCreate, Name: "npm ci", Run: "npm ci", WorkingDir: "{{ worktree.path }}", Environment: map[string]string{},
		Timeout: 10 * time.Minute, OnFail: OnFailAbort,
	}}})
	check("Services", s.Services, map[string]*Service{"web": {
		Name: "web", Driver: DriverProcess, Environment: map[string]string{}, Restart: RestartOnFailure, PortMap: map[int]string{},
		Run: "npm run dev", WorkingDir: "{{ worktree.path }}", StopSignal: "SIGTERM", StopGracePeriod: 10 * time.Second,
		Healthcheck: &Healthcheck{HTTP: "/", Timeout: 60 * time.Second, Interval: 500 * time.Millisecond},
	}})
	check("Volumes", s.Volumes, map[string]*Volume{})
	check("Snapshots", s.Snapshots, map[string]*Snapshot{})
	check("Fork", s.Fork, Fork{Worktree: "clone", Branch: "spwn/{{ env.slug }}", RerunCreate: false})
	check("Secrets", s.Secrets, map[string]*Secret{})
	check("EnvFile", s.EnvFile, EnvFile{Path: ".spwn/env", Format: "dotenv", Environment: map[string]string{}})
	check("Agent", s.Agent, Agent{
		Tools:    []string{"env_status", "env_logs", "env_exec", "env_reset", "env_snapshot", "env_fork", "env_lock", "env_unlock"},
		MaxForks: 4, ExecServices: []string{"web"}, LogsTail: 200, ContextFile: ".spwn/AGENT.md",
	})
	check("Limits", s.Limits, Limits{MaxEnvs: 8, Active: 0, LockIdle: 30 * time.Minute, Idle: 4 * time.Hour, TTL: 7 * 24 * time.Hour})
	check("Profiles", s.Profiles, []string(nil))
	check("Integrations", s.Integrations, Integrations{})
	check("Remote", s.Remote, Remote{})
	check("Origin services.web.run", s.Origin["services.web.run"], Position{File: s.File, Line: 7, Column: 1})
	check("Origin hooks.create[0].run", s.Origin["hooks.create[0].run"], Position{File: s.File, Line: 4, Column: 1})
}

func TestFullExampleResolved(t *testing.T) {
	// The worker is in profile "full"; selecting it keeps every service of the example (FR-9).
	s, diags, err := Load(context.Background(), filepath.Join("testdata", "full.toml"), LoadOptions{Profiles: []string{"full"}})
	if err != nil || len(diags) != 0 {
		t.Fatalf("Load: %v%s", err, dump(diags))
	}
	check := func(name string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", name, got, want)
		}
	}
	check("Name", s.Name, "orders")
	check("Ports", s.Ports, []Port{
		{Name: "pg", Service: "postgres", Target: 5432, Env: "PG_PORT", Offset: 0, Protocol: ProtocolTCP},
		{Name: "redis", Service: "redis", Target: 6379, Env: "REDIS_PORT", Offset: 1, Protocol: ProtocolTCP},
		{Name: "api", Service: "api", Env: "PORT", Offset: 2, Protocol: ProtocolHTTP, Route: "api"},
		{Name: "metrics", Service: "api", Env: "METRICS_PORT", Offset: 3, Protocol: ProtocolHTTP},
	})
	check("postgres driver", s.Services["postgres"].Driver, DriverContainer)
	check("postgres port map", s.Services["postgres"].PortMap, map[int]string{5432: "pg"})
	check("postgres environment", s.Services["postgres"].Environment, map[string]string{"POSTGRES_PASSWORD": "dev", "POSTGRES_DB": "orders"})
	check("postgres bind mounts", s.Services["postgres"].Volumes, []string(nil))
	check("api healthcheck", s.Services["api"].Healthcheck, &Healthcheck{HTTP: "/healthz", Timeout: 90 * time.Second, Interval: 500 * time.Millisecond})
	check("api secrets", s.Services["api"].Secrets, []string{"STRIPE_KEY", "SENDGRID_KEY", "SESSION_SECRET"})
	check("api profiles", s.Services["api"].Profiles, []string(nil))
	check("worker depends_on", s.Services["worker"].DependsOn, []string{"api"})
	check("worker profiles", s.Services["worker"].Profiles, []string{"full"})
	check("profiles", s.Profiles, []string{"full"})
	check("migrate depends_on", s.Hooks[HookProvision][0].DependsOn, []string{"postgres"})
	check("teardown on_fail", s.Hooks[HookTeardown][0].OnFail, OnFailWarn)
	check("create inputs", s.Hooks[HookCreate][0].Inputs, []string{"go.sum"})
	check("pgdata", *s.Volumes["pgdata"], Volume{
		Name: "pgdata", Kind: VolumeDir, Service: "postgres", Mount: "/var/lib/postgresql/data", Path: "{{ state.dir }}/data/pgdata",
		Source: "snapshot:seeded", Fork: "auto", Quiesce: "auto", URL: "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable",
	})
	check("pgdata snapshot", s.Volumes["pgdata"].SourceSnapshot(), "seeded")
	check("redisdata", *s.Volumes["redisdata"], Volume{
		Name: "redisdata", Kind: VolumeDir, Service: "redis", Mount: "/data", Path: "{{ state.dir }}/data/redisdata",
		Source: "empty", Fork: "empty", Quiesce: "auto",
	})
	check("seeded", *s.Snapshots["seeded"], Snapshot{
		Name: "seeded", From: "empty", Volumes: []string{"pgdata"}, Services: []string{"postgres"},
		Steps:  []string{"go run ./cmd/seed --fixtures db/seeds/dev.yaml"},
		Inputs: []string{"db/migrations/**", "db/seeds/**", "cmd/seed/**"}, Keep: 3, Stale: "rebuild",
	})
	check("secrets", s.Secrets, map[string]*Secret{
		"STRIPE_KEY":     {Name: "STRIPE_KEY", Ref: "op://dev/stripe/test-key", Required: true},
		"SENDGRID_KEY":   {Name: "SENDGRID_KEY", Ref: "op://dev/sendgrid/sandbox", Required: true},
		"SESSION_SECRET": {Name: "SESSION_SECRET", Generate: true, Required: true},
	})
	check("env file", s.EnvFile, EnvFile{Path: ".spwn/env", Format: "dotenv", Environment: map[string]string{
		"DATABASE_URL": "{{ volumes.pgdata.url }}", "REDIS_URL": "redis://127.0.0.1:{{ ports.redis }}/0", "API_URL": "http://127.0.0.1:{{ ports.api }}",
	}})
	check("exec services", s.Agent.ExecServices, []string{"api", "postgres", "redis", "worker"})
	check("limits", s.Limits, Limits{MaxEnvs: 6, Active: 1, LockIdle: 20 * time.Minute, Idle: 2 * time.Hour, TTL: 7 * 24 * time.Hour})
	check("integrations", s.Integrations, Integrations{ClaudeCode: true, Herdr: true})
	g := s.StartGraph()
	check("infra", g.Infra, map[string]bool{"postgres": true})
	check("api deps", g.Deps["api"], []string{HookNode(0), "redis"})
	check("worker deps", g.Deps["worker"], []string{"api", HookNode(0)})
	check("migrate deps", g.Deps[HookNode(0)], []string{"postgres"})
}

// TestProfilesSelection is FR-9: without a selection a profiled service is dropped with what it owns, and the
// defaults that listed it are recomputed; an unknown selection is an error naming the declared profiles.
func TestProfilesSelection(t *testing.T) {
	s, diags, err := Load(context.Background(), filepath.Join("testdata", "full.toml"), LoadOptions{})
	if err != nil || len(diags) != 0 || s == nil {
		t.Fatalf("Load: %v%s", err, dump(diags))
	}
	if _, ok := s.Services["worker"]; ok {
		t.Error("worker is in the spec without --profile full")
	}
	if !reflect.DeepEqual(s.Profiles, []string{"full"}) {
		t.Errorf("declared profiles = %v", s.Profiles)
	}
	if !reflect.DeepEqual(s.Agent.ExecServices, []string{"api", "postgres", "redis"}) {
		t.Errorf("exec_services default still lists the dropped service: %v", s.Agent.ExecServices)
	}
	_, diags, err = Load(context.Background(), filepath.Join("testdata", "full.toml"), LoadOptions{Profiles: []string{"ful"}})
	if err != nil || len(errorsOf(diags)) != 1 || !strings.Contains(diags[0].Message, `unknown profile "ful" (selection 1); this file declares "full"`) {
		t.Errorf("unknown profile: %v%s", err, dump(diags))
	}

	// A profiled service's ports and volumes go with it; its own references were still validated.
	src := `version = 1
[services.api]
run = "api"
ports = ["api"]
[services.worker]
run = "work"
ports = ["metrics"]
volumes = ["queue"]
profiles = ["full"]
depends_on = ["api"]
[volumes.queue]
fork = "empty"
[snapshots.seeded]
inputs = ["x"]
`
	s = mustLoad(t, src)
	if _, ok := s.Volumes["queue"]; ok || len(s.Ports) != 1 || s.Ports[0].Name != "api" {
		t.Errorf("dropped service left ports %v or volumes %v behind", s.Ports, s.VolumeNames())
	}
	if len(s.Snapshots["seeded"].Volumes) != 0 || len(s.Snapshots["seeded"].Services) != 0 {
		t.Errorf("snapshot defaults still list the dropped service's volume: %+v", s.Snapshots["seeded"])
	}
	s, diags = loadString(t, src)
	if s == nil {
		t.Fatalf("spec is nil:%s", dump(diags))
	}
	full, diags, err := Load(context.Background(), writeSpec(t, src), LoadOptions{Profiles: []string{"full"}})
	if err != nil || full == nil || len(diags) != 0 {
		t.Fatalf("with the profile: %v%s", err, dump(diags))
	}
	if full.Volumes["queue"] == nil || len(full.Ports) != 2 || !reflect.DeepEqual(full.Snapshots["seeded"].Services, []string{"api", "worker"}) {
		t.Errorf("with the profile selected: ports %v volumes %v snapshot %+v", full.Ports, full.VolumeNames(), full.Snapshots["seeded"])
	}
}

// TestLegacyShapeDiagnostics is PRD 014 FR-13: a file in the earlier shape reports every old key with its
// replacement, in one pass, with none of them the generic "unknown key".
func TestLegacyShapeDiagnostics(t *testing.T) {
	path := filepath.Join("testdata", "legacy_full.toml")
	_, diags, err := Load(context.Background(), path, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, d := range diags {
		if strings.Contains(d.Message, "unknown key") {
			t.Errorf("generic diagnostic for an earlier-shape key: %s", FormatDiagnostic(d))
		}
		b.WriteString(FormatDiagnostic(d) + "\n")
	}
	golden := filepath.Join("testdata", "legacy_full.golden")
	if *update {
		if err := os.WriteFile(golden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.String(); got != string(want) {
		t.Errorf("diagnostics differ from %s (run with -update to rewrite):\n%s", golden, got)
	}
	for _, key := range []string{"ports.api", "ports.pg", "data.pgdata", "data.redisdata", "services.postgres.stage",
		"services.postgres.ports", "services.postgres.env", "services.postgres.data", "services.postgres.ready",
		"services.api.secrets", "secrets.provider", "secrets.refs", "secrets.generate", "env_file.vars", "snapshots.seeded.data",
		"profiles.light"} {
		found := false
		for _, d := range diags {
			found = found || d.Key == key
		}
		if !found {
			t.Errorf("no diagnostic for %s", key)
		}
	}
}

func TestPortsResolved(t *testing.T) {
	s := mustLoad(t, `version = 1
[services.db]
image = "postgres:17"
ports = ["pg:5432/tcp"]
[services.api]
run = "serve"
ports = ["api", { name = "metrics", proxy = false, offset = 5 }, "admin/http", { name = "debug", env = "DEBUG_LISTEN", proxy = "dbg" }]
`)
	want := []Port{
		{Name: "pg", Service: "db", Target: 5432, Env: "PG_PORT", Offset: 0, Protocol: ProtocolTCP},
		{Name: "api", Service: "api", Env: "API_PORT", Offset: 1, Protocol: ProtocolHTTP, Route: "api"},
		{Name: "metrics", Service: "api", Env: "METRICS_PORT", Offset: 5, Protocol: ProtocolHTTP},
		{Name: "admin", Service: "api", Env: "ADMIN_PORT", Offset: 2, Protocol: ProtocolHTTP, Route: "admin"},
		{Name: "debug", Service: "api", Env: "DEBUG_LISTEN", Offset: 3, Protocol: ProtocolHTTP, Route: "dbg"},
	}
	if !reflect.DeepEqual(s.Ports, want) {
		t.Errorf("ports = %+v\nwant %+v", s.Ports, want)
	}
	if got := s.PortsOf("api"); len(got) != 4 || got[0].Name != "api" {
		t.Errorf("PortsOf(api) = %+v", got)
	}
	if !reflect.DeepEqual(s.Services["db"].PortMap, map[int]string{5432: "pg"}) || len(s.Services["api"].PortMap) != 0 {
		t.Errorf("port maps = %v %v", s.Services["db"].PortMap, s.Services["api"].PortMap)
	}
}

func TestVolumesResolved(t *testing.T) {
	s := mustLoad(t, `version = 1
[services.db]
image = "postgres:17"
volumes = ["pgdata:/var/lib/postgresql/data", "./fixtures:/fixtures:ro", "cache:/cache:ro"]
[services.worker]
run = "work"
volumes = ["store"]
[volumes.pgdata]
source = "snapshot:seeded"
url = "postgres://x@127.0.0.1/{{ volumes.store.path }}"
[snapshots.seeded]
inputs = ["seed/**"]
`)
	check := func(name string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", name, got, want)
		}
	}
	check("names", s.VolumeNames(), []string{"cache", "pgdata", "store"})
	check("pgdata", *s.Volumes["pgdata"], Volume{Name: "pgdata", Kind: VolumeDir, Service: "db", Mount: "/var/lib/postgresql/data",
		Path: "{{ state.dir }}/data/pgdata", Source: "snapshot:seeded", Fork: "auto", Quiesce: "auto", URL: "postgres://x@127.0.0.1/{{ volumes.store.path }}"})
	check("cache", *s.Volumes["cache"], Volume{Name: "cache", Kind: VolumeDir, Service: "db", Mount: "/cache", ReadOnly: true,
		Path: "{{ state.dir }}/data/cache", Source: "empty", Fork: "auto", Quiesce: "auto"})
	check("store", *s.Volumes["store"], Volume{Name: "store", Kind: VolumeDir, Service: "worker",
		Path: "{{ state.dir }}/data/store", Source: "empty", Fork: "auto", Quiesce: "auto"})
	check("bind mounts", s.Services["db"].Volumes, []string{"./fixtures:/fixtures:ro"})
	check("snapshot default volumes", s.Snapshots["seeded"].Volumes, []string{"pgdata", "cache", "store"})
	check("snapshot default services", s.Snapshots["seeded"].Services, []string{"db", "worker"})
	check("VolumesOf(db)", len(s.VolumesOf("db")), 2)
}

func TestDiagnostics(t *testing.T) {
	tests := []struct {
		name string
		src  string
		key  string
		msg  string // substring of the message
		line int
		col  int // 0: not checked
		// errors is the expected number of error diagnostics; 0 means exactly 1, -1 means none.
		errors  int
		warning bool
	}{
		// PRD 001 FR-4 types and enums
		{name: "type", src: "version = 1\nname = 5\n", key: "name", msg: "must be a string, got an integer", line: 2, col: 1},
		{name: "bad project name", src: "version = 1\nname = \"Orders_App\"\n", key: "name", msg: "must be lowercase letters", line: 2, col: 1},
		{name: "enum with suggestion", src: "version = 1\n[services.api]\nrun = \"x\"\nrestart = \"on-failur\"\n", key: "services.api.restart",
			msg: `must be one of "no", "on-failure"; got "on-failur" (did you mean "on-failure"?)`, line: 4, col: 1},
		{name: "duration", src: "version = 1\n[[hooks.create]]\nrun = \"x\"\ntimeout = \"10 minutes\"\n", key: "hooks.create[0].timeout",
			msg: `must be a duration such as "10s", "5m" or "7d"; got "10 minutes"`, line: 4, col: 1},
		{name: "active negative", src: "version = 1\n[limits]\nactive = -1\n", key: "limits.active", msg: "must be between 0 and 10000, got -1", line: 3, col: 1},
		{name: "lock_idle zero", src: "version = 1\n[limits]\nlock_idle = \"0s\"\n", key: "limits.lock_idle", msg: "must be greater than zero", line: 3, col: 1},
		{name: "stop signal", src: "version = 1\n[services.api]\nrun = \"x\"\nstop_signal = \"SIGBOGUS\"\n", key: "services.api.stop_signal",
			msg: `"SIGBOGUS" is not a supported signal`, line: 4},
		{name: "bad regex", src: "version = 1\n[services.api]\nrun = \"x\"\nhealthcheck = { log = \"(\" }\n", key: "services.api.healthcheck.log",
			msg: "is not a valid regular expression", line: 4, col: 17},
		{name: "unknown tool", src: "version = 1\n[agent]\ntools = [\"env_frok\"]\n", key: "agent.tools",
			msg: `unknown tool "env_frok" (did you mean "env_fork"?)`, line: 3, col: 10},
		{name: "healthcheck test alias", src: "version = 1\n[services.api]\nrun = \"x\"\nhealthcheck = { test = \"true\", cmd = \"true\" }\n",
			key: "services.api.healthcheck.test", msg: "is an alias of cmd", line: 4, col: 17},

		// FR-5 required keys
		{name: "empty file", src: "", key: "version", msg: "is required", line: 1, col: 1},
		{name: "unsupported version stops", src: "version = 2\n[services.x]\nbogus = 1\n", key: "version", msg: "unsupported version 2", line: 1, col: 1},
		{name: "hook run", src: "version = 1\n[[hooks.create]]\nname = \"x\"\n", key: "hooks.create[0].run", msg: "is required", line: 2, col: 9},
		{name: "snapshot inputs", src: "version = 1\n[snapshots.seeded]\nsteps = [\"x\"]\n", key: "snapshots.seeded.inputs", msg: "is required", line: 2, col: 12},
		{name: "empty image", src: "version = 1\n[services.db]\nimage = \"\"\n", key: "services.db.image", msg: "must not be empty", line: 3, col: 1},
		// PRD 016 FR-2: the env file stays inside the worktree
		{name: "env_file absolute path", src: "version = 1\n[env_file]\npath = \"/tmp/env\"\n", key: "env_file.path",
			msg: "must be relative to the worktree", line: 3, col: 1},
		{name: "env_file path escapes", src: "version = 1\n[env_file]\npath = \"../env\"\n", key: "env_file.path",
			msg: "must stay inside the worktree", line: 3, col: 1},
		{name: "port table needs name", src: "version = 1\n[services.api]\nrun = \"x\"\nports = [{ env = \"PORT\" }]\n", key: "services.api.ports[0].name",
			msg: "is required", line: 4, col: 10},
		{name: "post_start command", src: "version = 1\n[services.db]\nimage = \"x\"\n[[services.db.post_start]]\nname = \"seed\"\n",
			key: "services.db.post_start[0].command", msg: "is required", line: 4, col: 15},

		// FR-6 driver inference
		{name: "no driver", src: "version = 1\n[services.api]\nrestart = \"no\"\n", key: "services.api", msg: "needs exactly one of run, image or url", line: 2, col: 11},
		{name: "two drivers", src: "version = 1\n[services.api]\nrun = \"x\"\nimage = \"y\"\n", key: "services.api", msg: "sets run and image", line: 2, col: 11},
		{name: "wrong driver key", src: "version = 1\n[services.db]\nimage = \"postgres:17\"\nstop_signal = \"SIGINT\"\n", key: "services.db.stop_signal",
			msg: `only applies to process services (set with run), but "db" is a container service (set with image)`, line: 4, col: 1},
		{name: "ports on external", src: "version = 1\n[services.s3]\nurl = \"https://x\"\nports = [\"s3\"]\n", key: "services.s3.ports",
			msg: "does not apply to external services", line: 4, col: 1},

		// FR-7 unknown keys
		{name: "unknown top-level key", src: "version = 1\n[servics.api]\nrun = \"x\"\n", key: "servics",
			msg: `unknown key "servics" here (did you mean "services"?)`, line: 2, col: 2},
		{name: "unknown service key", src: "version = 1\n[services.api]\nrun = \"x\"\ndepend_on = [\"db\"]\n", key: "services.api.depend_on",
			msg: `unknown key "depend_on" in services.api (did you mean "depends_on"?)`, line: 4, col: 1},
		{name: "unknown hook point", src: "version = 1\n[[hooks.provison]]\nrun = \"x\"\n", key: "hooks.provison",
			msg: `unknown hook point "provison" (did you mean "provision"?)`, line: 2, col: 9},
		{name: "unknown volume key", src: "version = 1\n[services.db]\nimage = \"x\"\nvolumes = [\"d:/d\"]\n[volumes.d]\nforks = \"auto\"\n", key: "volumes.d.forks",
			msg: `unknown key "forks" in volumes.d (did you mean "fork"?)`, line: 6, col: 1},

		// FR-2 ports
		{name: "port bad target", src: "version = 1\n[services.db]\nimage = \"x\"\nports = [\"pg:x\"]\n", key: "services.db.ports[0]",
			msg: `container port "x" in "pg:x" is not a port number`, line: 4, col: 10},
		{name: "port bad protocol", src: "version = 1\n[services.db]\nimage = \"x\"\nports = [\"pg:5432/udp\"]\n", key: "services.db.ports[0]",
			msg: `protocol "udp" in "pg:5432/udp" must be http or tcp`, line: 4, col: 10},
		{name: "port duplicate across services", src: "version = 1\n[services.a]\nrun = \"x\"\nports = [\"web\"]\n[services.b]\nrun = \"y\"\nports = [\"web\"]\n",
			key: "services.b.ports[0]", msg: `port "web" is already declared by service "a"`, line: 7, col: 10},
		{name: "target on run service", src: "version = 1\n[services.a]\nrun = \"x\"\nports = [\"web:8080\"]\n", key: "services.a.ports",
			msg: `port "web" has a container port, but "a" is a host process`, line: 4, col: 10},
		{name: "container port without target", src: "version = 1\n[services.db]\nimage = \"x\"\nports = [\"pg\"]\n", key: "services.db.ports",
			msg: `port "pg" needs a container port`, line: 4, col: 10},
		{name: "duplicate offset", src: "version = 1\n[services.a]\nrun = \"x\"\nports = [{ name = \"a\", offset = 1 }, { name = \"b\", offset = 1 }]\n",
			key: "services.a.ports[1].offset", msg: `offset 1 is already used by port "a"`, line: 4, col: 52},
		{name: "offset outside block", src: "version = 1\n[services.a]\nrun = \"x\"\nports = [{ name = \"a\", offset = 10 }]\n", key: "services.a.ports[0].offset",
			msg: "offset 10 is outside the port block", line: 4, col: 24},
		{name: "duplicate port env", src: "version = 1\n[services.a]\nrun = \"x\"\nports = [{ name = \"a\", env = \"PORT\" }, { name = \"b\", env = \"PORT\" }]\n",
			key: "services.a.ports[1].env", msg: `"PORT" is already used by port "a"`, line: 4, col: 54},
		{name: "route not a hostname", src: "version = 1\n[services.a]\nrun = \"x\"\nports = [\"my_port\"]\n", key: "services.a.ports[0]",
			msg: `route "my_port" is not a valid hostname label`, line: 4, col: 10},
		{name: "proxy route on tcp", src: "version = 1\n[services.a]\nrun = \"x\"\nports = [{ name = \"pg\", protocol = \"tcp\", proxy = \"db\" }]\n",
			key: "services.a.ports[0].proxy", msg: "only http ports get a proxy route", line: 4, col: 43},
		{name: "legacy ports table on service", src: "version = 1\n[services.db]\nimage = \"x\"\nports = { 5432 = \"pg\" }\n", key: "services.db.ports",
			msg: `is now an array: ports = ["pg:5432"]`, line: 4, col: 1},

		// FR-3 volumes
		{name: "two owners", src: "version = 1\n[services.a]\nimage = \"x\"\nvolumes = [\"d:/a\"]\n[services.b]\nimage = \"y\"\nvolumes = [\"d:/b\"]\n",
			key: "services.b.volumes", msg: `volume "d" is already mounted by service "a"`, line: 7, col: 12},
		{name: "unmounted volume table", src: "version = 1\n[services.a]\nrun = \"x\"\n[volumes.pgdata]\nfork = \"empty\"\n", key: "volumes.pgdata",
			msg: "is not mounted by any service", line: 4, col: 10},
		{name: "path on run service volume", src: "version = 1\n[services.a]\nrun = \"x\"\nvolumes = [\"store:/data\"]\n", key: "services.a.volumes",
			msg: `volume "store" has a mount path, but "a" is a host process`, line: 4, col: 12},
		{name: "container volume without path", src: "version = 1\n[services.a]\nimage = \"x\"\nvolumes = [\"store\"]\n", key: "services.a.volumes",
			msg: `volume "store" needs the path it is mounted at`, line: 4, col: 12},
		{name: "bind mount on run service", src: "version = 1\n[services.a]\nrun = \"x\"\nvolumes = [\"./fixtures:/f\"]\n", key: "services.a.volumes",
			msg: `bind mount "./fixtures:/f" only applies to container services`, line: 4, col: 12},
		{name: "source snapshot unknown", src: "version = 1\n[services.pg]\nimage = \"postgres\"\nvolumes = [\"pgdata:/d\"]\n[volumes.pgdata]\nsource = \"snapshot:seedd\"\n",
			key: "volumes.pgdata.source", msg: `unknown snapshot "seedd"`, line: 6, col: 1},
		{name: "template fork removed", src: "version = 1\n[services.pg]\nrun = \"x\"\nvolumes = [\"d\"]\n[volumes.d]\nfork = \"template\"\n",
			key: "volumes.d.fork", msg: `must be one of "auto", "snapshot", "clone", "copy", "empty", "shared"; got "template"`, line: 6, col: 1},
		{name: "pg-database removed", src: "version = 1\n[services.pg]\nimage = \"postgres:18\"\nvolumes = [\"d:/d\"]\n[volumes.d]\nkind = \"pg-database\"\n",
			key: "volumes.d.kind", msg: `"pg-database" was removed`, line: 6, col: 1},
		{name: "snapshot volume unknown", src: "version = 1\n[snapshots.s]\nvolumes = [\"nope\"]\ninputs = [\"x\"]\n", key: "snapshots.s.volumes",
			msg: `unknown volume "nope"`, line: 3, col: 12},
		{name: "snapshot services unknown", src: "version = 1\n[snapshots.s]\nservices = [\"db\"]\ninputs = [\"x\"]\n", key: "snapshots.s.services",
			msg: `unknown service "db"`, line: 3, col: 13},

		// FR-6 post_start / pre_stop, FR-11 hooks and graph
		{name: "post_start on run service", src: "version = 1\n[services.api]\nrun = \"x\"\n[[services.api.post_start]]\ncommand = \"migrate\"\n",
			key: "services.api.post_start", msg: `"api" is a host process, so use a provision hook with depends_on = ["api"]`, line: 4, col: 16},
		{name: "in on hook", src: "version = 1\n[services.pg]\nimage = \"postgres\"\n[[hooks.provision]]\nrun = \"migrate\"\nin = \"pg\"\ndepends_on = [\"pg\"]\n",
			key: "hooks.provision[0].in", msg: `was removed; a command inside a container is [[services.pg.post_start]]`, line: 6, col: 1},
		{name: "depends_on on create hook", src: "version = 1\n[services.pg]\nimage = \"postgres\"\nports = [\"pg:5432/tcp\"]\n[[hooks.create]]\nrun = \"x\"\ndepends_on = [\"pg\"]\n",
			key: "hooks.create[0].depends_on", msg: "create hooks run before any service starts", line: 7, col: 1},
		{name: "depends_on on ready hook", src: "version = 1\n[services.pg]\nrun = \"x\"\n[[hooks.ready]]\nrun = \"x\"\ndepends_on = [\"pg\"]\n",
			key: "hooks.ready[0].depends_on", msg: "only applies to provision hooks; ready hooks run when every service is already up", line: 6, col: 1},
		{name: "service depends on non-provision hook", src: "version = 1\n[[hooks.ready]]\nname = \"warm\"\nrun = \"x\"\n[services.api]\nrun = \"x\"\ndepends_on = [\"warm\"]\n",
			key: "services.api.depends_on", msg: `"warm" is a ready hook; a service can only depend on services and provision hooks`, line: 7, col: 15},
		{name: "depends_on unknown", src: "version = 1\n[services.api]\nrun = \"x\"\n[services.worker]\nrun = \"y\"\ndepends_on = [\"wrker\"]\n",
			key: "services.worker.depends_on", msg: `unknown service or provision hook "wrker" (did you mean "worker"?)`, line: 6, col: 15},
		{name: "hook depends_on unknown", src: "version = 1\n[services.db]\nrun = \"x\"\n[[hooks.provision]]\nrun = \"m\"\ndepends_on = [\"dbb\"]\n",
			key: "hooks.provision[0].depends_on", msg: `unknown service "dbb" (did you mean "db"?)`, line: 6, col: 15},
		{name: "ambiguous hook name", src: "version = 1\n[services.db]\nrun = \"x\"\n[[hooks.provision]]\nrun = \"m\"\ndepends_on = [\"db\"]\n[[hooks.provision]]\nrun = \"m\"\ndepends_on = [\"db\"]\n[services.api]\nrun = \"y\"\ndepends_on = [\"m\"]\n",
			key: "services.api.depends_on", msg: `ambiguous hook name "m"`, line: 12, col: 15},
		{name: "depends_on cycle", src: "version = 1\n[services.a]\nrun = \"x\"\ndepends_on = [\"b\"]\n[services.b]\nrun = \"y\"\ndepends_on = [\"a\"]\n",
			key: "services.a.depends_on", msg: "depends_on cycle: a -> b -> a", line: 4, col: 1},
		{name: "service hook service cycle", src: "version = 1\n[services.db]\nrun = \"x\"\ndepends_on = [\"seed\"]\n[[hooks.provision]]\nname = \"migrate\"\nrun = \"m\"\ndepends_on = [\"db\"]\n[[hooks.provision]]\nname = \"seed\"\nrun = \"s\"\n",
			key: "services.db.depends_on", msg: `depends_on cycle: db -> provision hook "seed" -> provision hook "migrate" -> db`, line: 4, col: 1},
		{name: "self dependency", src: "version = 1\n[services.a]\nrun = \"x\"\ndepends_on = [\"a\"]\n", key: "services.a.depends_on",
			msg: "a service cannot depend on itself", line: 4, col: 15},
		{name: "provision hook without depends_on warns", src: "version = 1\n[services.a]\nrun = \"x\"\n[[hooks.provision]]\nrun = \"m\"\n",
			key: "hooks.provision[0]", msg: "has no depends_on", line: 4, col: 9, errors: -1, warning: true},
		{name: "healthcheck tcp unknown port", src: "version = 1\n[services.r]\nrun = \"x\"\nhealthcheck = { tcp = \"redis\" }\n",
			key: "services.r.healthcheck.tcp", msg: `unknown port "redis"`, line: 4, col: 17},
		{name: "healthcheck http path needs http port on the service", src: "version = 1\n[services.a]\nrun = \"x\"\nports = [\"web\"]\n[services.b]\nrun = \"y\"\nhealthcheck = { http = \"/healthz\" }\n",
			key: "services.b.healthcheck.http", msg: `a path needs an http port on service "b"`, line: 7, col: 17},
		{name: "exec_services unknown", src: "version = 1\n[services.api]\nrun = \"x\"\n[agent]\nexec_services = [\"ap\"]\n", key: "agent.exec_services",
			msg: `unknown service "ap" (did you mean "api"?)`, line: 5, col: 18},
		{name: "snapshot from cycle", src: "version = 1\n[snapshots.a]\nfrom = \"b\"\ninputs = [\"x\"]\n[snapshots.b]\nfrom = \"a\"\ninputs = [\"y\"]\n",
			key: "snapshots.a.from", msg: "from cycle: a -> b -> a", line: 3, col: 1},

		// FR-9 profiles
		{name: "depends_on unselected service", src: "version = 1\n[services.worker]\nrun = \"w\"\nprofiles = [\"full\", \"debug\"]\n[services.api]\nrun = \"a\"\ndepends_on = [\"worker\"]\n",
			key: "services.api.depends_on", msg: `service "worker" is only in profiles "full", "debug"; select one with --profile`, line: 7, col: 15},
		{name: "hook depends_on unselected service", src: "version = 1\n[services.db]\nimage = \"x\"\nprofiles = [\"full\"]\n[[hooks.provision]]\nrun = \"m\"\ndepends_on = [\"db\"]\n",
			key: "hooks.provision[0].depends_on", msg: `service "db" is only in profile "full"`, line: 7, col: 15},
		{name: "snapshot volume of unselected service", src: "version = 1\n[services.db]\nimage = \"x\"\nvolumes = [\"d:/d\"]\nprofiles = [\"full\"]\n[snapshots.s]\nvolumes = [\"d\"]\ninputs = [\"x\"]\n",
			key: "snapshots.s.volumes", msg: `volume "d" belongs to "db", which is only in profile "full"`, line: 7, col: 12},
		{name: "bad profile name", src: "version = 1\n[services.w]\nrun = \"x\"\nprofiles = [\"Full Stack\"]\n", key: "services.w.profiles",
			msg: `profile name "Full Stack" must start with a letter`, line: 4, col: 13},

		// FR-7 secrets
		{name: "secret two sources", src: "version = 1\n[secrets.X]\nref = \"op://a/b\"\ngenerate = true\n", key: "secrets.X",
			msg: "sets ref and generate; a secret has exactly one source", line: 2, col: 10},
		{name: "secret unknown ref scheme", src: "version = 1\n[secrets.X]\nref = \"aws://a/b\"\n", key: "secrets.X.ref",
			msg: `"aws://a/b" must start with one of op://, doppler://, infisical://, vault://, cmd:`, line: 3, col: 1},
		{name: "secret bad name", src: "version = 1\n[secrets.stripe-key]\n", key: "secrets.stripe-key",
			msg: `secret name "stripe-key" must be an environment variable name`, line: 2, col: 10},
		{name: "secrets list undeclared", src: "version = 1\n[services.api]\nrun = \"x\"\nsecrets = [\"Y\"]\n", key: "services.api.secrets",
			msg: `unknown secret "Y"; declare it as [secrets.Y]`, line: 4, col: 12},
		{name: "legacy secrets table", src: "version = 1\n[secrets]\nprovider = \"1password\"\nrefs = { A = \"op://x\" }\n", key: "secrets.provider",
			msg: "is now one table per secret: [secrets.NAME]", line: 3, col: 1, errors: 2},
		{name: "legacy secrets bool", src: "version = 1\n[services.api]\nrun = \"x\"\nsecrets = true\n", key: "services.api.secrets",
			msg: `is now a list of secret names: secrets = ["NAME"]`, line: 4, col: 1},

		// FR-10 templates
		{name: "unknown template name", src: "version = 1\n[services.api]\nrun = \"serve --port {{ ports.apii }}\"\nports = [\"api\"]\n",
			key: "services.api.run", msg: `unknown template name "ports.apii" (did you mean "ports.api"?)`, line: 3, col: 21},
		{name: "secret not in list", src: "version = 1\n[secrets.STRIPE_KEY]\n[services.api]\nrun = \"serve\"\nenvironment = { KEY = \"{{ secrets.STRIPE_KEY }}\" }\n",
			key: "services.api.environment.KEY", msg: `{{ secrets.STRIPE_KEY }}: "STRIPE_KEY" is not in the secrets list of service "api"; add secrets = ["STRIPE_KEY"]`, line: 5, col: 24},
		{name: "unknown secret in template", src: "version = 1\n[secrets.STRIPE_KEY]\n[services.api]\nrun = \"serve\"\nsecrets = [\"STRIPE_KEY\"]\nenvironment = { KEY = \"{{ secrets.STRIPE }}\" }\n",
			key: "services.api.environment.KEY", msg: `unknown secret "STRIPE"`, line: 6, col: 24},
		{name: "secret in env_file not listed", src: "version = 1\n[secrets.S]\ngenerate = true\n[env_file]\nenvironment = { S = \"{{ secrets.S }}\" }\n",
			key: "env_file.environment.S", msg: `"S" is not in the secrets list of [env_file]`, line: 5, col: 22},
		{name: "secret elsewhere", src: "version = 1\n[secrets.S]\ngenerate = true\n[agent]\nnotes = \"{{ secrets.S }}\"\n",
			key: "agent.notes", msg: "secrets are only available in services, hooks", line: 5, col: 10},
		{name: "secret in post_start not listed", src: "version = 1\n[secrets.S]\n[services.db]\nimage = \"x\"\nsecrets = [\"S\"]\n[[services.db.post_start]]\ncommand = \"seed {{ secrets.S }}\"\n",
			key: "services.db.post_start[0].command", msg: `is not in the secrets list of post_start entry "seed {{ secrets.S }}" of service "db"`, line: 7, col: 17},
		{name: "route outside proxy.host", src: "version = 1\n[services.api]\nrun = \"echo {{ route }}\"\n", key: "services.api.run",
			msg: "{{ route }} is only available in proxy.host", line: 3, col: 13},
		{name: "volume url not set", src: "version = 1\n[services.pg]\nrun = \"postgres\"\nvolumes = [\"pgdata\"]\n[env_file]\nenvironment = { DATABASE_URL = \"{{ volumes.pgdata.url }}\" }\n",
			key: "env_file.environment.DATABASE_URL", msg: "volumes.pgdata has no url; set url in [volumes.pgdata]", line: 6, col: 33},
		{name: "legacy data template", src: "version = 1\n[services.pg]\nrun = \"postgres\"\nvolumes = [\"pgdata\"]\n[env_file]\nenvironment = { P = \"{{ data.pgdata.path }}\" }\n",
			key: "env_file.environment.P", msg: "{{ data.pgdata.path }} is now {{ volumes.pgdata.path }}", line: 6, col: 22},
		{name: "proxy url of tcp port", src: "version = 1\n[services.a]\nrun = \"echo {{ proxy.pg.url }}\"\nports = [{ name = \"pg\", protocol = \"tcp\" }]\n",
			key: "services.a.run", msg: `unknown template name "proxy.pg.url"`, line: 3, col: 13},
		{name: "malformed template", src: "version = 1\n[services.a]\nrun = \"echo {{ ports.api\"\nports = [\"api\"]\n", key: "services.a.run",
			msg: `malformed template: unclosed "{{"`, line: 3, col: 13},
		{name: "template in multi-line string", src: "version = 1\n[agent]\nnotes = \"\"\"\nfirst line\nuse {{ ports.nope }} here\n\"\"\"\n",
			key: "agent.notes", msg: `unknown template name "ports.nope"`, line: 5, col: 5},
		{name: "volume url refers to itself", src: "version = 1\n[services.pg]\nrun = \"x\"\nvolumes = [\"pg\"]\n[volumes.pg]\nurl = \"{{ volumes.pg.url }}\"\n",
			key: "volumes.pg.url", msg: "refers to itself", line: 6, col: 8},
		{name: "name is a plain template", src: "version = 1\n[agent]\nnotes = \"project {{ name }}\"\nname = 5\n",
			key: "agent.name", msg: `unknown key "name"`, line: 4, col: 1},
		{name: "literal escape is fine", src: "version = 1\n[agent]\nnotes = 'write {{ \"{{\" }} ports.x }}'\n" + "name = 5\n",
			key: "agent.name", msg: `unknown key "name"`, line: 4, col: 1},

		// FR-13 earlier shape
		{name: "legacy ports table", src: "version = 1\n[ports.pg]\nprotocol = \"tcp\"\n[services.db]\nimage = \"x\"\nports = { 5432 = \"pg\" }\n", key: "ports.pg",
			msg: `ports moved onto services: declare ports = ["pg"] (or [[services.db.ports]] with name = "pg")`, line: 2, col: 8, errors: 2},
		{name: "legacy data table", src: "version = 1\n[services.pg]\nimage = \"x\"\ndata = \"pgdata\"\n[data.pgdata]\nkind = \"dir\"\nservice = \"pg\"\nmount = \"/d\"\n",
			key: "data.pgdata", msg: `is now [volumes.pgdata], mounted by its service with volumes = ["pgdata:/d"]`, line: 5, col: 7, errors: 2},
		{name: "legacy service data", src: "version = 1\n[services.pg]\nrun = \"x\"\ndata = \"pgdata\"\n", key: "services.pg.data",
			msg: `is now volumes = ["pgdata:<mount>"] (or ["pgdata"] for a host process)`, line: 4, col: 1},
		{name: "legacy stage", src: "version = 1\n[services.api]\nrun = \"x\"\nstage = \"infra\"\n", key: "services.api.stage",
			msg: "was removed; a service a provision hook depends_on starts before provisioning", line: 4, col: 1},
		{name: "legacy ready", src: "version = 1\n[services.api]\nrun = \"x\"\nready = { http = \"/\" }\n", key: "services.api.ready", msg: "is now healthcheck", line: 4, col: 1},
		{name: "legacy env", src: "version = 1\n[services.api]\nrun = \"x\"\nenv = { A = \"b\" }\n", key: "services.api.env", msg: "is now environment", line: 4, col: 1},
		{name: "legacy cwd", src: "version = 1\n[services.api]\nrun = \"x\"\ncwd = \"sub\"\n", key: "services.api.cwd", msg: "is now working_dir", line: 4, col: 1},
		{name: "legacy stop_timeout", src: "version = 1\n[services.api]\nrun = \"x\"\nstop_timeout = \"5s\"\n", key: "services.api.stop_timeout", msg: "is now stop_grace_period", line: 4, col: 1},
		{name: "legacy hook env and cwd", src: "version = 1\n[[hooks.create]]\nrun = \"x\"\nenv = { A = \"b\" }\ncwd = \"sub\"\n", key: "hooks.create[0].cwd", msg: "is now working_dir", line: 5, col: 1, errors: 2},
		{name: "legacy compose service", src: "version = 1\n[services.db]\ncompose = \"db\"\n", key: "services.db.compose",
			msg: `Compose services come from include = ["docker-compose.yml"] (PRD 010)`, line: 3, col: 1},
		{name: "legacy compose table", src: "version = 1\n[compose]\nfiles = [\"docker-compose.yml\"]\n", key: "compose",
			msg: `is now include = ["docker-compose.yml"]`, line: 2, col: 2},
		{name: "legacy extends", src: "version = 1\nextends = \"../spwn.base.toml\"\n", key: "extends", msg: "is now include", line: 2, col: 1},
		{name: "legacy profiles table", src: "version = 1\n[services.worker]\nrun = \"x\"\n[profiles.light.services]\nworker = false\n",
			key: "profiles.light", msg: `profile overlays were removed; put profiles = ["light"] on each service of the profile`, line: 4, col: 11},
		{name: "legacy env_file vars", src: "version = 1\n[env_file]\nvars = { A = \"b\" }\ninclude_secrets = true\n", key: "env_file.vars",
			msg: "is now environment", line: 3, col: 1, errors: 2},
		{name: "legacy snapshot data", src: "version = 1\n[snapshots.s]\ndata = [\"x\"]\ninputs = [\"x\"]\n", key: "snapshots.s.data", msg: "is now volumes", line: 3, col: 1},
		{name: "missing compose include", src: "version = 1\ninclude = [\"docker-compose.yml\"]\n", key: "include[0]", msg: "no such file", line: 2, col: 12},

		// FR-12, FR-13 of PRD 001
		{name: "service disabled in base file", src: "version = 1\n[services]\nworker = false\n", key: "services.worker",
			msg: "only makes sense in spwn.local.toml", line: 3, col: 1, errors: -1, warning: true},

		// FR-11 syntax errors keep the parser's position
		{name: "duplicate key", src: "version = 1\nname = \"a\"\nname = \"b\"\n", key: "", msg: "", line: 3},
		{name: "invalid utf-8", src: "version = 1\nname = \"\xff\"\n", key: "", msg: "", line: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, diags := loadString(t, tt.src)
			wantSev := SeverityError
			if tt.warning {
				wantSev = SeverityWarning
			}
			found := false
			for _, d := range diags {
				if d.Severity == wantSev && (tt.key == "" || d.Key == tt.key) && strings.Contains(d.Message, tt.msg) &&
					d.Position.Line == tt.line && (tt.col == 0 || d.Position.Column == tt.col) {
					found = true
				}
			}
			if !found {
				t.Fatalf("no %s %s at %d:%d with %q; got:%s", wantSev, tt.key, tt.line, tt.col, tt.msg, dump(diags))
			}
			want := tt.errors
			switch want {
			case 0:
				want = 1
			case -1:
				want = 0
			}
			if got := len(errorsOf(diags)); got != want {
				t.Fatalf("got %d errors, want %d:%s", got, want, dump(diags))
			}
		})
	}
}

func TestAllErrorsInOnePass(t *testing.T) {
	src := `version = 1
name = "Bad_Name"

[services.api]
run = "serve {{ ports.nope }}"
restart = "sometimes"

[services.worker]
run = "work"
depends_on = ["wrker"]

[limits]
idle = "soon"
`
	_, diags := loadString(t, src)
	errs := errorsOf(diags)
	wantKeys := []string{"name", "services.api.restart", "services.worker.depends_on", "limits.idle", "services.api.run"}
	if len(errs) != len(wantKeys) {
		t.Fatalf("got %d errors, want %d:%s", len(errs), len(wantKeys), dump(diags))
	}
	for _, k := range wantKeys {
		ok := false
		for _, d := range errs {
			ok = ok || d.Key == k
		}
		if !ok {
			t.Errorf("no error for %s:%s", k, dump(diags))
		}
	}
	for i := 1; i < len(diags); i++ {
		if diags[i].Position.Line < diags[i-1].Position.Line {
			t.Fatalf("diagnostics are not sorted by position:%s", dump(diags))
		}
	}
}

func TestSecretsAllowed(t *testing.T) {
	src := `version = 1
[secrets.STRIPE_KEY]
[secrets.SESSION_SECRET]
generate = true
[secrets.OPTIONAL]
environment = "OPT_FROM_SHELL"
required = false
[services.api]
run = "serve"
secrets = ["STRIPE_KEY", "SESSION_SECRET"]
environment = { KEY = "{{ secrets.STRIPE_KEY }}", S = "{{ secrets.SESSION_SECRET }}" }
[services.db]
image = "postgres"
secrets = ["STRIPE_KEY"]
[[services.db.post_start]]
command = "seed {{ secrets.OPTIONAL }}"
secrets = ["OPTIONAL"]
[[hooks.ready]]
run = "notify {{ secrets.STRIPE_KEY }}"
secrets = ["STRIPE_KEY"]
[env_file]
secrets = ["STRIPE_KEY"]
environment = { K = "{{ secrets.STRIPE_KEY }}" }
`
	s := mustLoad(t, src)
	if got := s.Secrets["OPTIONAL"]; got.Environment != "OPT_FROM_SHELL" || got.Required || got.Source() != "environment" {
		t.Errorf("OPTIONAL = %+v", got)
	}
	if got := s.Secrets["STRIPE_KEY"]; got.Environment != "STRIPE_KEY" || !got.Required {
		t.Errorf("STRIPE_KEY = %+v", got)
	}
	if got := s.Services["db"].PostStart[0]; got.Name != "seed {{ secrets.OPTIONAL }}" || got.Timeout != 10*time.Minute ||
		got.OnFail != OnFailAbort || !reflect.DeepEqual(got.Secrets, []string{"OPTIONAL"}) || got.Kind != PostStart || got.Service != "db" {
		t.Errorf("post_start = %+v", got)
	}
}

func TestDisabledServiceDropped(t *testing.T) {
	s, diags := loadString(t, "version = 1\n[services]\nworker = false\napi = { run = \"x\" }\n")
	if s == nil {
		t.Fatalf("spec is nil:%s", dump(diags))
	}
	if _, ok := s.Services["worker"]; ok {
		t.Error("disabled service is still in the spec")
	}
	if s.Services["api"] == nil {
		t.Error("api is missing")
	}
}

func TestInlineAndDottedDecodeAlike(t *testing.T) {
	inline, d1 := loadString(t, "version = 1\n[services.api]\nrun = \"x\"\nports = [{ name = \"api\", env = \"PORT\" }]\nhealthcheck = { http = \"/\", timeout = \"5s\" }\n")
	dotted, d2 := loadString(t, "version = 1\n[services.api]\nrun = \"x\"\n[[services.api.ports]]\nname = \"api\"\nenv = \"PORT\"\n[services.api.healthcheck]\nhttp = \"/\"\ntimeout = \"5s\"\n")
	if inline == nil || dotted == nil {
		t.Fatalf("load failed:%s%s", dump(d1), dump(d2))
	}
	if !reflect.DeepEqual(inline.Services, dotted.Services) || !reflect.DeepEqual(inline.Ports, dotted.Ports) {
		t.Fatalf("inline %+v %+v != dotted %+v %+v", inline.Services["api"], inline.Ports, dotted.Services["api"], dotted.Ports)
	}
	if got := dotted.Origin["services.api.healthcheck.http"]; got.Line != 8 {
		t.Errorf("dotted healthcheck.http origin line = %d, want 8", got.Line)
	}
	if got := dotted.Origin["services.api.ports[0].env"]; got.Line != 6 {
		t.Errorf("dotted ports[0].env origin line = %d, want 6", got.Line)
	}
}

func TestOffsetsFillAroundExplicit(t *testing.T) {
	s := mustLoad(t, "version = 1\n[services.x]\nrun = \"x\"\nports = [\"a\", { name = \"b\", offset = 0 }, \"c\"]\n")
	got := map[string]int{}
	for _, p := range s.Ports {
		got[p.Name] = p.Offset
	}
	if want := map[string]int{"a": 1, "b": 0, "c": 2}; !reflect.DeepEqual(got, want) {
		t.Fatalf("offsets = %v, want %v", got, want)
	}
}

func TestStartGraph(t *testing.T) {
	s := mustLoad(t, `version = 1
[services.db]
image = "postgres"
ports = ["pg:5432/tcp"]
[services.cache]
image = "redis"
ports = ["redis:6379/tcp"]
[services.api]
run = "api"
depends_on = ["cache"]
[services.worker]
run = "worker"
depends_on = ["api"]
[services.s3]
url = "https://s3"
[[hooks.provision]]
name = "migrate"
run = "m"
depends_on = ["db"]
[[hooks.provision]]
name = "seed"
run = "s"
depends_on = ["db"]
`)
	g := s.StartGraph()
	if !reflect.DeepEqual(g.Nodes, []string{"api", "cache", "db", "worker", HookNode(0), HookNode(1)}) {
		t.Errorf("nodes = %v", g.Nodes)
	}
	want := map[string][]string{
		"api": {"cache", HookNode(1)}, "cache": {HookNode(1)}, "worker": {"api", HookNode(1)},
		HookNode(0): {"db"}, HookNode(1): {"db", HookNode(0)},
	}
	if !reflect.DeepEqual(g.Deps, want) {
		t.Errorf("deps = %v\nwant %v", g.Deps, want)
	}
	if !reflect.DeepEqual(g.Infra, map[string]bool{"db": true}) {
		t.Errorf("infra = %v", g.Infra)
	}
	batches, ok := g.Order()
	wantOrder := [][]string{{"db"}, {HookNode(0)}, {HookNode(1)}, {"cache"}, {"api"}, {"worker"}}
	if !ok || !reflect.DeepEqual(batches, wantOrder) {
		t.Errorf("order = %v (ok %v), want %v", batches, ok, wantOrder)
	}
	if c := g.Cycle(); c != nil {
		t.Errorf("cycle = %v", c)
	}
	// Without provision hooks the graph is depends_on alone, and independent services start together.
	s2 := mustLoad(t, "version = 1\n[services.a]\nrun = \"a\"\n[services.b]\nrun = \"b\"\ndepends_on = [\"a\"]\n[services.c]\nrun = \"c\"\n")
	batches, ok = s2.StartGraph().Order()
	if !ok || !reflect.DeepEqual(batches, [][]string{{"a", "c"}, {"b"}}) {
		t.Errorf("order without hooks = %v", batches)
	}
}

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestIncludeMerge is PRD 014 FR-8 and decision 1: a .toml base merges before the file that includes it, tables
// merge key by key, arrays of tables append, spwn.local.toml merges last and may disable a service.
func TestIncludeMerge(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"spwn.base.toml": `
[[hooks.create]]
run = "base deps"

[services.db]
image = "postgres:17"
ports = ["pg:5432/tcp"]
volumes = ["pgdata:/var/lib/postgresql/data"]

[services.worker]
run = "work"

[limits]
max_envs = 3
idle = "3h"
`,
		"spwn.toml": `version = 1
include = ["spwn.base.toml"]

[[hooks.create]]
run = "main deps"

[services.api]
run = "api"
ports = ["api"]
environment = { A = "main" }

[limits]
idle = "1h"
`,
		"spwn.local.toml": `
[services]
worker = false

[services.api]
environment = { A = "local", B = "local" }

[[services.api.ports]]
name = "debug"
`,
	})
	s, diags, err := Load(context.Background(), filepath.Join(dir, FileName), LoadOptions{LocalOverrides: true})
	if err != nil {
		t.Fatal(err)
	}
	if s == nil || len(diags) != 0 {
		t.Fatalf("want a clean spec, got:%s", dump(diags))
	}
	check := func(name string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", name, got, want)
		}
	}
	check("include", s.Include, []string{"spwn.base.toml"})
	var runs []string
	for _, h := range s.Hooks[HookCreate] {
		runs = append(runs, h.Run)
	}
	check("hooks appended in layer order", runs, []string{"base deps", "main deps"})
	check("services", s.ServiceNames(), []string{"api", "db"})
	check("db from the base", s.Services["db"].Image, "postgres:17")
	check("api environment merged, later wins", s.Services["api"].Environment, map[string]string{"A": "local", "B": "local"})
	var portNames []string
	for _, p := range s.PortsOf("api") {
		portNames = append(portNames, p.Name)
	}
	check("ports appended", portNames, []string{"api", "debug"})
	check("limits merged", s.Limits.MaxEnvs, 3)
	check("limits later wins", s.Limits.Idle, time.Hour)
	check("origin of db.image", s.Origin["services.db.image"].File, filepath.Join(dir, "spwn.base.toml"))
	check("origin of api.environment.A", s.Origin["services.api.environment.A"].File, filepath.Join(dir, LocalFileName))
	check("origin of hooks.create[1].run", s.Origin["hooks.create[1].run"], Position{File: filepath.Join(dir, FileName), Line: 5, Column: 1})
}

// TestIncludeDiagnosticsNameTheLayer: a problem with a value set in a base, or in spwn.local.toml, is reported at
// that file and line; include cycles and missing includes are errors.
func TestIncludeDiagnosticsNameTheLayer(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"base/spwn.base.toml": "[services.db]\nimage = \"postgres:17\"\nports = [\"pg\"]\n",
		"spwn.toml":           "version = 1\ninclude = [\"base/spwn.base.toml\"]\n[[hooks.create]]\nrun = \"x\"\n",
		"spwn.local.toml":     "[[hooks.create]]\nrun = \"y\"\ntimeout = \"soon\"\n",
	})
	_, diags, err := Load(context.Background(), filepath.Join(dir, FileName), LoadOptions{LocalOverrides: true})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Position{
		"services.db.ports":       {File: filepath.Join(dir, "base", "spwn.base.toml"), Line: 3, Column: 10},
		"hooks.create[1].timeout": {File: filepath.Join(dir, LocalFileName), Line: 3, Column: 1},
	}
	for key, pos := range want {
		found := false
		for _, d := range diags {
			if d.Key == key && d.Position == pos {
				found = true
			}
		}
		if !found {
			t.Errorf("no diagnostic for %s at %s:%d:%d; got:%s", key, pos.File, pos.Line, pos.Column, dump(diags))
		}
	}
	if n := len(errorsOf(diags)); n != 2 {
		t.Errorf("got %d errors, want 2:%s", n, dump(diags))
	}

	t.Run("cycle", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"a.toml":    "include = [\"b.toml\"]\n",
			"b.toml":    "include = [\"a.toml\"]\n",
			"spwn.toml": "version = 1\ninclude = [\"a.toml\"]\n",
		})
		_, diags, err := Load(context.Background(), filepath.Join(dir, FileName), LoadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, d := range diags {
			if d.Key == "include[0]" && d.Position.File == filepath.Join(dir, "b.toml") && strings.Contains(d.Message, "include cycle: a.toml -> b.toml -> a.toml") {
				found = true
			}
		}
		if !found {
			t.Errorf("no cycle diagnostic in b.toml; got:%s", dump(diags))
		}
	})
	t.Run("missing include", func(t *testing.T) {
		_, diags := loadString(t, "version = 1\ninclude = [\"nope.toml\"]\n")
		if len(errorsOf(diags)) != 1 || !strings.Contains(diags[0].Message, "no such file") {
			t.Errorf("got:%s", dump(diags))
		}
	})
	t.Run("local file disables without a warning", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"spwn.toml":       "version = 1\n[services.api]\nrun = \"x\"\n[services.worker]\nrun = \"y\"\n",
			"spwn.local.toml": "[services]\nworker = false\n",
		})
		s, diags, err := Load(context.Background(), filepath.Join(dir, FileName), LoadOptions{LocalOverrides: true})
		if err != nil || s == nil || len(diags) != 0 {
			t.Fatalf("want a clean spec, got %v:%s", err, dump(diags))
		}
		if _, ok := s.Services["worker"]; ok {
			t.Error("worker is still in the spec")
		}
		// Without LocalOverrides the local file is ignored.
		s, _, _ = Load(context.Background(), filepath.Join(dir, FileName), LoadOptions{})
		if s == nil || s.Services["worker"] == nil {
			t.Error("worker dropped although spwn.local.toml was not requested")
		}
	})
	t.Run("missing file is an I/O error", func(t *testing.T) {
		if _, _, err := Load(context.Background(), filepath.Join(t.TempDir(), FileName), LoadOptions{}); err == nil {
			t.Fatal("want an error")
		}
	})
}

func TestFind(t *testing.T) {
	ctx := context.Background()
	t.Run("not in a repository", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := Find(ctx, dir); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte("version = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := Find(ctx, dir)
		if err != nil || got != filepath.Join(dir, FileName) {
			t.Fatalf("Find = %q, %v", got, err)
		}
	})
	t.Run("git root from a subdirectory", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not installed")
		}
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		sub := filepath.Join(dir, "a", "b")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte("version = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := Find(ctx, sub)
		if err != nil || got != filepath.Join(dir, FileName) {
			t.Fatalf("Find = %q, %v; want %q", got, err, filepath.Join(dir, FileName))
		}
	})
}

func TestFormatDiagnostic(t *testing.T) {
	d := Diagnostic{Severity: SeverityError, Key: "services.worker.depends_on", Message: `unknown service "wrker" (did you mean "worker"?)`,
		Position: Position{File: "spwn.toml", Line: 41, Column: 1}}
	want := `spwn.toml:41:1: error: services.worker.depends_on: unknown service "wrker" (did you mean "worker"?)`
	if got := FormatDiagnostic(d); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	d.Key = ""
	if got := FormatDiagnostic(d); got != `spwn.toml:41:1: error: unknown service "wrker" (did you mean "worker"?)` {
		t.Fatalf("keyless: got %q", got)
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"10s": 10 * time.Second, "7d": 7 * 24 * time.Hour, "1d12h": 36 * time.Hour, "500ms": 500 * time.Millisecond} {
		got, err := parseDuration(in)
		if err != nil || got != want {
			t.Errorf("parseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "soon", "1d2", "d"} {
		if _, err := parseDuration(in); err == nil {
			t.Errorf("parseDuration(%q) succeeded, want an error", in)
		}
	}
}
