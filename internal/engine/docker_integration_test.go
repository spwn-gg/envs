//go:build integration_docker

package engine

import (
	"bytes"
	"context"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/drivers/container"
	"github.com/spwn-gg/envs/internal/paths"
	"github.com/spwn-gg/envs/internal/registry"
)

// dockerEngine is a test engine on the real docker CLI. These tests pull postgres:17, redis:7 and busybox.
func dockerEngine(t *testing.T) *Engine {
	t.Helper()
	e := newTestEngine(t, t.TempDir())
	e.deps.Runtime = drivers.DockerCLI{}
	e.deps.NetworkPool = netip.MustParsePrefix(paths.DefaultNetworkPool)
	e.containers = container.New(e.deps.Runtime).WithSubnetPool(e.deps.NetworkPool)
	if err := e.containers.Available(context.Background(), nil); err != nil {
		t.Skipf("no container runtime: %v", err)
	}
	return e
}

// psqlIn runs a query with the container's own psql and returns its output.
func psqlIn(t *testing.T, e *Engine, env registry.Env, sql string) string {
	t.Helper()
	ds := recordedContainer(&env, "postgres", env.Services["postgres"], nil, nil)
	var out bytes.Buffer
	code, err := e.containers.Exec(context.Background(), ds, drivers.ExecRequest{
		Argv: []string{"psql", "-qtA", "-U", "postgres", "-c", sql}, Stdout: &out, Stderr: &out})
	if err != nil || code != 0 {
		t.Fatalf("psql %q in %s: %d %v\n%s", sql, env.Slug, code, err, out.String())
	}
	return strings.TrimSpace(out.String())
}

func pgSpec(root string) *config.Spec {
	spec := testSpec(root)
	spec.Name = "dockertest"
	spec.Fork = config.Fork{Worktree: "shared", Branch: "spwn/{{ env.slug }}"}
	addPort(spec, "postgres", "pg", config.ProtocolTCP)
	addPort(spec, "redis", "redis", config.ProtocolTCP)
	pg := addContainer(spec, "postgres", "postgres:17", map[int]string{5432: "pg"})
	pg.Environment = map[string]string{"POSTGRES_HOST_AUTH_METHOD": "trust"}
	pg.StopGracePeriod = 30 * time.Second
	pg.Healthcheck = healthcheck(config.Healthcheck{Cmd: "pg_isready -q -h 127.0.0.1 -U postgres -p {{ ports.pg }}", Timeout: 120 * time.Second})
	d := addVolume(spec, "pgdata", "postgres", "empty")
	d.Mount = "/var/lib/postgresql/data"
	redis := addContainer(spec, "redis", "redis:7", map[int]string{6379: "redis"})
	redis.Healthcheck = healthcheck(config.Healthcheck{TCP: "redis", Timeout: 60 * time.Second})
	rd := addVolume(spec, "redisdata", "redis", "empty")
	rd.Mount = "/data"
	pg.PostStart = []config.ServiceHook{{Service: "postgres", Kind: config.PostStart, Name: "schema",
		Command: `psql -q -U postgres -c "create table if not exists t (id bigserial primary key, v int not null)"`,
		Timeout: time.Minute, OnFail: config.OnFailAbort}}
	return spec
}

