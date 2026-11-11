package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/drivers/drivertest"
	"github.com/spwn-gg/envs/internal/registry"
)

// containerEngine returns a test engine and the fake runtime it uses.
func containerEngine(t *testing.T) (*Engine, *drivertest.Fake) {
	t.Helper()
	e := newTestEngine(t, t.TempDir())
	f := drivertest.New()
	f.AllLogs = "database system is ready to accept connections\n"
	e.deps.Runtime = f
	e.containers = newContainers(f)
	return e, f
}

func addContainer(s *config.Spec, name, image string, portMap map[int]string) *config.Service {
	svc := &config.Service{Name: name, Driver: config.DriverContainer, Image: image, Stage: config.StageInfra,
		Restart: config.RestartOnFailure, StopTimeout: 10 * time.Second, PortMap: portMap, Env: map[string]string{}}
	s.Services[name] = svc
	return svc
}

// fullishSpec is the spec's full example in miniature: Postgres and Redis images, an API process, a secret.
func fullishSpec(root string) *config.Spec {
	spec := testSpec(root)
	spec.Name = "orders"
	addPort(spec, "api", config.ProtocolHTTP)
	addPort(spec, "pg", config.ProtocolTCP)
	spec.Ports[1].Env = "PGPORT"
	addPort(spec, "redis", config.ProtocolTCP)
	pg := addContainer(spec, "postgres", "postgres:17", map[int]string{5432: "pg"})
	pg.Env = map[string]string{"POSTGRES_PASSWORD": "dev", "POSTGRES_DB": "orders"}
	pg.Ready = ready(config.Ready{Cmd: "pg_isready -U postgres -p {{ ports.pg }}"})
	pg.Secrets = true
	redis := addContainer(spec, "redis", "redis:7", map[int]string{6379: "redis"})
	redis.Command = `redis-server --save "" --appendonly yes`
	redis.Ready = ready(config.Ready{Log: "ready to accept"})
	d := addData(spec, "pgdata", "postgres", "empty")
	d.Mount = "/var/lib/postgresql/data"
	d.URL = "postgres://postgres:dev@{{ services.postgres.host }}:{{ ports.pg }}/orders?sslmode=disable"
	api := addService(spec, "api", "serve", map[string]string{"HELPER_PORTVAR": "API_PORT"})
	api.Ready = ready(config.Ready{HTTP: "/"})
	spec.Secrets.Refs = map[string]string{"STRIPE_KEY": "MY_STRIPE"}
	spec.EnvFile.Vars = map[string]string{"DATABASE_URL": "{{ data.pgdata.url }}", "PG_HOSTPORT": "{{ ports.pg }}"}
	addHook(spec, config.HookCreate, "env", `printenv > {{ state.dir }}/create.env`)
	return spec
}

