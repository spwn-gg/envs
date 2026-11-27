package compose

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/cli"
)

var update = flag.Bool("update", false, "rewrite golden files")

func load(t *testing.T, dir string, files ...string) *Project {
	t.Helper()
	abs, _ := filepath.Abs(filepath.Join("testdata", dir))
	p, err := Load(context.Background(), Options{Worktree: abs, Files: files, Env: []string{"HOME=/nowhere"}, Profiles: []string{"*"}})
	if err != nil {
		t.Fatalf("Load %s: %v", dir, err)
	}
	return p
}

func TestLoadAsDockerComposeDoes(t *testing.T) {
	p := load(t, "basic", "docker-compose.yml")
	if got := p.ServiceNames(); !reflect.DeepEqual(got, []string{"api", "debug", "dns", "postgres"}) {
		t.Errorf("services = %v (every profile is enabled with \"*\")", got)
	}
	pg, _ := p.Service("postgres")
	if pg.Image != "postgres:17" {
		t.Errorf(".env interpolation: image = %q", pg.Image)
	}
	if pw := pg.Environment["POSTGRES_PASSWORD"]; pw == nil || *pw != "from-dotenv" {
		t.Errorf(".env interpolation: password = %v", pw)
	}
	if len(pg.Ports) != 2 || pg.Ports[0].Target != 5432 || pg.Ports[1].Published != "5433" || pg.Ports[0].Protocol != "tcp" {
		t.Errorf("postgres ports = %+v", pg.Ports)
	}
	if len(pg.Volumes) != 2 || pg.Volumes[0].Type != "volume" || pg.Volumes[0].Source != "pgdata" || pg.Volumes[1].Type != "bind" || !pg.Volumes[1].ReadOnly {
		t.Errorf("postgres volumes = %+v", pg.Volumes)
	}
	if dbg, _ := p.Service("debug"); !reflect.DeepEqual(dbg.Profiles, []string{"debug"}) {
		t.Errorf("debug profiles = %v", dbg.Profiles)
	}
	api, _ := p.Service("api")
	if !api.Build || !reflect.DeepEqual(api.Expose, []int{9090}) {
		t.Errorf("api = %+v", api)
	}
	if got := p.ContainerPorts("api"); !reflect.DeepEqual(got, map[int]string{8080: "tcp", 9090: "tcp"}) {
		t.Errorf("api container ports = %v", got)
	}
	if dns, _ := p.Service("dns"); len(dns.Ports) != 1 || dns.Ports[0].Protocol != "udp" {
		t.Errorf("dns ports = %+v", dns.Ports)
	}
	if got := p.MountsOf("pgdata"); !reflect.DeepEqual(got, []VolumeMount{{Service: "postgres", Target: "/var/lib/postgresql/data"}}) {
		t.Errorf("MountsOf pgdata = %+v", got)
	}
	if !p.ExternalVolume("shared") || p.ExternalVolume("pgdata") || !p.HasVolume("uploads") {
		t.Errorf("volume flags wrong")
	}

	// Without profiles, a gated service is disabled and says so.
	abs, _ := filepath.Abs(filepath.Join("testdata", "basic"))
	plain, err := Load(context.Background(), Options{Worktree: abs, Files: []string{"docker-compose.yml"}, Env: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if plain.HasService("debug") || !reflect.DeepEqual(plain.DisabledBy("debug"), []string{"debug"}) {
		t.Errorf("profiles off: debug enabled or DisabledBy = %v", plain.DisabledBy("debug"))
	}

	ext := load(t, "extends", "compose.yaml", "compose.override.yaml")
	db, _ := ext.Service("db")
	if db.Image != "postgres:16" || len(db.Volumes) != 1 || db.Volumes[0].Target != "/var/lib/postgresql/data" {
		t.Errorf("extends not applied: %+v", db)
	}
	if web, _ := ext.Service("web"); len(web.Ports) != 4 {
		t.Errorf("web ports = %d, want the range expanded plus the override's", len(web.Ports))
	}
	if _, err := Load(context.Background(), Options{Worktree: t.TempDir(), Files: []string{"missing.yml"}}); err == nil ||
		!strings.Contains(err.Error(), "missing.yml") {
		t.Errorf("missing file: %v", err)
	}
	bad := t.TempDir()
	_ = os.WriteFile(filepath.Join(bad, "docker-compose.yml"), []byte("services:\n  x:\n    image: [1\n"), 0o644)
	if _, err := Load(context.Background(), Options{Worktree: bad}); err == nil || !strings.Contains(err.Error(), "docker-compose.yml") {
		t.Errorf("broken file: %v", err)
	}
}

func TestHealthcheckCommand(t *testing.T) {
	dir := t.TempDir()
	src := `services:
  shell:
    image: busybox
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -h 127.0.0.1 || exit 1"]
  cmd:
    image: busybox
    healthcheck:
      test: ["CMD", "redis-cli", "ping", "a b"]
  str:
    image: busybox
    healthcheck:
      test: curl -f http://localhost/
  none:
    image: busybox
    healthcheck:
      test: ["NONE"]
  off:
    image: busybox
    healthcheck:
      disable: true
  plain:
    image: busybox
`
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Load(context.Background(), Options{Worktree: dir, Files: []string{"compose.yaml"}, Env: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"shell": "pg_isready -h 127.0.0.1 || exit 1",
		"cmd":   "redis-cli ping 'a b'",
		"str":   "curl -f http://localhost/",
		"none":  "",
		"off":   "",
		"plain": "",
	} {
		if s, _ := p.Service(name); s.Healthcheck != want {
			t.Errorf("%s: healthcheck = %q, want %q", name, s.Healthcheck, want)
		}
	}
}

func TestProjectName(t *testing.T) {
	for in, want := range map[string]string{
		"Orders-k3F9": "orders-k3f9", "my app/x": "my-app-x", "--x": "x", "": "spwn", "a_b.c": "a_b-c",
	} {
		if got := ProjectName(in); got != want {
			t.Errorf("ProjectName(%q) = %q, want %q", in, got, want)
		}
	}
}

func basicInput() Input {
	return Input{EnvID: "01JENV", Project: "orders", Services: []Started{
		{Name: "postgres", Ports: map[int]int{5432: 41001},
			Mounts: []Bind{{Source: "/data/envs/01JENV/pgdata", Target: "/var/lib/postgresql/data"}},
			Env:    []string{"SPWN_ENV_ID=01JENV", "PGPORT=5432", "POSTGRES_DB=orders"}, PassEnv: []string{"APP_SECRET"}},
		{Name: "api", Ports: map[int]int{8080: 41000, 9090: 41002},
			Mounts: []Bind{{Source: "/data/envs/01JENV/uploads", Target: "/srv/uploads"}, {Source: "/data/envs/01JENV/fixtures", Target: "/srv/fixtures", ReadOnly: true}},
			Env:    []string{"DATABASE_URL=postgres://postgres:x@postgres:5432/orders?sslmode=disable", "QUOTE=it's \"here\""}},
		{Name: "dns", Ports: map[int]int{53: 41003}},
	}}
}

func TestOverrideGolden(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
		in    Input
	}{
		{"basic", []string{"docker-compose.yml"}, basicInput()},
		{"extends", []string{"compose.yaml", "compose.override.yaml"}, Input{EnvID: "01JEXT", Project: "ext", Services: []Started{
			{Name: "db", Ports: map[int]int{5432: 42001},
				Mounts: []Bind{{Source: "/data/envs/01JEXT/dbdata", Target: "/var/lib/postgresql/data"}}},
			{Name: "web"},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := load(t, tc.name, tc.files...)
			got, err := Override(p, tc.in)
			if err != nil {
				t.Fatal(err)
			}
			golden := filepath.Join("testdata", tc.name+".golden.yml")
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run with -update)", err)
			}
			if string(got) != string(want) {
				t.Errorf("override differs from %s:\n%s", golden, got)
			}
		})
	}
	if _, err := Override(load(t, "basic", "docker-compose.yml"), Input{Services: []Started{{Name: "nope"}}}); err == nil {
		t.Error("an unknown service must be refused")
	}
}

// TestOverrideMergesAsCompose loads the fixture with the generated override, as docker compose would, and checks
// the result is the per-env project: ports replaced, data volumes swapped for binds, labels, restart off.
func TestOverrideMergesAsCompose(t *testing.T) {
	p := load(t, "basic", "docker-compose.yml")
	over, err := Override(p, basicInput())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "compose.override.yml")
	if err := os.WriteFile(path, over, 0o644); err != nil {
		t.Fatal(err)
	}
	opts, err := cli.NewProjectOptions([]string{p.Files[0], path}, cli.WithWorkingDirectory(p.WorkingDir),
		cli.WithEnv([]string{"APP_SECRET=sekret"}), cli.WithEnvFiles(), cli.WithDotEnv, cli.WithName("orders-k3f9"))
	if err != nil {
		t.Fatal(err)
	}
	merged, err := opts.LoadProject(context.Background())
	if err != nil {
		t.Fatalf("docker compose would refuse the override: %v", err)
	}
	pg := merged.Services["postgres"]
	if len(pg.Ports) != 1 || pg.Ports[0].HostIP != "127.0.0.1" || pg.Ports[0].Published != "41001" || pg.Ports[0].Target != 5432 {
		t.Errorf("postgres ports = %+v", pg.Ports)
	}
	var binds, named []string
	for _, v := range pg.Volumes {
		if v.Type == "bind" {
			binds = append(binds, v.Source+":"+v.Target)
		} else {
			named = append(named, v.Source+":"+v.Target)
		}
	}
	wantBinds := []string{"/data/envs/01JENV/pgdata:/var/lib/postgresql/data", filepath.Join(p.WorkingDir, "init.sql") + ":/docker-entrypoint-initdb.d/init.sql"}
	sort.Strings(binds)
	sort.Strings(wantBinds)
	if !reflect.DeepEqual(binds, wantBinds) || len(named) != 0 {
		t.Errorf("postgres volumes: binds %v named %v", binds, named)
	}
	if pg.Restart != "no" || pg.Labels[LabelEnv] != "01JENV" || pg.Labels[LabelService] != "postgres" || pg.Labels[LabelProject] != "orders" {
		t.Errorf("restart %q labels %v", pg.Restart, pg.Labels)
	}
	if v := pg.Environment["APP_SECRET"]; v == nil || *v != "sekret" {
		t.Errorf("pass-through variable = %v, want the CLI's environment value", v)
	}
	if v := pg.Environment["POSTGRES_PASSWORD"]; v == nil || *v != "from-dotenv" {
		t.Errorf("the user's own variable changed: %v", v)
	}
	api := merged.Services["api"]
	if len(api.Ports) != 2 || api.Ports[1].Target != 9090 || api.Ports[1].Published != "41002" {
		t.Errorf("api ports = %+v (an exposed port may be mapped)", api.Ports)
	}
	var ro []string
	for _, v := range api.Volumes {
		if v.ReadOnly {
			ro = append(ro, v.Target)
		}
	}
	if !reflect.DeepEqual(ro, []string{"/srv/fixtures"}) {
		t.Errorf("read-only binds = %v", ro)
	}
	if v := api.Environment["QUOTE"]; v == nil || *v != `it's "here"` {
		t.Errorf("quoting: %v", v)
	}
	if len(merged.Services["dns"].Ports) != 1 || merged.Services["dns"].Ports[0].Protocol != "udp" {
		t.Errorf("dns ports = %+v", merged.Services["dns"].Ports)
	}
	if merged.Networks["backend"].Labels[LabelEnv] != "01JENV" || merged.Networks["default"].Labels[LabelEnv] != "01JENV" {
		t.Errorf("network labels: %v / %v", merged.Networks["backend"].Labels, merged.Networks["default"].Labels)
	}
	if merged.Volumes["pgdata"].Labels[LabelEnv] != "01JENV" || merged.Volumes["shared"].Labels[LabelEnv] != "" {
		t.Errorf("volume labels: pgdata %v shared %v", merged.Volumes["pgdata"].Labels, merged.Volumes["shared"].Labels)
	}
	if !bool(merged.Volumes["shared"].External) {
		t.Errorf("external volume lost its flag")
	}
}