// TestDockerPostgresRedis: images only, no Postgres or Redis tools on the host (PRD 006 acceptance).
func TestDockerPostgresRedis(t *testing.T) {
	e := dockerEngine(t)
	root := t.TempDir()
	spec := pgSpec(root)
	ctx := context.Background()
	s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	t.Cleanup(func() {
		_ = s.Stop(ctx)
		_ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
	})
	env := s.Env()
	checkNetworkAndLogs(t, e, &env)
	psqlIn(t, e, env, "insert into t (v) values (42)")
	if got := psqlIn(t, e, env, "select v from t"); got != "42" {
		t.Errorf("row = %q", got)
	}
	st, err := e.Status(ctx, "", root, spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, sv := range st.Services {
		if !sv.Alive || !sv.Ready {
			t.Errorf("%s not ready: %+v", sv.Name, sv)
		}
	}
	_ = s.Stop(ctx)
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	_, _ = drivers.DockerCLI{}.Run(ctx, drivers.Call{Args: []string{"ps", "--all", "--quiet", "--filter", "label=spwn.env=" + env.ID}, Stdout: &out})
	if strings.TrimSpace(out.String()) != "" {
		t.Errorf("containers left: %s", out.String())
	}
	if exists(env.DataRoot) {
		t.Errorf("data root left")
	}
}

// checkNetworkAndLogs asserts the resource bounds against real Docker: the env network's subnet is a /24 from the
// network pool, and every container uses the rotating local log driver.
func checkNetworkAndLogs(t *testing.T, e *Engine, env *registry.Env) {
	t.Helper()
	ctx := context.Background()
	var out bytes.Buffer
	if _, err := e.deps.Runtime.Run(ctx, drivers.Call{Args: []string{"network", "inspect", "--format",
		"{{range .IPAM.Config}}{{.Subnet}} {{end}}", networkName(env)}, Stdout: &out}); err != nil {
		t.Fatalf("network inspect: %v", err)
	}
	sub, err := netip.ParsePrefix(strings.TrimSpace(out.String()))
	if err != nil {
		t.Fatalf("network %s subnet %q: %v", networkName(env), out.String(), err)
	}
	if sub.Bits() != 24 || !e.deps.NetworkPool.Contains(sub.Addr()) {
		t.Errorf("network %s subnet %s is not a /24 in %s", networkName(env), sub, e.deps.NetworkPool)
	}
	for name := range env.Services {
		out.Reset()
		if _, err := e.deps.Runtime.Run(ctx, drivers.Call{Args: []string{"inspect", "--format",
			"{{.HostConfig.LogConfig.Type}} {{index .HostConfig.LogConfig.Config \"max-size\"}}",
			containerName(env, name)}, Stdout: &out}); err != nil {
			t.Fatalf("inspect %s: %v", name, err)
		}
		if got := strings.TrimSpace(out.String()); got != "local 10m" {
			t.Errorf("%s log config = %q, want local 10m", name, got)
		}
	}
}

// TestDockerForkConsistency is the images-only consistency proof (PRD 006 acceptance): a fork during a write load
// gives a child whose Postgres recovers and holds a gap-free prefix of the parent's rows.
func TestDockerForkConsistency(t *testing.T) {
	e := dockerEngine(t)
	root := t.TempDir()
	gitRepo(t, root)
	spec := pgSpec(root)
	loader := addContainer(spec, "loader", "postgres:17", nil)
	loader.DependsOn = []string{"postgres"}
	// Children idle: their own inserts would follow recovery's sequence skip-ahead and blur the check below.
	loader.Command = `sh -c '[ -n "$SPWN_PARENT_ID" ] && exec sleep 86400; while true; do psql -q -h {{ services.postgres.host }} -U postgres -c "insert into t (v) select g from generate_series(1, 50) g" >/dev/null || exit 1; done'`
	ctx := context.Background()
	parent, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	t.Cleanup(func() {
		_ = parent.Stop(ctx)
		_ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
	})
	time.Sleep(3 * time.Second)

	child, res, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: parent.Env().ID}})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	t.Logf("fork pause %d ms", res.PauseMS)
	cenv := child.Env()
	psqlIn(t, e, cenv, "create extension if not exists amcheck")
	psqlIn(t, e, cenv, "select bt_index_check('t_pkey', true)")
	count, _ := strconv.Atoi(psqlIn(t, e, cenv, "select count(*) from t"))
	max, _ := strconv.Atoi(psqlIn(t, e, cenv, "select coalesce(max(id), 0) from t"))
	pmax, _ := strconv.Atoi(psqlIn(t, e, parent.Env(), "select coalesce(max(id), 0) from t"))
	if count == 0 || count != max || pmax < max {
		t.Errorf("child rows %d, max id %d, parent max id %d: want a non-empty gap-free prefix", count, max, pmax)
	}
	_ = child.Stop(ctx)
}