func TestContainerUp(t *testing.T) {
	e, f := containerEngine(t)
	root := t.TempDir()
	spec := fullishSpec(root)
	ctx := context.Background()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root, "MY_STRIPE=sk_test_secret"), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	env := s.Env()
	pgPort, redisPort := strconv.Itoa(env.Ports["pg"]), strconv.Itoa(env.Ports["redis"])
	pgName := "spwn-orders-" + env.Slug + "-postgres"
	net := "spwn-" + env.Slug

	cmds := strings.Join(f.Commands(), "\n")
	for _, want := range []string{
		"version --format {{.Server.Version}}",
		"pull --quiet postgres:17",
		"network create --label spwn.env=" + env.ID + " " + net,
		"run --detach --name " + pgName + " --log-driver local --log-opt max-size=10m --log-opt max-file=3 --label spwn.env=" + env.ID + " --label spwn.project=orders --label spwn.service=postgres" +
			" --network " + net + " --network-alias postgres --publish 127.0.0.1:" + pgPort + ":5432" +
			" --mount type=bind,source=" + env.Data["pgdata"].Path + ",target=/var/lib/postgresql/data --env-file /dev/stdin postgres:17",
		"--publish 127.0.0.1:" + redisPort + ":6379 --env-file /dev/stdin redis:7 redis-server --save  --appendonly yes",
		// Readiness runs inside the container, against the container's own port (PRD 006 FR-9, FR-10).
		" sh -c pg_isready -U postgres -p 5432",
	} {
		if !strings.Contains(cmds, want) {
			t.Errorf("no call containing %q in:\n%s", want, cmds)
		}
	}
	for _, c := range f.Calls {
		if strings.Contains(strings.Join(c.Args, " "), "sk_test_secret") || strings.Contains(strings.Join(c.Args, " "), "POSTGRES_PASSWORD=") {
			t.Errorf("a value reached argv: %v", c.Args)
		}
	}
	var pgEnv, redisEnv string
	for _, c := range f.Calls {
		if len(c.Args) > 0 && c.Args[0] == "run" {
			if strings.Contains(strings.Join(c.Args, " "), "postgres:17") {
				pgEnv = c.Stdin
			} else {
				redisEnv = c.Stdin
			}
		}
	}
	for _, want := range []string{"POSTGRES_PASSWORD=dev", "PGPORT=5432", "SPWN_PORT_PG=5432", "STRIPE_KEY=sk_test_secret",
		"DATABASE_URL=postgres://postgres:dev@postgres:5432/orders?sslmode=disable", "SPWN_ENV_ID=" + env.ID} {
		if !strings.Contains(pgEnv, want+"\n") {
			t.Errorf("postgres env file lacks %q:\n%s", want, pgEnv)
		}
	}
	if strings.Contains(redisEnv, "sk_test_secret") {
		t.Errorf("a secret reached a container without secrets = true")
	}
	if strings.Contains(pgEnv, "MY_STRIPE=") || strings.Contains(pgEnv, "PATH=") {
		t.Errorf("the caller's environment leaked into a container:\n%s", pgEnv)
	}
	// The host sees host ports and 127.0.0.1-style URLs; the alias only resolves inside the network.
	created, _ := os.ReadFile(filepath.Join(root, ".spwn", "create.env"))
	if !strings.Contains(string(created), "PG_HOSTPORT="+pgPort+"\n") || !strings.Contains(string(created), "PGPORT="+pgPort+"\n") {
		t.Errorf("host env lacks host ports:\n%s", created)
	}
	ctxFile, _ := os.ReadFile(filepath.Join(root, ".spwn", "context.json"))
	if strings.Contains(string(ctxFile), "sk_test_secret") {
		t.Errorf("context.json holds a secret")
	}

	st, err := e.Status(ctx, "", root, spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, sv := range st.Services {
		if !sv.Alive || !sv.Ready {
			t.Errorf("service %s not alive and ready: %+v", sv.Name, sv)
		}
	}

	_ = s.Stop(ctx)
	if r := f.Running(); len(r) != 0 {
		t.Errorf("Ctrl-C left containers %v", r)
	}
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	cmds = strings.Join(f.Commands(), "\n")
	if !strings.Contains(cmds, "ps --all --quiet --filter label=spwn.env="+env.ID) || !strings.Contains(cmds, "network rm "+net) {
		t.Errorf("down did not sweep by label and remove the network:\n%s", cmds)
	}
	if exists(env.DataRoot) {
		t.Errorf("down left the data root")
	}
	assertDoctorClean(t, e)
}

func TestContainerNoRuntimeRefusedBeforeAllocation(t *testing.T) {
	e, f := containerEngine(t)
	f.Down = true
	root := t.TempDir()
	_, err := e.Up(context.Background(), UpOptions{Caller: caller(root), Spec: fullishSpec(root)})
	if !errors.Is(err, ErrNoRuntime) || !strings.Contains(err.Error(), "docker") {
		t.Fatalf("err = %v, want ErrNoRuntime naming docker", err)
	}
	if all, _ := e.deps.Store.List(context.Background()); len(all) != 0 {
		t.Errorf("%d envs registered", len(all))
	}
	if len(f.Calls) != 1 {
		t.Errorf("calls after the version check: %v", f.Commands())
	}
}

