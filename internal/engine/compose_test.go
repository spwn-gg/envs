package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	composedrv "github.com/spwn-gg/envs/internal/drivers/compose"
	"github.com/spwn-gg/envs/internal/drivers/drivertest"
	"github.com/spwn-gg/envs/internal/registry"
)

const composeFixture = `# Compose-shaped bench world: Postgres, Redis and an API.
services:
  postgres:
    image: postgres:${PG_VERSION:-17}
    restart: always
    environment:
      POSTGRES_PASSWORD: bench
    ports:
      - "5432:5432"
      - "5433:5433"
    volumes:
      - pgdata:/var/lib/postgresql/data
  api:
    image: nginx:1.27-alpine
    ports:
      - "8080:80"
    volumes:
      - uploads:/usr/share/nginx/html
      - ./static:/srv/static:ro
  worker:
    image: busybox
    command: sleep 3600
volumes:
  pgdata:
  uploads:
`

// composeEngine returns a test engine whose container and compose drivers share one fake runtime.
func composeEngine(t *testing.T) (*Engine, *drivertest.Fake) {
	t.Helper()
	e, f := containerEngine(t)
	e.compose = composedrv.New(f)
	return e, f
}

// composeWorld writes the Compose fixture and .env into root and returns the spec that names it.
func composeWorld(t *testing.T, root string) *config.Spec {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "docker-compose.yml"), []byte(composeFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("PG_VERSION=16\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(root)
	spec.Name = "orders"
	spec.Compose = config.Compose{Files: []string{"docker-compose.yml"}, Project: "{{ name }}-{{ env.slug }}", Include: "listed"}
	addPort(spec, "api", config.ProtocolHTTP)
	addPort(spec, "pg", config.ProtocolTCP)
	spec.Ports[1].Env = "PGPORT"
	db := addCompose(spec, "db", "postgres", map[int]string{5432: "pg"})
	db.Stage = config.StageInfra
	db.Data = "pgdata"
	db.Secrets = true
	db.Env = map[string]string{"APP_SECRET": "{{ secrets.STRIPE_KEY }}", "POSTGRES_DB": "orders"}
	db.Ready = ready(config.Ready{Cmd: "pg_isready -h 127.0.0.1 -p {{ ports.pg }}"})
	api := addCompose(spec, "api", "api", map[int]string{80: "api"})
	api.Ready = ready(config.Ready{Log: "ready"})
	d := addData(spec, "pgdata", "db", "empty")
	d.Mount = "/var/lib/postgresql/data"
	d.URL = "postgres://postgres:bench@{{ services.db.host }}:{{ ports.pg }}/orders"
	spec.Secrets.Refs = map[string]string{"STRIPE_KEY": "MY_STRIPE"}
	return spec
}

func addCompose(s *config.Spec, name, composeName string, portMap map[int]string) *config.Service {
	svc := &config.Service{Name: name, Driver: config.DriverCompose, ComposeService: composeName, Stage: config.StageApp,
		Restart: config.RestartOnFailure, StopTimeout: 10 * time.Second, PortMap: portMap, Env: map[string]string{}}
	s.Services[name] = svc
	return svc
}

func TestComposeUp(t *testing.T) {
	e, f := composeEngine(t)
	root := t.TempDir()
	spec := composeWorld(t, root)
	ctx := context.Background()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root, "MY_STRIPE=sk_test_secret"), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	env := s.Env()
	project := "orders-" + strings.ToLower(env.Slug)
	override := filepath.Join(root, ".spwn", "compose.override.yml")
	files := " --project-directory " + root + " -f " + filepath.Join(root, "docker-compose.yml") + " -f " + override
	pgID := env.Services["db"].ContainerID

	cmds := strings.Join(f.Commands(), "\n")
	for _, want := range []string{
		"version --format {{.Server.Version}}",
		"compose version --short",
		"compose -p " + project + files + " up --detach --no-deps postgres",
		"compose -p " + project + files + " up --detach --no-deps api",
		"ps --all --quiet --filter label=com.docker.compose.project=" + project + " --filter label=com.docker.compose.service=postgres",
		// Readiness runs inside the container, against the container's own port (PRD 006 FR-9, FR-10).
		"exec " + pgID + " sh -c pg_isready -h 127.0.0.1 -p 5432",
		"logs " + env.Services["api"].ContainerID, // the log check reads docker logs
	} {
		if !strings.Contains(cmds, want) {
			t.Errorf("no call containing %q in:\n%s", want, cmds)
		}
	}
	if strings.Contains(cmds, "pull ") || strings.Contains(cmds, "network create") || strings.Contains(cmds, "run --detach") {
		t.Errorf("compose services must not be started as plain containers:\n%s", cmds)
	}
	for _, c := range f.Calls {
		if strings.Contains(strings.Join(c.Args, " "), "sk_test_secret") {
			t.Errorf("a secret reached argv: %v", c.Args)
		}
	}
	// The secret reaches the compose CLI's environment, and the override lists only the variable's name.
	var upEnv []string
	for _, c := range f.Calls {
		if len(c.Args) > 1 && c.Args[0] == "compose" && strings.HasSuffix(strings.Join(c.Args, " "), "up --detach --no-deps postgres") {
			upEnv = c.Env
		}
	}
	if !slicesContains(upEnv, "APP_SECRET=sk_test_secret") || !slicesContains(upEnv, "STRIPE_KEY=sk_test_secret") {
		t.Errorf("compose up did not get the secret in its environment")
	}
	body, err := os.ReadFile(override)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, want := range []string{
		"  postgres:\n", `restart: "no"`, `spwn.env: "` + env.ID + `"`, `spwn.service: "db"`, `spwn.project: "orders"`,
		"target: 5432\n        published: \"" + strconv.Itoa(env.Ports["pg"]) + "\"\n        host_ip: 127.0.0.1",
		"target: 80\n        published: \"" + strconv.Itoa(env.Ports["api"]) + "\"",
		"source: " + strconv.Quote(env.Data["pgdata"].Path) + "\n        target: \"/var/lib/postgresql/data\"",
		"      APP_SECRET:\n", `PGPORT: "5432"`, `POSTGRES_DB: "orders"`,
		"volumes:\n  pgdata:\n    labels:\n      spwn.env:", "networks:\n  default:\n    labels:",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("override lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "sk_test_secret") || strings.Contains(text, "  worker:") {
		t.Errorf("override holds a secret or an unlisted service:\n%s", text)
	}
	spwnDir, _ := filepath.Glob(filepath.Join(root, ".spwn", "*"))
	for _, p := range spwnDir {
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), "sk_test_secret") {
			t.Errorf("%s holds a secret", p)
		}
	}
	if labels := f.Labels(pgID); labels["spwn.env"] != env.ID || labels["spwn.service"] != "db" {
		t.Errorf("container labels = %v", labels)
	}
	st, err := e.Status(ctx, "", root, spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, sv := range st.Services {
		if !sv.Alive || !sv.Ready || sv.Container == "" {
			t.Errorf("service %s: %+v", sv.Name, sv)
		}
	}
	if len(st.Services) != 2 {
		t.Errorf("services = %d, want the two listed (include = listed)", len(st.Services))
	}

	_ = s.Stop(ctx)
	if r := f.Running(); len(r) != 0 {
		t.Errorf("stop left containers %v", r)
	}
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	cmds = strings.Join(f.Commands(), "\n")
	if !strings.Contains(cmds, "compose -p "+project+files+" down --volumes --remove-orphans --timeout 10") {
		t.Errorf("down did not bring the project down:\n%s", cmds)
	}
	if !strings.Contains(cmds, "network ls --quiet --filter label=spwn.env="+env.ID) || !strings.Contains(cmds, "volume ls --quiet --filter label=spwn.env="+env.ID) {
		t.Errorf("down did not sweep networks and volumes by label:\n%s", cmds)
	}
	if v := f.Volumes(); len(v) != 0 {
		t.Errorf("volumes left: %v", v)
	}
	if n := f.Networks(); len(n) != 0 {
		t.Errorf("networks left: %v", n)
	}
	assertDoctorClean(t, e)
}

