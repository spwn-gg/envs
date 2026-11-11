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

	"github.com/spwn-gg/envs/internal/config"
)

var update = flag.Bool("update", false, "rewrite golden files")

func load(t *testing.T, dir string, files ...string) *Project {
	t.Helper()
	abs, _ := filepath.Abs(filepath.Join("testdata", dir))
	p, err := Load(context.Background(), Options{Worktree: abs, Files: files, Env: []string{"HOME=/nowhere"}})
	if err != nil {
		t.Fatalf("Load %s: %v", dir, err)
	}
	return p
}

func TestLoadAsDockerComposeDoes(t *testing.T) {
	p := load(t, "basic", "docker-compose.yml")
	if got := p.ServiceNames(); !reflect.DeepEqual(got, []string{"api", "dns", "postgres"}) {
		t.Errorf("services = %v (the profile-gated one must be off)", got)
	}
	if img := p.model.Services["postgres"].Image; img != "postgres:17" {
		t.Errorf(".env interpolation: image = %q", img)
	}
	if pw := p.model.Services["postgres"].Environment["POSTGRES_PASSWORD"]; pw == nil || *pw != "from-dotenv" {
		t.Errorf(".env interpolation: password = %v", pw)
	}
	if profiles := p.disabledBy("debug"); !reflect.DeepEqual(profiles, []string{"debug"}) {
		t.Errorf("disabledBy = %v", profiles)
	}
	ext := load(t, "extends", "compose.yaml", "compose.override.yaml")
	db := ext.model.Services["db"]
	if db.Image != "postgres:16" || len(db.Volumes) != 1 || db.Volumes[0].Target != "/var/lib/postgresql/data" {
		t.Errorf("extends not applied: %+v", db)
	}
	if n := len(ext.model.Services["web"].Ports); n != 4 {
		t.Errorf("web ports = %d, want the range expanded plus the override's", n)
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

func TestProjectName(t *testing.T) {
	for in, want := range map[string]string{
		"Orders-k3F9": "orders-k3f9", "my app/x": "my-app-x", "--x": "x", "": "spwn", "a_b.c": "a_b-c",
	} {
		if got := ProjectName(in); got != want {
			t.Errorf("ProjectName(%q) = %q, want %q", in, got, want)
		}
	}
}

func composeSpec(name, compose string, ports map[int]string) *config.Service {
	return &config.Service{Name: name, Driver: config.DriverCompose, ComposeService: compose, PortMap: ports}
}

func TestValidate(t *testing.T) {
	p := load(t, "basic", "docker-compose.yml")
	spec := &config.Spec{Services: map[string]*config.Service{}, Data: map[string]*config.Data{}}
	spec.Services["db"] = composeSpec("db", "postgres", map[int]string{5432: "pg", 6000: "nope"})
	spec.Services["api"] = composeSpec("api", "api", map[int]string{8080: "api", 9090: "metrics"})
	spec.Services["gone"] = composeSpec("gone", "nothere", nil)
	spec.Services["dbg"] = composeSpec("dbg", "debug", nil)
	spec.Data["pgdata"] = &config.Data{Name: "pgdata", Kind: config.DataDir, Service: "db", Mount: "/var/lib/postgresql/data"}
	spec.Data["wrong"] = &config.Data{Name: "wrong", Kind: config.DataDir, Service: "api", Mount: "/elsewhere"}
	got := Validate(p, spec)
	want := []Problem{
		{"data.wrong.mount", `"/elsewhere" is not a volume target of Compose service "api"; its volume targets are "/srv/uploads", "/srv/shared"`},
		{"services.db.ports.6000", `Compose service "postgres" neither publishes nor exposes port 6000; it has 5432, 5433`},
		{"services.dbg.compose", `Compose service "debug" is only active with profile debug; profiles are not supported, remove it from the service's profiles`},
		{"services.gone.compose", `unknown Compose service "nothere" in docker-compose.yml; services are "api", "dns", "postgres"`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Validate =\n%v\nwant\n%v", got, want)
	}

	hostNet := t.TempDir()
	_ = os.WriteFile(filepath.Join(hostNet, "docker-compose.yml"), []byte("services:\n  h:\n    image: busybox\n    network_mode: host\n  r:\n    image: busybox\n    ports:\n      - target: 80\n        published: \"8000-8010\"\n"), 0o644)
	hp, err := Load(context.Background(), Options{Worktree: hostNet})
	if err != nil {
		t.Fatal(err)
	}
	spec = &config.Spec{Services: map[string]*config.Service{"h": composeSpec("h", "h", nil), "r": composeSpec("r", "r", nil)}}
	got = Validate(hp, spec)
	want = []Problem{
		{"services.h.compose", `Compose service "h" uses network_mode: host, whose ports cannot be remapped per env`},
		{"services.r.compose", `Compose service "r" publishes the port range 8000-8010; name each port in [ports] and map them one by one`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Validate =\n%v\nwant\n%v", got, want)
	}
}

func basicInput() Input {
	return Input{EnvID: "01JENV", Project: "orders", Services: []Service{
		{Compose: "postgres", Name: "db", Ports: map[int]int{5432: 41001},
			Mounts: []Mount{{Source: "/data/envs/01JENV/pgdata", Target: "/var/lib/postgresql/data"}},
			Env:    []string{"SPWN_ENV_ID=01JENV", "PGPORT=5432", "POSTGRES_DB=orders"}, PassEnv: []string{"APP_SECRET"}},
		{Compose: "api", Name: "api", Ports: map[int]int{8080: 41000, 9090: 41002},
			Mounts: []Mount{{Source: "/data/envs/01JENV/uploads", Target: "/srv/uploads"}},
			Env:    []string{"DATABASE_URL=postgres://postgres:x@postgres:5432/orders?sslmode=disable", "QUOTE=it's \"here\""}},
		{Compose: "dns", Name: "dns", Ports: map[int]int{53: 41003}},
	}}
}

func TestOverrideGolden(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
		in    Input
	}{
		{"basic", []string{"docker-compose.yml"}, basicInput()},
		{"extends", []string{"compose.yaml", "compose.override.yaml"}, Input{EnvID: "01JEXT", Project: "ext", Services: []Service{
			{Compose: "db", Name: "db", Ports: map[int]int{5432: 42001},
				Mounts: []Mount{{Source: "/data/envs/01JEXT/dbdata", Target: "/var/lib/postgresql/data"}}},
			{Compose: "web", Name: "web"},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := load(t, tc.name, tc.files...)
			got, dropped, err := Override(p, tc.in)
			if err != nil {
				t.Fatal(err)
			}
			var notes []string
			for _, d := range dropped {
				notes = append(notes, d.String())
			}
			got = append(got, []byte("--- dropped ---\n"+strings.Join(notes, "\n")+"\n")...)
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
}

// TestOverrideMergesAsCompose loads the fixture with the generated override, as docker compose would, and checks
// the result is the per-env project: ports replaced, data volumes swapped for binds, labels, restart off.
func TestOverrideMergesAsCompose(t *testing.T) {
	p := load(t, "basic", "docker-compose.yml")
	over, _, err := Override(p, basicInput())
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
	if pg.Restart != "no" || pg.Labels[LabelEnv] != "01JENV" || pg.Labels[LabelService] != "db" || pg.Labels[LabelProject] != "orders" {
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