func TestContainerInHook(t *testing.T) {
	for _, tc := range []struct {
		name string
		exit int
	}{{"ok", 0}, {"fails", 4}} {
		t.Run(tc.name, func(t *testing.T) {
			e, f := containerEngine(t)
			f.ExecExit = func(_ string, argv []string) int {
				if strings.Contains(strings.Join(argv, " "), "migrate") {
					return tc.exit
				}
				return 0
			}
			root := t.TempDir()
			spec := fullishSpec(root)
			h := addHook(spec, config.HookProvision, "migrate", `psql -c 'select {{ ports.pg }}' # migrate`)
			h.In = "postgres"
			s, err := e.Up(context.Background(), UpOptions{Caller: caller(root, "MY_STRIPE=x"), Spec: spec})
			defer func() { _ = s.Stop(context.Background()) }()
			var exec drivertest.Call
			for _, c := range f.Calls {
				if strings.Contains(strings.Join(c.Args, " "), "migrate") {
					exec = c
				}
			}
			if got := strings.Join(exec.Args, " "); !strings.HasSuffix(got, "sh -c psql -c 'select 5432' # migrate") ||
				!strings.HasPrefix(got, "exec --env-file /dev/stdin ") {
				t.Errorf("in-hook call = %q", got)
			}
			if !strings.Contains(exec.Stdin, "SPWN_PHASE=provision\n") {
				t.Errorf("in-hook env lacks SPWN_PHASE:\n%s", exec.Stdin)
			}
			if tc.exit == 0 && err != nil {
				t.Fatalf("up: %v", err)
			}
			if tc.exit != 0 {
				var se *StepError
				if !errors.As(err, &se) || s.Env().State != registry.StateFailed {
					t.Errorf("a failing in-hook did not fail the env: %v", err)
				}
			}
		})
	}
}