func TestComposeNoComposeRefused(t *testing.T) {
	e, f := composeEngine(t)
	f.NoCompose = true
	root := t.TempDir()
	_, err := e.Up(context.Background(), UpOptions{Caller: caller(root, "MY_STRIPE=x"), Spec: composeWorld(t, root)})
	if !errors.Is(err, ErrNoRuntime) || !strings.Contains(err.Error(), "docker compose") {
		t.Fatalf("err = %v, want ErrNoRuntime naming docker compose", err)
	}
	if all, _ := e.deps.Store.List(context.Background()); len(all) != 0 {
		t.Errorf("%d envs registered", len(all))
	}
}

// hashFiles hashes the user's Compose inputs, which spwn must never change (PRD 010 NFR-1).
func hashFiles(t *testing.T, paths ...string) string {
	t.Helper()
	h := sha256.New()
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestComposeFilesReadOnly(t *testing.T) {
	e, f := composeEngine(t)
	root := t.TempDir()
	gitRepo(t, root)
	spec := composeWorld(t, root)
	spec.Fork = config.Fork{Worktree: "shared", Branch: "spwn/{{ env.slug }}"}
	inputs := []string{filepath.Join(root, "docker-compose.yml"), filepath.Join(root, ".env")}
	before := hashFiles(t, inputs...)
	ctx := context.Background()
	c := caller(root, "MY_STRIPE=x")
	parent, err := e.Up(ctx, UpOptions{Caller: c, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	penv := parent.Env()
	check := func(step string) {
		t.Helper()
		if got := hashFiles(t, inputs...); got != before {
			t.Errorf("after %s the Compose files changed", step)
		}
	}
	check("up")
	child, res, err := e.Fork(ctx, ForkOptions{Caller: c, Spec: spec, Parent: Target{ID: penv.ID}})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	check("fork")
	cenv := child.Env()
	// The child is its own project with its own override, ports and data (FR-3, FR-5, FR-8).
	childProject := "orders-" + strings.ToLower(cenv.Slug)
	childOverride := filepath.Join(root, ".spwn", "forks", cenv.Slug, "compose.override.yml")
	cmds := strings.Join(f.Commands(), "\n")
	if !strings.Contains(cmds, "compose -p "+childProject+" --project-directory "+root+" -f "+inputs[0]+" -f "+childOverride+" up --detach --no-deps postgres") {
		t.Errorf("child not started as its own project:\n%s", cmds)
	}
	if body, err := os.ReadFile(childOverride); err != nil || !strings.Contains(string(body), strconv.Quote(cenv.Data["pgdata"].Path)) ||
		!strings.Contains(string(body), `published: "`+strconv.Itoa(cenv.Ports["pg"])+`"`) {
		t.Errorf("child override: %v\n%s", err, body)
	}
	pgID := penv.Services["db"].ContainerID
	if !strings.Contains(cmds, "pause "+pgID) || !strings.Contains(cmds, "unpause "+pgID) {
		t.Errorf("parent's Postgres was not paused and resumed:\n%s", cmds)
	}
	if res.PauseMS < 0 {
		t.Errorf("pause_ms = %d", res.PauseMS)
	}
	_ = child.Stop(ctx)
	_ = parent.Stop(ctx)
	reset, err := e.Reset(ctx, ResetOptions{Caller: c, Spec: spec, Target: Target{ID: penv.ID}})
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	check("reset")
	_ = reset.Stop(ctx)
	if err := e.Down(ctx, DownOptions{Caller: c, Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	check("down")
	if r := f.Running(); len(r) != 0 {
		t.Errorf("containers left: %v", r)
	}
	assertDoctorClean(t, e)
}

func TestComposeRestartThenDegraded(t *testing.T) {
	e, f := composeEngine(t)
	root := t.TempDir()
	spec := composeWorld(t, root)
	spec.Compose.Include = "all" // the worker is started too, with the infra stage, and no readiness (FR-4)
	f.OnRun = func(name string) (int, bool) {
		if strings.HasSuffix(name, "-worker-1") {
			return 2, true
		}
		return 0, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root, "MY_STRIPE=x"), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	env := s.Env()
	if _, ok := env.Services["worker"]; !ok {
		t.Fatalf("include = all did not start the unlisted service; services: %v", sortedKeys(env.Services))
	}
	done := make(chan error, 1)
	go func() { done <- s.Supervise(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && s.Env().State != registry.StateDegraded {
		time.Sleep(20 * time.Millisecond)
	}
	env = s.Env()
	if env.State != registry.StateDegraded || env.Services["worker"].Restarts != maxRestarts {
		t.Fatalf("state %s, restarts %d", env.State, env.Services["worker"].Restarts)
	}
	ups := 0
	for _, c := range f.Commands() {
		if strings.Contains(c, "up --detach --no-deps worker") {
			ups++
		}
	}
	if ups != 1+maxRestarts {
		t.Errorf("compose up of the worker ran %d times, want %d (start plus restarts)", ups, 1+maxRestarts)
	}
	if running, _ := e.containerState(ctx, nil, env.Services["db"].ContainerID); !running {
		t.Errorf("sibling container stopped")
	}
	cancel()
	<-done
	if err := e.Down(context.Background(), DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	assertDoctorClean(t, e)
}

// A crashed up leaves a Compose project with no record of some of it; down and doctor find it all by label.
func TestComposeLeftoverRemovedByLabel(t *testing.T) {
	e, f := composeEngine(t)
	root := t.TempDir()
	spec := composeWorld(t, root)
	ctx := context.Background()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root, "MY_STRIPE=x"), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	env := s.Env()
	// The owner dies without stopping anything, and the record forgets a service it started.
	delete(env.Services, "api")
	env.Owner = &registry.Process{PID: 1 << 22}
	_ = e.deps.Store.Put(ctx, &env)
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	if r := f.Running(); len(r) != 0 {
		t.Errorf("containers left after down: %v", r)
	}
	if v, n := f.Volumes(), f.Networks(); len(v)+len(n) != 0 {
		t.Errorf("volumes %v networks %v left after down", v, n)
	}
	assertDoctorClean(t, e)
}

func TestComposeInHookAndCheckpoint(t *testing.T) {
	e, f := composeEngine(t)
	root := t.TempDir()
	gitRepo(t, root)
	spec := composeWorld(t, root)
	spec.Fork = config.Fork{Worktree: "shared", Branch: "spwn/{{ env.slug }}"}
	h := addHook(spec, config.HookProvision, "migrate", `psql -c 'select {{ ports.pg }}' # migrate`)
	h.In = "db"
	ctx := context.Background()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root, "MY_STRIPE=x"), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupEnv(t, e, s, spec)
	env := s.Env()
	pgID := env.Services["db"].ContainerID
	cmds := strings.Join(f.Commands(), "\n")
	if !strings.Contains(cmds, "exec --env-file /dev/stdin "+pgID+" sh -c psql -c 'select 5432' # migrate") {
		t.Errorf("in hook did not run inside the compose container:\n%s", cmds)
	}
	_ = os.WriteFile(filepath.Join(env.Data["pgdata"].Path, "PG_VERSION"), []byte("17\n"), 0o644)
	before := len(f.Calls)
	child, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root, "MY_STRIPE=x"), Spec: spec, Parent: Target{ID: env.ID}})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	defer func() { _ = child.Stop(ctx) }()
	var seq []string
	for _, c := range f.Calls[before:] {
		a := strings.Join(c.Args, " ")
		switch {
		case strings.Contains(a, "CHECKPOINT"):
			seq = append(seq, "checkpoint")
		case a == "exec "+pgID+" sync":
			seq = append(seq, "sync")
		case a == "pause "+pgID:
			seq = append(seq, "pause")
		case a == "unpause "+pgID:
			seq = append(seq, "unpause")
		}
	}
	if got := strings.Join(seq, "|"); got != "checkpoint|sync|pause|unpause" {
		t.Errorf("fork sequence = %q", got)
	}
}
