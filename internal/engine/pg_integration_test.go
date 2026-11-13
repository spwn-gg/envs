//go:build integration_pg

package engine

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
)

// TestPostgresForkConsistency is the consistency proof (design §12, PRD 004 and 005): a fork taken while a writer
// inserts continuously gives a child that recovers, passes amcheck, and holds a gap-free prefix of the parent's
// rows. Needs initdb, postgres, pg_isready and psql (Postgres 16+) on PATH.
func TestPostgresForkConsistency(t *testing.T) {
	for _, bin := range []string{"initdb", "postgres", "pg_isready", "psql"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not on PATH", bin)
		}
	}
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	gitRepo(t, root)
	spec := testSpec(root)
	spec.Name = "pgproof"
	spec.Fork = config.Fork{Worktree: "shared", Branch: "spwn/{{ env.slug }}"}
	addPort(spec, "postgres", "pg", config.ProtocolTCP)
	pgSvc := &config.Service{Name: "postgres", Driver: config.DriverProcess, PortMap: map[int]string{},
		Restart: config.RestartNo, WorkingDir: "{{ worktree.path }}", StopSignal: "SIGINT", StopGracePeriod: 30 * time.Second,
		Run: `[ -f {{ volumes.pgdata.path }}/PG_VERSION ] || initdb -D {{ volumes.pgdata.path }} -U postgres --auth=trust >/dev/null; ` +
			`exec postgres -D {{ volumes.pgdata.path }} -p {{ ports.pg }} -k /tmp -c listen_addresses=127.0.0.1 -c fsync=on`,
		Healthcheck: healthcheck(config.Healthcheck{Cmd: "pg_isready -q -h 127.0.0.1 -p {{ ports.pg }}", Timeout: 60 * time.Second})}
	spec.Services["postgres"] = pgSvc
	addVolume(spec, "pgdata", "postgres", "empty").URL = "postgres://postgres@127.0.0.1:{{ ports.pg }}/postgres?sslmode=disable"
	addHook(spec, config.HookProvision, "schema",
		`psql -q -h 127.0.0.1 -p {{ ports.pg }} -U postgres -c "create table if not exists t (id bigserial primary key, v int not null)"`).DependsOn = []string{"postgres"}
	loader := &config.Service{Name: "loader", Driver: config.DriverProcess, PortMap: map[int]string{},
		Restart: config.RestartNo, WorkingDir: "{{ worktree.path }}", StopSignal: "SIGTERM", StopGracePeriod: 5 * time.Second,
		// Children idle: their own inserts would follow recovery's sequence skip-ahead and blur the check below.
		Run: `[ -n "$SPWN_PARENT_ID" ] && exec sleep 86400; while true; do psql -q -h 127.0.0.1 -p {{ ports.pg }} -U postgres -c "insert into t (v) select g from generate_series(1, 50) g" >/dev/null || exit 1; done`}
	spec.Services["loader"] = loader

	ctx := context.Background()
	parent := mustUp(t, e, spec)
	defer cleanupEnv(t, e, parent, spec)
	time.Sleep(2 * time.Second)

	child, res, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: parent.Env().ID}})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	t.Logf("pause %d ms", res.PauseMS)
	// The child's loader idles (see above); stop it anyway before inspecting.
	cenv := child.Env()
	_ = e.deps.Process.Stop(ctx, child.svcs["loader"])
	q := func(port int, sql string) string {
		t.Helper()
		out, err := exec.Command("psql", "-qtA", "-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", "postgres", "-c", sql).CombinedOutput()
		if err != nil {
			t.Fatalf("psql %q: %v\n%s", sql, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	cport, pport := cenv.Ports["pg"], parent.Env().Ports["pg"]
	q(cport, "create extension if not exists amcheck")
	if out := q(cport, "select bt_index_check('t_pkey', true)"); out != "" {
		t.Errorf("amcheck: %s", out)
	}
	childCount, _ := strconv.Atoi(q(cport, "select count(*) from t"))
	childMax, _ := strconv.Atoi(q(cport, "select coalesce(max(id), 0) from t"))
	parentMax, _ := strconv.Atoi(q(pport, "select coalesce(max(id), 0) from t"))
	if childCount == 0 || childCount != childMax {
		t.Errorf("child has %d rows with max id %d; want a gap-free prefix", childCount, childMax)
	}
	if parentMax < childMax {
		t.Errorf("parent max id %d < child max id %d", parentMax, childMax)
	}
	_ = child.Stop(ctx)
}