func TestContainerRestartThenDegraded(t *testing.T) {
	e, f := containerEngine(t)
	f.OnRun = func(name string) (int, bool) {
		if strings.HasSuffix(name, "-flaky") {
			return 2, true
		}
		return 0, false
	}
	root := t.TempDir()
	spec := testSpec(root)
	addContainer(spec, "flaky", "busybox", nil)
	steady := addContainer(spec, "steady", "busybox", nil)
	steady.Stage = config.StageApp
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Supervise(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && s.Env().State != registry.StateDegraded {
		time.Sleep(20 * time.Millisecond)
	}
	env := s.Env()
	if env.State != registry.StateDegraded || env.Services["flaky"].Restarts != maxRestarts {
		t.Fatalf("state %s, restarts %d", env.State, env.Services["flaky"].Restarts)
	}
	if running, _ := e.containerState(ctx, nil, env.Services["steady"].ContainerID); !running {
		t.Errorf("sibling container stopped")
	}
	cancel()
	<-done
}

func TestContainerForkPausesAndCheckpointsInside(t *testing.T) {
	e, f := containerEngine(t)
	root := t.TempDir()
	gitRepo(t, root)
	spec := fullishSpec(root)
	spec.Fork = config.Fork{Worktree: "shared", Branch: "spwn/{{ env.slug }}"}
	spec.Services["postgres"].Env["POSTGRES_USER"] = "app"
	ctx := context.Background()
	parent, err := e.Up(ctx, UpOptions{Caller: caller(root, "MY_STRIPE=x"), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupEnv(t, e, parent, spec)
	penv := parent.Env()
	// Make the data look like a Postgres cluster so the fork checkpoints it.
	_ = os.WriteFile(filepath.Join(penv.Data["pgdata"].Path, "PG_VERSION"), []byte("17\n"), 0o644)
	_ = os.WriteFile(filepath.Join(penv.Data["pgdata"].Path, "postmaster.pid"), []byte("1\n"), 0o644)
	pgID := penv.Services["postgres"].ContainerID
	before := len(f.Calls)

	child, res, err := e.Fork(ctx, ForkOptions{Caller: caller(root, "MY_STRIPE=x"), Spec: spec, Parent: Target{ID: penv.ID}})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	defer func() { _ = child.Stop(ctx) }()
	var seq []string
	for _, c := range f.Calls[before:] {
		a := strings.Join(c.Args, " ")
		switch {
		case strings.Contains(a, "CHECKPOINT"):
			seq = append(seq, "checkpoint:"+a)
		case a == "exec "+pgID+" sync":
			seq = append(seq, "sync")
		case a == "pause "+pgID:
			seq = append(seq, "pause")
		case a == "unpause "+pgID:
			seq = append(seq, "unpause")
		}
	}
	want := []string{"checkpoint:exec " + pgID + " psql -U app -X -q -c CHECKPOINT", "sync", "pause", "unpause"}
	if strings.Join(seq, "|") != strings.Join(want, "|") {
		t.Errorf("fork sequence = %q, want %q", seq, want)
	}
	cenv := child.Env()
	if exists(filepath.Join(cenv.Data["pgdata"].Path, "postmaster.pid")) {
		t.Errorf("child kept postmaster.pid")
	}
	cmds := strings.Join(f.Commands()[before:], "\n")
	if !strings.Contains(cmds, "--network spwn-"+cenv.Slug) ||
		!strings.Contains(cmds, "source="+cenv.Data["pgdata"].Path+",target=/var/lib/postgresql/data") {
		t.Errorf("child containers not on the child's network and data:\n%s", cmds)
	}
	if res.PauseMS < 0 {
		t.Errorf("pause_ms = %d", res.PauseMS)
	}
	if _, paused := e.containerState(ctx, nil, pgID); paused {
		t.Errorf("parent left paused")
	}
}

func TestContainerLeftoverRemovedByLabel(t *testing.T) {
	e, f := containerEngine(t)
	root := t.TempDir()
	spec := fullishSpec(root)
	ctx := context.Background()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root, "MY_STRIPE=x"), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	env := s.Env()
	// A container the registry never recorded (spwn died between run and the record write).
	_, _ = f.Run(ctx, runCall("spwn-orders-"+env.Slug+"-ghost", env.ID))
	// The owner dies without stopping anything.
	env.Owner = &registry.Process{PID: 1 << 22}
	_ = e.deps.Store.Put(ctx, &env)
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	if r := f.Running(); len(r) != 0 {
		t.Errorf("containers left after down: %v", r)
	}
	assertDoctorClean(t, e)
}

func newContainers(f *drivertest.Fake) *container.Driver { return container.New(f) }

func runCall(name, envID string) drivers.Call {
	return drivers.Call{Args: []string{"run", "--detach", "--name", name, "--label", "spwn.env=" + envID, "busybox"}}
}

// A golden build that starts a container service removes the build env's containers and network when it is done,
// the way `down` does; otherwise every build leaves a network that `doctor` reports as orphaned.
func TestGoldenBuildRemovesItsNetwork(t *testing.T) {
	e, f := containerEngine(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "seed"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(root)
	spec.Name = "golden"
	addPort(spec, "pg", config.ProtocolTCP)
	pg := addContainer(spec, "postgres", "postgres:17", map[int]string{5432: "pg"})
	pg.Ready = ready(config.Ready{Log: "ready to accept"})
	d := addData(spec, "pgdata", "postgres", "snapshot:seeded")
	d.Mount = "/var/lib/postgresql/data"
	addSnapshot(spec, "seeded", []string{`echo seeded > {{ data.pgdata.path }}/seed.txt`}, []string{"seed/**"})

	s := mustUp(t, e, spec)
	defer cleanupEnv(t, e, s, spec)
	env := s.Env()

	out, err := f.Run(context.Background(), drivers.Call{Args: []string{"network", "ls", "--quiet"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(out)), "spwn-"+env.Slug; got != want {
		t.Errorf("networks after the build = %q, want only the live env's %q", got, want)
	}
	creates, rms := 0, 0
	for _, c := range f.Commands() {
		switch {
		case strings.HasPrefix(c, "network create"):
			creates++
		case strings.HasPrefix(c, "network rm"):
			rms++
		}
	}
	if creates != 2 || rms != 1 {
		t.Errorf("network create/rm calls = %d/%d, want 2/1 (the build's network removed, the env's kept)", creates, rms)
	}
}