// TestDockerRestartThenDegraded: a container that exits non-zero is restarted 3 times, then the env is degraded.
func TestDockerRestartThenDegraded(t *testing.T) {
	e := dockerEngine(t)
	root := t.TempDir()
	spec := testSpec(root)
	spec.Name = "dockerrestart"
	crash := addContainer(spec, "crash", "busybox", nil)
	crash.Command = `sh -c 'sleep 0.5; exit 3'`
	ctx, cancel := context.WithCancel(context.Background())
	s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = e.Down(context.Background(), DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
	})
	done := make(chan error, 1)
	go func() { done <- s.Supervise(ctx) }()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) && s.Env().State != registry.StateDegraded {
		time.Sleep(200 * time.Millisecond)
	}
	if env := s.Env(); env.State != registry.StateDegraded || env.Services["crash"].Restarts != maxRestarts {
		t.Errorf("state %s, restarts %d", env.State, env.Services["crash"].Restarts)
	}
	cancel()
	<-done
}

// TestDockerLockParksContainers is PRD 013 acceptance 2 for containers: the lock hands over from one env to the
// other, and the parked env has no running container while doctor finds nothing.
func TestDockerLockParksContainers(t *testing.T) {
	e := dockerEngine(t)
	e.deps.Daemon = true
	specs := map[string]*config.Spec{}
	e.deps.LoadSpec = func(_ context.Context, env *registry.Env) (*config.Spec, error) {
		return specFor(specs[env.Worktree], env), nil
	}
	newSpec := func() *config.Spec {
		root := t.TempDir()
		spec := testSpec(root)
		spec.Name = "dockerlock"
		spec.Limits.Active, spec.Limits.LockIdle = 1, time.Hour
		addPort(spec, "redis", "redis", config.ProtocolTCP)
		redis := addContainer(spec, "redis", "redis:7", map[int]string{6379: "redis"})
		redis.Healthcheck = healthcheck(config.Healthcheck{TCP: "redis", Timeout: 60 * time.Second})
		rd := addVolume(spec, "redisdata", "redis", "empty")
		rd.Mount = "/data"
		specs[root] = spec
		return spec
	}
	ctx := context.Background()
	specA, specB := newSpec(), newSpec()
	a, err := e.Up(ctx, UpOptions{Caller: caller(specA.Root), Spec: specA, Lock: &LockRequest{NoWait: true}})
	if err != nil {
		t.Fatalf("up A: %v", err)
	}
	e.Keep(a)
	b, err := e.Up(ctx, UpOptions{Caller: caller(specB.Root), Spec: specB, Lock: &LockRequest{NoWait: true}})
	if err != nil || !b.Parked() {
		t.Fatalf("up B: parked %v, %v", b != nil && b.Parked(), err)
	}
	envA, envB := a.Env(), b.Env()
	t.Cleanup(func() {
		for _, x := range []struct {
			id   string
			spec *config.Spec
		}{{envA.ID, specA}, {envB.ID, specB}} {
			_ = e.Release(ctx, x.id, true)
			_ = e.Down(ctx, DownOptions{Caller: caller(x.spec.Root), ID: x.id, Spec: x.spec, Force: true})
		}
	})
	running := func(id string) string {
		var out bytes.Buffer
		_, _ = drivers.DockerCLI{}.Run(ctx, drivers.Call{Args: []string{"ps", "--quiet", "--filter", "label=spwn.env=" + id},
			Stdout: &out})
		return strings.TrimSpace(out.String())
	}
	if running(envA.ID) == "" || running(envB.ID) != "" {
		t.Fatalf("before the hand-over: A %q, B %q", running(envA.ID), running(envB.ID))
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.Lock(ctx, LockOptions{Caller: caller(specB.Root), Target: Target{ID: envB.ID}, Wait: true, Timeout: 5 * time.Minute})
		done <- err
	}()
	time.Sleep(500 * time.Millisecond)
	if _, err := e.Unlock(ctx, UnlockOptions{Caller: caller(specA.Root), Target: Target{ID: envA.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("lock B: %v", err)
	}
	if rec, _ := e.deps.Store.Get(ctx, envA.ID); rec == nil || !rec.Parked() {
		t.Fatalf("A is not parked: %+v", rec)
	}
	if ids := running(envA.ID); ids != "" {
		t.Errorf("parked A still runs containers %s", ids)
	}
	if running(envB.ID) == "" {
		t.Errorf("B runs no container after the grant")
	}
	assertDoctorClean(t, e)
}
