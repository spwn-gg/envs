package config

import (
	"context"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// composeFixture is a Compose file with published ports in both syntaxes, a port shared by two services' names,
// named volumes (one external), a bind mount, a health check, depends_on and a profile-gated service.
const composeFixture = `services:
  postgres:
    image: postgres:${PG_VERSION:-17}
    environment:
      POSTGRES_PASSWORD: dev
    ports:
      - "5432:5432"
      - "5433:5433"
    volumes:
      - pgdata:/var/lib/postgresql/data
      - ./init.sql:/docker-entrypoint-initdb.d/init.sql:ro
    healthcheck:
      test: ["CMD", "pg_isready", "-h", "127.0.0.1"]
  api:
    build: .
    ports:
      - target: 8080
        published: "8080"
    expose:
      - "9090"
    volumes:
      - uploads:/srv/uploads
      - shared:/srv/shared
    depends_on:
      - postgres
    healthcheck:
      test: curl -f http://localhost:8080/healthz
  worker:
    image: busybox
    command: sleep 3600
    profiles: ["full"]
    depends_on:
      - api
volumes:
  pgdata:
  uploads:
  shared:
    external: true
`

func loadWithCompose(t *testing.T, toml string, opts LoadOptions, extra map[string]string) (*Spec, []Diagnostic) {
	t.Helper()
	files := map[string]string{"docker-compose.yml": composeFixture, FileName: toml}
	for k, v := range extra {
		files[k] = v
	}
	dir := writeFiles(t, files)
	if opts.Environ == nil {
		opts.Environ = []string{"HOME=/nowhere"}
	}
	s, diags, err := Load(context.Background(), filepath.Join(dir, FileName), opts)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return s, diags
}

// A Compose file in include brings its services in by name, with auto-named published ports, Compose health checks
// and depends_on, and [volumes.<name>] takes its owner from the Compose file (PRD 010 FR-1 to FR-5).
func TestComposeIncludeResolved(t *testing.T) {
	s, diags := loadWithCompose(t, `version = 1
name = "orders"
include = ["docker-compose.yml"]

[services.postgres]
ports = ["pg:5432/tcp"]
secrets = ["APP_SECRET"]

[[services.postgres.post_start]]
command = "createdb orders || true"

[services.web]
run = "npm run dev"
ports = ["web"]

[volumes.pgdata]
url = "postgres://postgres:dev@127.0.0.1:{{ ports.pg }}/postgres"

[secrets.APP_SECRET]
`, LoadOptions{Profiles: []string{"full"}}, nil)
	if s == nil || len(diags) != 0 {
		t.Fatalf("want a clean spec, got:%s", dump(diags))
	}
	if got := s.ServiceNames(); !reflect.DeepEqual(got, []string{"api", "postgres", "web", "worker"}) {
		t.Errorf("services = %v", got)
	}
	for _, name := range []string{"api", "postgres", "worker"} {
		if s.Services[name].Driver != DriverCompose {
			t.Errorf("%s driver = %q, want compose", name, s.Services[name].Driver)
		}
	}
	if s.Services["web"].Driver != DriverProcess {
		t.Errorf("web driver = %q", s.Services["web"].Driver)
	}
	if got := s.ComposeFiles; len(got) != 1 || filepath.Base(got[0]) != "docker-compose.yml" || !filepath.IsAbs(got[0]) {
		t.Errorf("ComposeFiles = %v", got)
	}
	var ports []string
	for _, p := range s.Ports {
		ports = append(ports, p.Service+":"+p.Name+":"+string(p.Protocol)+":"+itoa(p.Target)+":"+p.Env)
	}
	// Explicit entries first (file order of the services tables), then the Compose services' auto names: the first
	// published port is named after the service, the next ones <service>-<target>.
	want := []string{"postgres:pg:tcp:5432:PG_PORT", "web:web:http:0:WEB_PORT", "api:api:http:8080:API_PORT", "postgres:postgres-5433:http:5433:POSTGRES_5433_PORT"}
	if !reflect.DeepEqual(ports, want) {
		t.Errorf("ports = %v\nwant    %v", ports, want)
	}
	pg := s.Services["postgres"]
	if pg.PortMap[5432] != "pg" || pg.PortMap[5433] != "postgres-5433" {
		t.Errorf("postgres port map = %v", pg.PortMap)
	}
	if pg.Healthcheck == nil || pg.Healthcheck.Cmd != "pg_isready -h 127.0.0.1" {
		t.Errorf("postgres healthcheck = %+v, want the Compose CMD test", pg.Healthcheck)
	}
	if api := s.Services["api"]; api.Healthcheck == nil || api.Healthcheck.Cmd != "curl -f http://localhost:8080/healthz" ||
		!reflect.DeepEqual(api.DependsOn, []string{"postgres"}) {
		t.Errorf("api = %+v", api)
	}
	if len(pg.PostStart) != 1 || len(pg.Secrets) != 1 {
		t.Errorf("postgres table keys not applied: %+v", pg)
	}
	if w := s.Services["worker"]; !reflect.DeepEqual(w.Profiles, []string{"full"}) || !reflect.DeepEqual(w.DependsOn, []string{"api"}) {
		t.Errorf("worker = %+v", w)
	}
	if !reflect.DeepEqual(s.Profiles, []string{"full"}) {
		t.Errorf("profiles = %v", s.Profiles)
	}
	v := s.Volumes["pgdata"]
	if v == nil || v.Service != "postgres" || v.Mount != "/var/lib/postgresql/data" || v.URL == "" {
		t.Errorf("pgdata = %+v", v)
	}
	if len(s.Volumes) != 1 {
		t.Errorf("volumes = %v; a Compose volume with no [volumes.*] table stays Compose's", s.VolumeNames())
	}
	if got := s.Agent.ExecServices; !reflect.DeepEqual(got, []string{"api", "postgres", "web", "worker"}) {
		t.Errorf("exec_services = %v", got)
	}
	// Explicit volumes on a Compose service name a spwn volume mounted over a path of the container.
	s2, diags := loadWithCompose(t, "version = 1\ninclude = [\"docker-compose.yml\"]\n[services.api]\nvolumes = [\"apicache:/var/cache/api\"]\n", LoadOptions{}, nil)
	if s2 == nil || len(diags) != 0 {
		t.Fatalf("explicit volume on a Compose service:%s", dump(diags))
	}
	if v := s2.Volumes["apicache"]; v == nil || v.Service != "api" || v.Mount != "/var/cache/api" {
		t.Errorf("apicache = %+v", v)
	}
}

// Profiles apply to Compose services as to spwn's: an unselected one is dropped with the ports it owns, and a
// Compose depends_on on it goes quietly (unlike one written in spwn.toml).
func TestComposeProfiles(t *testing.T) {
	toml := "version = 1\ninclude = [\"docker-compose.yml\"]\n"
	s, diags := loadWithCompose(t, toml, LoadOptions{}, nil)
	if s == nil || len(diags) != 0 {
		t.Fatalf("got:%s", dump(diags))
	}
	if _, ok := s.Services["worker"]; ok {
		t.Errorf("worker is in the spec without --profile full")
	}
	s, diags = loadWithCompose(t, toml, LoadOptions{Profiles: []string{"full"}}, nil)
	if s == nil || len(diags) != 0 {
		t.Fatalf("got:%s", dump(diags))
	}
	if _, ok := s.Services["worker"]; !ok {
		t.Errorf("worker missing with --profile full")
	}
	// Compose's own profile gating applies to the services spwn.toml writes about, too.
	s, diags = loadWithCompose(t, "version = 1\ninclude = [\"docker-compose.yml\"]\n[services.web]\nrun = \"x\"\ndepends_on = [\"worker\"]\n", LoadOptions{}, nil)
	if s != nil || !hasError(diags, "services.web.depends_on", `service "worker" is only in profile "full"`) {
		t.Errorf("a written depends_on on a profiled Compose service must be an error:%s", dump(diags))
	}
}

func TestComposeDiagnostics(t *testing.T) {
	inc := "version = 1\ninclude = [\"docker-compose.yml\"]\n"
	tests := []struct {
		name string
		src  string
		key  string
		msg  string
	}{
		{"unknown service without a driver key", inc + "[services.cache]\nhealthcheck = { tcp = \"pg\" }\n", "services.cache",
			`needs exactly one of run, image or url, or the name of a service in docker-compose.yml (which are "api", "postgres", "worker")`},
		{"image shadows a Compose service", inc + "[services.postgres]\nimage = \"postgres:17\"\n", "services.postgres",
			`"postgres" is a service of docker-compose.yml; a [services.postgres] table configures that service and cannot set image`},
		{"port not published", inc + "[services.postgres]\nports = [\"pg:5432/tcp\", \"x:9999/tcp\"]\n", "services.postgres.ports",
			`Compose service "postgres" neither publishes nor exposes port 9999; it has 5432, 5433`},
		{"exposed port may be named", inc + "[services.api]\nports = [\"metrics:9090\"]\n", "", ""},
		{"port needs a target", inc + "[services.postgres]\nports = [\"pg\"]\n", "services.postgres.ports",
			`port "pg" needs the container port it names: write "pg:<target>"`},
		{"driver key of another driver", inc + "[services.postgres]\ncommand = \"postgres -c x\"\n", "services.postgres.command",
			`only applies to container services (set with image), but "postgres" is a service of docker-compose.yml, which defines it`},
		{"bind mount on a Compose service", inc + "[services.api]\nvolumes = [\"./fixtures:/fixtures\"]\n", "services.api.volumes",
			`bind mount "./fixtures:/fixtures" belongs in the Compose file that defines "api"`},
		{"volume mounted by no Compose service", inc + "[volumes.shared]\n", "", ""},
		{"volume with two owners", inc + "[volumes.pgdata]\n[services.api]\nvolumes = [\"pgdata:/pg\"]\n", "volumes.pgdata",
			`volume "pgdata" is mounted by service "api" and by Compose service "postgres"; a volume has one owner`},
		{"auto port name clashes", inc + "[services.web]\nrun = \"x\"\nports = [\"api\"]\n", "include[0]",
			`Compose service "api" publishes port 8080, which spwn names "api", but service "web" already declares a port of that name; name it with ports = ["<name>:8080"] on [services.api]`},
		{"broken Compose file", "version = 1\ninclude = [\"bad.yml\"]\n", "include[0]", "loading bad.yml:"},
		{"compose table is gone", inc + "[compose]\nfiles = [\"docker-compose.yml\"]\n", "compose", `is now include = ["docker-compose.yml"]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			extra := map[string]string{"bad.yml": "services:\n  x:\n    image: [oops\n"}
			s, diags := loadWithCompose(t, tt.src, LoadOptions{}, extra)
			if tt.key == "" {
				if s == nil || len(errorsOf(diags)) != 0 {
					t.Fatalf("want a clean spec, got:%s", dump(diags))
				}
				return
			}
			if s != nil || !hasError(diags, tt.key, tt.msg) {
				t.Fatalf("no error %s with %q; got:%s", tt.key, tt.msg, dump(diags))
			}
		})
	}
	// Host networking and port ranges cannot be remapped per env.
	hostNet := "services:\n  h:\n    image: busybox\n    network_mode: host\n  r:\n    image: busybox\n    ports:\n      - target: 80\n        published: \"8000-8010\"\n"
	s, diags := loadWithCompose(t, "version = 1\ninclude = [\"net.yml\"]\n", LoadOptions{}, map[string]string{"net.yml": hostNet})
	if s != nil || !hasError(diags, "services.h", "network_mode: host") || !hasError(diags, "services.r", "port range 8000-8010") {
		t.Errorf("got:%s", dump(diags))
	}
	for _, d := range diags {
		if d.Position.Line != 2 {
			t.Errorf("diagnostic about an undeclared Compose service must sit on the include line: %+v", d)
		}
	}
}

// LoadBytes checks a document in memory the way Load checks a file, including the Compose files it includes.
func TestLoadBytesWithCompose(t *testing.T) {
	dir := writeFiles(t, map[string]string{"docker-compose.yml": composeFixture})
	src := "version = 1\ninclude = [\"docker-compose.yml\"]\n[services.postgres]\nports = [\"pg:5432/tcp\"]\n"
	s, diags, err := LoadBytes(context.Background(), filepath.Join(dir, FileName), []byte(src), LoadOptions{Environ: []string{}})
	if err != nil || s == nil || len(diags) != 0 {
		t.Fatalf("LoadBytes: %v %s", err, dump(diags))
	}
	if s.Services["postgres"].Driver != DriverCompose || s.Name != filepath.Base(dir) {
		t.Errorf("spec = %+v", s)
	}
}

func hasError(diags []Diagnostic, key, msg string) bool {
	for _, d := range diags {
		if d.Severity == SeverityError && d.Key == key && strings.Contains(d.Message, msg) {
			return true
		}
	}
	return false
}

func itoa(i int) string { return strconv.Itoa(i) }
