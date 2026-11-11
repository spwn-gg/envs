package config

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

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
	for _, name := range []string{"minimal.toml", "full.toml"} {
		t.Run(name, func(t *testing.T) {
			s, diags, err := Load(context.Background(), filepath.Join("testdata", name), LoadOptions{})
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
	check("Shell", s.Shell, []string{"sh", "-c"})
	check("Ports", s.Ports, []Port{{Name: "web", Env: "PORT", Offset: 0, Protocol: ProtocolHTTP, Route: "web"}})
	check("BlockSize", s.BlockSize(), 10)
	check("Proxy", s.Proxy, Proxy{Enabled: true, Domain: "localhost", Host: "{{ route }}.{{ env.slug }}.{{ domain }}", Listen: 8642})
	check("Hooks", s.Hooks, map[HookPoint][]Hook{HookCreate: {{
		Point: HookCreate, Name: "npm ci", Run: "npm ci", Cwd: "{{ worktree.path }}", Env: map[string]string{},
		Timeout: 10 * time.Minute, OnFail: OnFailAbort,
	}}})
	check("Services", s.Services, map[string]*Service{"web": {
		Name: "web", Driver: DriverProcess, Stage: StageApp, Env: map[string]string{}, Restart: RestartOnFailure,
		Run: "npm run dev", Cwd: "{{ worktree.path }}", StopSignal: "SIGTERM", StopTimeout: 10 * time.Second,
		Ready: &Ready{HTTP: "/", Timeout: 60 * time.Second, Interval: 500 * time.Millisecond},
	}})
	check("Compose", s.Compose, Compose{Files: []string{"docker-compose.yml"}, Project: "{{ name }}-{{ env.slug }}", Include: "listed"})
	check("Data", s.Data, map[string]*Data{})
	check("Snapshots", s.Snapshots, map[string]*Snapshot{})
	check("Fork", s.Fork, Fork{Worktree: "clone", Branch: "spwn/{{ env.slug }}", RerunCreate: false})
	check("Secrets", s.Secrets, Secrets{Provider: "env", File: ".env.secrets", Refs: map[string]string{}, Required: true})
	check("EnvFile", s.EnvFile, EnvFile{Path: ".spwn/env", Format: "dotenv", Vars: map[string]string{}})
	check("Agent", s.Agent, Agent{
		Tools:    []string{"env_status", "env_logs", "env_exec", "env_reset", "env_snapshot", "env_fork", "env_lock", "env_unlock"},
		MaxForks: 4, ExecServices: []string{"web"}, LogsTail: 200, ContextFile: ".spwn/AGENT.md",
	})
	check("Limits", s.Limits, Limits{MaxEnvs: 8, Active: 0, LockIdle: 30 * time.Minute, Idle: 4 * time.Hour, TTL: 7 * 24 * time.Hour})
	check("Profiles", s.Profiles, map[string]Profile{})
	check("Integrations", s.Integrations, Integrations{})
	check("Remote", s.Remote, Remote{})
	check("Origin services.web.run", s.Origin["services.web.run"], Position{File: s.File, Line: 10, Column: 1})
	check("Origin hooks.create[0].run", s.Origin["hooks.create[0].run"], Position{File: s.File, Line: 7, Column: 1})
}

func TestFullExampleResolved(t *testing.T) {
	s, diags, err := Load(context.Background(), filepath.Join("testdata", "full.toml"), LoadOptions{})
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
		{Name: "api", Env: "PORT", Offset: 0, Protocol: ProtocolHTTP, Route: "api"},
		{Name: "metrics", Env: "METRICS_PORT", Offset: 1, Protocol: ProtocolHTTP},
		{Name: "pg", Env: "PGPORT", Offset: 2, Protocol: ProtocolTCP},
		{Name: "redis", Env: "REDIS_PORT", Offset: 3, Protocol: ProtocolTCP},
	})
	check("postgres driver", s.Services["postgres"].Driver, DriverContainer)
	check("postgres port map", s.Services["postgres"].PortMap, map[int]string{5432: "pg"})
	check("api ready", s.Services["api"].Ready, &Ready{HTTP: "/healthz", Timeout: 90 * time.Second, Interval: 500 * time.Millisecond})
	check("worker depends_on", s.Services["worker"].DependsOn, []string{"api"})
	check("teardown on_fail", s.Hooks[HookTeardown][0].OnFail, OnFailWarn)
	check("create inputs", s.Hooks[HookCreate][0].Inputs, []string{"go.sum"})
	check("pgdata", *s.Data["pgdata"], Data{
		Name: "pgdata", Kind: DataDir, Service: "postgres", Path: "{{ state.dir }}/data/pgdata", Mount: "/var/lib/postgresql/data",
		Source: "snapshot:seeded", Fork: "auto", Quiesce: "auto", URL: "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/orders?sslmode=disable",
	})
	check("pgdata snapshot", s.Data["pgdata"].SourceSnapshot(), "seeded")
	check("redisdata fork", s.Data["redisdata"].Fork, "empty")
	check("seeded", *s.Snapshots["seeded"], Snapshot{
		Name: "seeded", From: "empty", Data: []string{"pgdata"}, Services: []string{"postgres", "redis"},
		Steps:  []string{"go run ./cmd/seed --fixtures db/seeds/dev.yaml"},
		Inputs: []string{"db/migrations/**", "db/seeds/**", "cmd/seed/**"}, Keep: 3, Stale: "rebuild",
	})
	check("secrets provider", s.Secrets.Provider, "1password")
	check("secrets generate", s.Secrets.Generate, []string{"SESSION_SECRET"})
	check("exec services", s.Agent.ExecServices, []string{"api", "postgres", "redis", "worker"})
	check("limits", s.Limits, Limits{MaxEnvs: 6, Active: 1, LockIdle: 20 * time.Minute, Idle: 2 * time.Hour, TTL: 7 * 24 * time.Hour})
	check("profile light", s.Profiles["light"].Raw, map[string]any{"services": map[string]any{"worker": false}})
	check("integrations", s.Integrations, Integrations{ClaudeCode: true, Herdr: true})
}

