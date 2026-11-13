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

// addContainer declares an image service; portMap (container port -> port name) also fills in the owner and
// target of the matching ports added with addPort.
func addContainer(s *config.Spec, name, image string, portMap map[int]string) *config.Service {
	if portMap == nil {
		portMap = map[int]string{}
	}
	svc := &config.Service{Name: name, Driver: config.DriverContainer, Image: image,
		Restart: config.RestartOnFailure, StopGracePeriod: 10 * time.Second, PortMap: portMap, Environment: map[string]string{}}
	for cport, pname := range portMap {
		for i := range s.Ports {
			if s.Ports[i].Name == pname {
				s.Ports[i].Service, s.Ports[i].Target = name, cport
			}
		}
	}
	s.Services[name] = svc
	return svc
}

// fullishSpec is the spec's full example in miniature: Postgres and Redis images, an API process, a secret.
func fullishSpec(root string) *config.Spec {
	spec := testSpec(root)
	spec.Name = "orders"
	addPort(spec, "api", "api", config.ProtocolHTTP)
	addPort(spec, "postgres", "pg", config.ProtocolTCP)
	spec.Ports[1].Env = "PGPORT"
	addPort(spec, "redis", "redis", config.ProtocolTCP)
	pg := addContainer(spec, "postgres", "postgres:17", map[int]string{5432: "pg"})
	pg.Environment = map[string]string{"POSTGRES_PASSWORD": "dev", "POSTGRES_DB": "orders", "DATABASE_URL": "{{ volumes.pgdata.url }}"}
	pg.Healthcheck = healthcheck(config.Healthcheck{Cmd: "pg_isready -U postgres -p {{ ports.pg }}"})
	pg.Secrets = []string{"STRIPE_KEY"}
	redis := addContainer(spec, "redis", "redis:7", map[int]string{6379: "redis"})
	redis.Command = `redis-server --save "" --appendonly yes`
	redis.Healthcheck = healthcheck(config.Healthcheck{Log: "ready to accept"})
	d := addVolume(spec, "pgdata", "postgres", "empty")
	d.Mount = "/var/lib/postgresql/data"
	d.URL = "postgres://postgres:dev@{{ services.postgres.host }}:{{ ports.pg }}/orders?sslmode=disable"
	api := addService(spec, "api", "serve", map[string]string{"HELPER_PORTVAR": "API_PORT"})
	api.Healthcheck = healthcheck(config.Healthcheck{HTTP: "/"})
	addSecret(spec, "STRIPE_KEY", "MY_STRIPE")
	spec.EnvFile.Environment = map[string]string{"DATABASE_URL": "{{ volumes.pgdata.url }}", "PG_HOSTPORT": "{{ ports.pg }}"}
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
		t.Errorf("a secret reached a container that does not list it")
	}
	if strings.Contains(pgEnv, "MY_STRIPE=") || strings.Contains(pgEnv, "PATH=") {
		t.Errorf("the caller's environment leaked into a container:\n%s", pgEnv)
	}
	// FR-16: the env file and other services' ports stay out of a container; it declares what it needs.
	for _, leak := range []string{"PG_HOSTPORT=", "REDIS_PORT=", "SPWN_PORT_REDIS=", "API_PORT="} {
		if strings.Contains(pgEnv, leak) {
			t.Errorf("postgres env has %q, which it did not declare:\n%s", leak, pgEnv)
		}
	}
	if strings.Contains(redisEnv, "PGPORT=") || strings.Contains(redisEnv, "DATABASE_URL=") {
		t.Errorf("redis env has another service's port or the env file:\n%s", redisEnv)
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
	addContainer(spec, "steady", "busybox", nil)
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
	spec.Services["postgres"].Environment["POSTGRES_USER"] = "app"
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

// containerEnvOf returns the env file the fake runtime received for the container whose run args contain image.
func containerEnvOf(f *drivertest.Fake, image string) string {
	for _, c := range f.Calls {
		if len(c.Args) > 0 && c.Args[0] == "run" && strings.Contains(strings.Join(c.Args, " "), image) {
			return c.Stdin
		}
	}
	return ""
}

// hasLine reports whether env (one NAME=value per line) has exactly the line kv.
func hasLine(env, kv string) bool {
	for _, line := range strings.Split(env, "\n") {
		if line == kv {
			return true
		}
	}
	return false
}

// hasVar reports whether env sets name, whatever the value.
func hasVar(env, name string) bool {
	for _, line := range strings.Split(env, "\n") {
		if strings.HasPrefix(line, name+"=") {
			return true
		}
	}
	return false
}

// TestContainerEnvironmentScoped and TestHostEnvironmentIncludesEnvFile are PRD 014 FR-16: a container gets its
// environment, its own ports, the automatic variables and its listed secrets and nothing from [env_file]; a host
// process and a host hook get [env_file] and every port.
func TestContainerEnvironmentScoped(t *testing.T) {
	e, f := containerEngine(t)
	root := t.TempDir()
	spec := fullishSpec(root)
	s, err := e.Up(context.Background(), UpOptions{Caller: caller(root, "MY_STRIPE=sk_test_secret"), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	defer cleanupEnv(t, e, s, spec)
	env := s.Env()
	pgEnv, redisEnv := containerEnvOf(f, "postgres:17"), containerEnvOf(f, "redis:7")
	for _, want := range []string{"SPWN_ENV_ID=" + env.ID, "SPWN_ENV_SLUG=" + env.Slug, "SPWN_PARENT_ID=",
		"SPWN_PORT_PG=5432", "PGPORT=5432", "POSTGRES_DB=orders", "STRIPE_KEY=sk_test_secret",
		"DATABASE_URL=postgres://postgres:dev@postgres:5432/orders?sslmode=disable"} {
		if !hasLine(pgEnv, want) {
			t.Errorf("postgres lacks %q:\n%s", want, pgEnv)
		}
	}
	for _, leak := range []string{"PG_HOSTPORT", "REDIS_PORT", "SPWN_PORT_REDIS", "API_PORT", "SPWN_PORT_API", "MY_STRIPE", "PATH", "SPWN_WORKTREE", "SPWN_CONTEXT"} {
		if hasVar(pgEnv, leak) {
			t.Errorf("postgres has %s, which it did not declare", leak)
		}
	}
	for _, want := range []string{"SPWN_PORT_REDIS=6379", "REDIS_PORT=6379"} {
		if !hasLine(redisEnv, want) {
			t.Errorf("redis lacks %q:\n%s", want, redisEnv)
		}
	}
	for _, leak := range []string{"PGPORT", "DATABASE_URL", "STRIPE_KEY"} {
		if hasVar(redisEnv, leak) {
			t.Errorf("redis has %s, which it did not declare", leak)
		}
	}
}

func TestHostEnvironmentIncludesEnvFile(t *testing.T) {
	e, _ := containerEngine(t)
	root := t.TempDir()
	spec := fullishSpec(root)
	dump := addService(spec, "dump", "sleep", nil)
	dump.Run = "printenv > {{ state.dir }}/dump.env && exec " + helperBin
	dump.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	s, err := e.Up(context.Background(), UpOptions{Caller: caller(root, "MY_STRIPE=sk_test_secret"), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	defer cleanupEnv(t, e, s, spec)
	env := s.Env()
	pg := strconv.Itoa(env.Ports["pg"])
	for _, f := range []string{"create.env", "dump.env"} {
		b, err := os.ReadFile(filepath.Join(root, ".spwn", f))
		if err != nil {
			t.Fatal(err)
		}
		got := string(b)
		for _, want := range []string{"PGPORT=" + pg, "SPWN_PORT_PG=" + pg, "REDIS_PORT=" + strconv.Itoa(env.Ports["redis"]),
			"API_PORT=" + strconv.Itoa(env.Ports["api"]), "PG_HOSTPORT=" + pg,
			"DATABASE_URL=postgres://postgres:dev@127.0.0.1:" + pg + "/orders?sslmode=disable", "SPWN_WORKTREE=" + root} {
			if !hasLine(got, want) {
				t.Errorf("%s lacks %q", f, want)
			}
		}
		if hasVar(got, "STRIPE_KEY") {
			t.Errorf("%s has a secret its target does not list", f)
		}
	}
}

// TestSecretsPerTarget is PRD 014 FR-17: a target gets exactly the secrets its list names; a declared secret nobody
// lists resolves but reaches no process; [env_file] secrets reach host processes through the env file.
func TestSecretsPerTarget(t *testing.T) {
	e, f := containerEngine(t)
	root := t.TempDir()
	spec := fullishSpec(root)
	for _, n := range []string{"A", "B", "C", "D"} {
		addSecret(spec, n, "SRC_"+n)
	}
	spec.Services["postgres"].Secrets = []string{"A"}
	spec.Hooks[config.HookCreate][0].Secrets = []string{"B"}
	spec.EnvFile.Secrets = []string{"C"}
	dump := addService(spec, "dump", "sleep", nil)
	dump.Run = "printenv > {{ state.dir }}/dump.env && exec " + helperBin
	dump.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
	dump.Secrets = []string{"B"}
	s, err := e.Up(context.Background(), UpOptions{Caller: caller(root, "MY_STRIPE=x", "SRC_A=va", "SRC_B=vb", "SRC_C=vc", "SRC_D=vd"), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	defer cleanupEnv(t, e, s, spec)
	pgEnv := containerEnvOf(f, "postgres:17")
	create, _ := os.ReadFile(filepath.Join(root, ".spwn", "create.env"))
	dumpEnv, _ := os.ReadFile(filepath.Join(root, ".spwn", "dump.env"))
	for name, want := range map[string]string{
		"postgres":    "A=va C=",
		"create hook": "B=vb C=vc A=",
		"dump":        "B=vb C=vc A=",
	} {
		got := map[string]string{"postgres": pgEnv, "create hook": string(create), "dump": string(dumpEnv)}[name]
		for _, kv := range strings.Fields(want) {
			k, v, _ := strings.Cut(kv, "=")
			if v == "" {
				if hasVar(got, k) {
					t.Errorf("%s got secret %s it does not list", name, k)
				}
			} else if !hasLine(got, kv) {
				t.Errorf("%s lacks %s", name, kv)
			}
		}
		if hasVar(got, "D") {
			t.Errorf("%s got D, which nothing lists", name)
		}
	}
	if !hasLine(string(create), "SRC_D=vd") {
		t.Errorf("the caller's own variables still reach host hooks")
	}
}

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
	addPort(spec, "postgres", "pg", config.ProtocolTCP)
	pg := addContainer(spec, "postgres", "postgres:17", map[int]string{5432: "pg"})
	pg.Healthcheck = healthcheck(config.Healthcheck{Log: "ready to accept"})
	d := addVolume(spec, "pgdata", "postgres", "snapshot:seeded")
	d.Mount = "/var/lib/postgresql/data"
	addSnapshot(spec, "seeded", []string{`echo seeded > {{ volumes.pgdata.path }}/seed.txt`}, []string{"seed/**"})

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