func TestDiagnostics(t *testing.T) {
	tests := []struct {
		name string
		src  string
		key  string
		msg  string // substring of the message
		line int
		col  int // 0: not checked
		// errors is the expected number of error diagnostics; 0 means exactly 1.
		errors  int
		warning bool
	}{
		// FR-4 types and enums
		{name: "type", src: "version = 1\nname = 5\n", key: "name", msg: "must be a string, got an integer", line: 2, col: 1},
		{name: "bad project name", src: "version = 1\nname = \"Orders_App\"\n", key: "name", msg: "must be lowercase letters", line: 2, col: 1},
		{name: "enum with suggestion", src: "version = 1\n[services.api]\nrun = \"x\"\nstage = \"infr\"\n", key: "services.api.stage",
			msg: `must be one of "infra", "app"; got "infr" (did you mean "infra"?)`, line: 4, col: 1},
		{name: "duration", src: "version = 1\n[[hooks.create]]\nrun = \"x\"\ntimeout = \"10 minutes\"\n", key: "hooks.create[0].timeout",
			msg: `must be a duration such as "10s", "5m" or "7d"; got "10 minutes"`, line: 4, col: 1},
		{name: "active negative", src: "version = 1\n[limits]\nactive = -1\n", key: "limits.active", msg: "must be between 0 and 10000, got -1", line: 3, col: 1},
		{name: "active type", src: "version = 1\n[limits]\nactive = \"one\"\n", key: "limits.active", msg: "must be an integer, got a string", line: 3, col: 1},
		{name: "lock_idle", src: "version = 1\n[limits]\nlock_idle = \"soon\"\n", key: "limits.lock_idle", msg: "must be a duration", line: 3, col: 1},
		{name: "lock_idle zero", src: "version = 1\n[limits]\nlock_idle = \"0s\"\n", key: "limits.lock_idle", msg: "must be greater than zero", line: 3, col: 1},
		{name: "duration days", src: "version = 1\n[limits]\nttl = \"1d12x\"\n", key: "limits.ttl", msg: "must be a duration", line: 3, col: 1},
		{name: "stop signal", src: "version = 1\n[services.api]\nrun = \"x\"\nstop_signal = \"SIGBOGUS\"\n", key: "services.api.stop_signal",
			msg: `"SIGBOGUS" is not a supported signal`, line: 4},
		{name: "bad regex", src: "version = 1\n[services.api]\nrun = \"x\"\nready = { log = \"(\" }\n", key: "services.api.ready.log",
			msg: "is not a valid regular expression", line: 4, col: 11},
		{name: "unknown tool", src: "version = 1\n[agent]\ntools = [\"env_frok\"]\n", key: "agent.tools",
			msg: `unknown tool "env_frok" (did you mean "env_fork"?)`, line: 3, col: 10},

		// FR-5 required keys
		{name: "empty file", src: "", key: "version", msg: "is required", line: 1, col: 1},
		{name: "unsupported version stops", src: "version = 2\n[services.x]\nbogus = 1\n", key: "version", msg: "unsupported version 2", line: 1, col: 1},
		{name: "hook run", src: "version = 1\n[[hooks.create]]\nname = \"x\"\n", key: "hooks.create[0].run", msg: "is required", line: 2, col: 9},
		{name: "data kind", src: "version = 1\n[data.cache]\npath = \"/tmp/c\"\n", key: "data.cache.kind", msg: "is required", line: 2, col: 7},
		{name: "data service", src: "version = 1\n[data.pgdata]\nkind = \"dir\"\n", key: "data.pgdata.service", msg: "is required", line: 2, col: 7},
		{name: "snapshot inputs", src: "version = 1\n[snapshots.seeded]\nsteps = [\"x\"]\n", key: "snapshots.seeded.inputs", msg: "is required", line: 2, col: 12},
		{name: "empty image", src: "version = 1\n[services.db]\nimage = \"\"\n", key: "services.db.image", msg: "must not be empty", line: 3, col: 1},
		{name: "cmd provider needs run", src: "version = 1\n[secrets]\nprovider = \"cmd\"\n", key: "secrets.run", msg: `is required when provider = "cmd"`, line: 3},

		// FR-6 driver inference
		{name: "no driver", src: "version = 1\n[services.api]\nstage = \"app\"\n", key: "services.api", msg: "needs exactly one of run, image, compose or url", line: 2, col: 11},
		{name: "two drivers", src: "version = 1\n[services.api]\nrun = \"x\"\nimage = \"y\"\n", key: "services.api", msg: "sets run and image", line: 2, col: 11},
		{name: "wrong driver key", src: "version = 1\n[services.db]\nimage = \"postgres:17\"\nstop_signal = \"SIGINT\"\n", key: "services.db.stop_signal",
			msg: `only applies to process services (set with run), but "db" is a container service (set with image)`, line: 4, col: 1},
		{name: "ports on process", src: "version = 1\n[ports.pg]\n[services.db]\nrun = \"x\"\nports = { 5432 = \"pg\" }\n", key: "services.db.ports",
			msg: "only applies to container services", line: 5, col: 1},

		// FR-7 unknown keys
		{name: "unknown top-level key", src: "version = 1\n[servics.api]\nrun = \"x\"\n", key: "servics",
			msg: `unknown key "servics" here (did you mean "services"?)`, line: 2, col: 2},
		{name: "unknown service key", src: "version = 1\n[services.api]\nrun = \"x\"\ndepend_on = [\"db\"]\n", key: "services.api.depend_on",
			msg: `unknown key "depend_on" in services.api (did you mean "depends_on"?)`, line: 4, col: 1},
		{name: "unknown hook point", src: "version = 1\n[[hooks.provison]]\nrun = \"x\"\n", key: "hooks.provison",
			msg: `unknown hook point "provison" (did you mean "provision"?)`, line: 2, col: 9},

		// FR-8 cross-references
		{name: "depends_on unknown", src: "version = 1\n[services.api]\nrun = \"x\"\n[services.worker]\nrun = \"y\"\ndepends_on = [\"wrker\"]\n",
			key: "services.worker.depends_on", msg: `unknown service "wrker" (did you mean "worker"?)`, line: 6, col: 15},
		{name: "port map unknown port", src: "version = 1\n[ports.pg]\nprotocol = \"tcp\"\n[services.db]\nimage = \"postgres:17\"\nports = { 5432 = \"pgg\" }\n",
			key: "services.db.ports.5432", msg: `unknown port "pgg" (did you mean "pg"?)`, line: 6, col: 11},
		{name: "port map bad container port", src: "version = 1\n[ports.pg]\n[services.db]\nimage = \"x\"\nports = { abc = \"pg\" }\n",
			key: "services.db.ports.abc", msg: `"abc" is not a container port number`, line: 5, col: 11},
		{name: "ready tcp unknown port", src: "version = 1\n[services.r]\nrun = \"x\"\nready = { tcp = \"redis\" }\n",
			key: "services.r.ready.tcp", msg: `unknown port "redis"`, line: 4, col: 11},
		{name: "service data unknown", src: "version = 1\n[services.pg]\nrun = \"x\"\ndata = \"pgdat\"\n", key: "services.pg.data",
			msg: `unknown data entry "pgdat"`, line: 4, col: 1},
		{name: "data service unknown", src: "version = 1\n[data.pgdata]\nkind = \"dir\"\nservice = \"postgress\"\n", key: "data.pgdata.service",
			msg: `unknown service "postgress"`, line: 4, col: 1},
		{name: "source snapshot unknown", src: "version = 1\n[services.pg]\nrun = \"postgres\"\n[data.pgdata]\nkind = \"dir\"\nservice = \"pg\"\nsource = \"snapshot:seedd\"\n",
			key: "data.pgdata.source", msg: `unknown snapshot "seedd"`, line: 7, col: 1},
		{name: "snapshot data unknown", src: "version = 1\n[snapshots.s]\ndata = [\"nope\"]\ninputs = [\"x\"]\n", key: "snapshots.s.data",
			msg: `unknown data entry "nope"`, line: 3, col: 9},
		{name: "snapshot services unknown", src: "version = 1\n[snapshots.s]\nservices = [\"db\"]\ninputs = [\"x\"]\n", key: "snapshots.s.services",
			msg: `unknown service "db"`, line: 3, col: 13},
		{name: "container data without mount", src: "version = 1\n[services.pg]\nimage = \"postgres\"\ndata = \"pgdata\"\n[data.pgdata]\nkind = \"dir\"\nservice = \"pg\"\n",
			key: "data.pgdata", msg: `is used by container service "pg"`, line: 5},
		{name: "hook in at create", src: "version = 1\n[services.pg]\nimage = \"postgres\"\n[[hooks.create]]\nrun = \"x\"\nin = \"pg\"\n",
			key: "hooks.create[0].in", msg: "create hooks run before services start", line: 6, col: 1},
		{name: "hook in process service", src: "version = 1\n[services.api]\nrun = \"x\"\n[[hooks.provision]]\nrun = \"migrate\"\nin = \"api\"\n",
			key: "hooks.provision[0].in", msg: `service "api" is a process service; in needs a container or compose service`, line: 6, col: 1},
		{name: "exec_services unknown", src: "version = 1\n[services.api]\nrun = \"x\"\n[agent]\nexec_services = [\"ap\"]\n", key: "agent.exec_services",
			msg: `unknown service "ap" (did you mean "api"?)`, line: 5, col: 18},
		{name: "profile unknown service", src: "version = 1\n[services.worker]\nrun = \"x\"\n[profiles.light.services]\nwrker = false\n",
			key: "profiles.light.services.wrker", msg: `unknown service "wrker" (did you mean "worker"?)`, line: 5, col: 1},
		{name: "ready http path needs http port", src: "version = 1\n[ports.pg]\nprotocol = \"tcp\"\n[services.a]\nrun = \"x\"\nready = { http = \"/healthz\" }\n",
			key: "services.a.ready.http", msg: "a path needs an http port", line: 6, col: 11},

		// FR-9 graphs and offsets
		{name: "depends_on cycle", src: "version = 1\n[services.a]\nrun = \"x\"\ndepends_on = [\"b\"]\n[services.b]\nrun = \"y\"\ndepends_on = [\"a\"]\n",
			key: "services.a.depends_on", msg: "depends_on cycle: a -> b -> a", line: 4, col: 1},
		{name: "self dependency", src: "version = 1\n[services.a]\nrun = \"x\"\ndepends_on = [\"a\"]\n", key: "services.a.depends_on",
			msg: "a service cannot depend on itself", line: 4, col: 15},
		{name: "infra depends on app", src: "version = 1\n[services.api]\nrun = \"x\"\n[services.db]\nrun = \"y\"\nstage = \"infra\"\ndepends_on = [\"api\"]\n",
			key: "services.db.depends_on", msg: `infra service "db" cannot depend on app service "api"`, line: 7, col: 15},
		{name: "duplicate offset", src: "version = 1\n[ports.a]\noffset = 1\n[ports.b]\noffset = 1\n", key: "ports.b.offset",
			msg: `offset 1 is already used by port "a"`, line: 5, col: 1},
		{name: "offset outside block", src: "version = 1\n[ports.a]\noffset = 10\n", key: "ports.a.offset",
			msg: "offset 10 is outside the port block", line: 3, col: 1},
		{name: "snapshot from cycle", src: "version = 1\n[snapshots.a]\nfrom = \"b\"\ninputs = [\"x\"]\n[snapshots.b]\nfrom = \"a\"\ninputs = [\"y\"]\n",
			key: "snapshots.a.from", msg: "from cycle: a -> b -> a", line: 3, col: 1},
		{name: "duplicate port env", src: "version = 1\n[ports.a]\nenv = \"PORT\"\n[ports.b]\nenv = \"PORT\"\n", key: "ports.b.env",
			msg: `"PORT" is already used by port "a"`, line: 5, col: 1},
		{name: "route not a hostname", src: "version = 1\n[ports.my_port]\n", key: "ports.my_port", msg: `route "my_port" is not a valid hostname label`, line: 2, col: 8},
		{name: "proxy route on tcp", src: "version = 1\n[ports.pg]\nprotocol = \"tcp\"\nproxy = \"db\"\n", key: "ports.pg.proxy",
			msg: "only http ports get a proxy route", line: 4, col: 1},
		{name: "template fork removed", src: "version = 1\n[services.pg]\nrun = \"x\"\n[data.d]\nkind = \"dir\"\nservice = \"pg\"\nfork = \"template\"\n",
			key: "data.d.fork", msg: `must be one of "auto", "snapshot", "clone", "copy", "empty", "shared"; got "template"`, line: 7, col: 1},
		{name: "pg-database removed", src: "version = 1\n[services.pg]\nimage = \"postgres:18\"\n[data.d]\nkind = \"pg-database\"\nservice = \"pg\"\n",
			key: "data.d.kind", msg: `"pg-database" was removed; run the database as an image or Compose service and give its data a kind = "dir" entry`, line: 5, col: 1},
		{name: "generated secret also in refs", src: "version = 1\n[secrets]\nrefs = { A = \"x\" }\ngenerate = [\"A\"]\n", key: "secrets.generate",
			msg: `"A" is also in refs`, line: 4, col: 13},

		// FR-10 templates
		{name: "unknown template name", src: "version = 1\n[ports.api]\n[services.api]\nrun = \"serve --port {{ ports.apii }}\"\n",
			key: "services.api.run", msg: `unknown template name "ports.apii" (did you mean "ports.api"?)`, line: 4, col: 21},
		{name: "secret without secrets = true", src: "version = 1\n[secrets]\nrefs = { STRIPE_KEY = \"STRIPE_KEY\" }\n[services.api]\nrun = \"serve\"\nenv = { KEY = \"{{ secrets.STRIPE_KEY }}\" }\n",
			key: "services.api.env.KEY", msg: `{{ secrets.STRIPE_KEY }}: needs secrets = true on service "api"`, line: 6, col: 16},
		{name: "unknown secret", src: "version = 1\n[secrets]\nrefs = { STRIPE_KEY = \"STRIPE_KEY\" }\n[services.api]\nrun = \"serve\"\nsecrets = true\nenv = { KEY = \"{{ secrets.STRIPE }}\" }\n",
			key: "services.api.env.KEY", msg: `unknown secret "STRIPE"`, line: 7, col: 16},
		{name: "secret in env_file without include_secrets", src: "version = 1\n[secrets]\ngenerate = [\"S\"]\n[env_file]\nvars = { S = \"{{ secrets.S }}\" }\n",
			key: "env_file.vars.S", msg: "needs include_secrets = true in [env_file]", line: 5, col: 15},
		{name: "secret elsewhere", src: "version = 1\n[secrets]\ngenerate = [\"S\"]\n[agent]\nnotes = \"{{ secrets.S }}\"\n",
			key: "agent.notes", msg: "secrets are only available in services and hooks", line: 5, col: 10},
		{name: "route outside proxy.host", src: "version = 1\n[services.api]\nrun = \"echo {{ route }}\"\n", key: "services.api.run",
			msg: "{{ route }} is only available in proxy.host", line: 3, col: 13},
		{name: "data url not set", src: "version = 1\n[services.pg]\nrun = \"postgres\"\n[data.pgdata]\nkind = \"dir\"\nservice = \"pg\"\n[env_file]\nvars = { DATABASE_URL = \"{{ data.pgdata.url }}\" }\n",
			key: "env_file.vars.DATABASE_URL", msg: "data.pgdata has no url; set url in [data.pgdata]", line: 8, col: 26},
		{name: "proxy url of tcp port", src: "version = 1\n[ports.pg]\nprotocol = \"tcp\"\n[services.a]\nrun = \"echo {{ proxy.pg.url }}\"\n",
			key: "services.a.run", msg: `unknown template name "proxy.pg.url"`, line: 5, col: 13},
		{name: "malformed template", src: "version = 1\n[ports.api]\n[services.a]\nrun = \"echo {{ ports.api\"\n", key: "services.a.run",
			msg: `malformed template: unclosed "{{"`, line: 4, col: 13},
		{name: "template in multi-line string", src: "version = 1\n[agent]\nnotes = \"\"\"\nfirst line\nuse {{ ports.nope }} here\n\"\"\"\n",
			key: "agent.notes", msg: `unknown template name "ports.nope"`, line: 5, col: 5},
		{name: "data url refers to itself", src: "version = 1\n[services.pg]\nrun = \"x\"\n[data.pg]\nkind = \"dir\"\nservice = \"pg\"\nurl = \"{{ data.pg.url }}\"\n",
			key: "data.pg.url", msg: "refers to itself", line: 7, col: 8},
		{name: "literal escape is fine", src: "version = 1\n[agent]\nnotes = 'write {{ \"{{\" }} ports.x }}'\n" + "name = 5\n",
			key: "agent.name", msg: `unknown key "name"`, line: 4, col: 1},

		// FR-12, FR-13
		{name: "service disabled in base file", src: "version = 1\n[services]\nworker = false\n", key: "services.worker",
			msg: "only makes sense in a profile or spwn.local.toml", line: 3, col: 1, errors: -1, warning: true},
		{name: "extends unsupported", src: "version = 1\nextends = \"../spwn.base.toml\"\n", key: "extends", msg: "is not supported", line: 2, col: 1},
		{name: "profile unknown key", src: "version = 1\n[profiles.light]\nversion = 2\n", key: "profiles.light.version",
			msg: `unknown key "version" in profile "light"`, line: 3, col: 1},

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
stage = "middle"

[services.worker]
run = "work"
depends_on = ["wrker"]

[limits]
idle = "soon"
`
	_, diags := loadString(t, src)
	errs := errorsOf(diags)
	wantKeys := []string{"name", "services.api.stage", "services.worker.depends_on", "limits.idle", "services.api.run"}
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
[secrets]
refs = { STRIPE_KEY = "STRIPE_KEY" }
generate = ["SESSION_SECRET"]
[services.api]
run = "serve"
secrets = true
env = { KEY = "{{ secrets.STRIPE_KEY }}", S = "{{ secrets.SESSION_SECRET }}" }
[[hooks.ready]]
run = "notify {{ secrets.STRIPE_KEY }}"
secrets = true
[env_file]
include_secrets = true
vars = { K = "{{ secrets.STRIPE_KEY }}" }
`
	s, diags := loadString(t, src)
	if s == nil || len(diags) != 0 {
		t.Fatalf("want a clean spec, got:%s", dump(diags))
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
	inline, d1 := loadString(t, "version = 1\n[ports.api]\n[services.api]\nrun = \"x\"\nready = { http = \"/\", timeout = \"5s\" }\n")
	dotted, d2 := loadString(t, "version = 1\n[ports.api]\n[services.api]\nrun = \"x\"\n[services.api.ready]\nhttp = \"/\"\ntimeout = \"5s\"\n")
	if inline == nil || dotted == nil {
		t.Fatalf("load failed:%s%s", dump(d1), dump(d2))
	}
	if !reflect.DeepEqual(inline.Services, dotted.Services) {
		t.Fatalf("inline %+v != dotted %+v", inline.Services["api"].Ready, dotted.Services["api"].Ready)
	}
	if got := dotted.Origin["services.api.ready.http"]; got.Line != 6 {
		t.Errorf("dotted ready.http origin line = %d, want 6", got.Line)
	}
}

func TestOffsetsFillAroundExplicit(t *testing.T) {
	s, diags := loadString(t, "version = 1\n[ports.a]\n[ports.b]\noffset = 0\n[ports.c]\n")
	if s == nil {
		t.Fatalf("load failed:%s", dump(diags))
	}
	got := map[string]int{}
	for _, p := range s.Ports {
		got[p.Name] = p.Offset
	}
	if want := map[string]int{"a": 1, "b": 0, "c": 2}; !reflect.DeepEqual(got, want) {
		t.Fatalf("offsets = %v, want %v", got, want)
	}
}

func TestLoadOptions(t *testing.T) {
	t.Run("profile is rejected until R22", func(t *testing.T) {
		s, diags, err := Load(context.Background(), filepath.Join("testdata", "full.toml"), LoadOptions{Profile: "light"})
		if err != nil {
			t.Fatal(err)
		}
		if s != nil || !HasErrors(diags) || !strings.Contains(diags[0].Message, "R22") {
			t.Fatalf("want an R22 error and no spec, got:%s", dump(diags))
		}
	})
	t.Run("local file checked and not applied", func(t *testing.T) {
		path := writeSpec(t, "version = 1\n")
		local := filepath.Join(filepath.Dir(path), LocalFileName)
		if err := os.WriteFile(local, []byte("[services.api]\nrun = \"x\"\n[bogus]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, diags, err := Load(context.Background(), path, LoadOptions{LocalOverrides: true})
		if err != nil {
			t.Fatal(err)
		}
		var sawUnknown, sawWarning bool
		for _, d := range diags {
			sawUnknown = sawUnknown || (d.Key == "bogus" && d.Position.File == local && d.Position.Line == 3)
			sawWarning = sawWarning || (d.Severity == SeverityWarning && strings.Contains(d.Message, "not applied yet"))
		}
		if !sawUnknown || !sawWarning {
			t.Fatalf("want an unknown-key error and a not-applied warning:%s", dump(diags))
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
