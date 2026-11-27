package container

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/drivers"
	"github.com/spwn-gg/envs/internal/drivers/drivertest"
)

func TestSplitCommand(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"postgres -c fsync=on", []string{"postgres", "-c", "fsync=on"}},
		{`sh -c 'echo "a b" && sleep 1'`, []string{"sh", "-c", `echo "a b" && sleep 1`}},
		{`redis-server --save "" --appendonly yes`, []string{"redis-server", "--save", "", "--appendonly", "yes"}},
		{`a\ b c`, []string{"a b", "c"}},
		{"", nil},
	} {
		got, err := SplitCommand(tc.in)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("SplitCommand(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	if _, err := SplitCommand(`echo 'oops`); err == nil {
		t.Errorf("unterminated quote accepted")
	}
}

func TestEnvFileRefusesNewlines(t *testing.T) {
	if _, err := EnvFile([]string{"A=1", "B=two\nlines"}); err == nil || !strings.Contains(err.Error(), "B") {
		t.Errorf("err = %v", err)
	}
}

func TestStartRunsWithoutValuesInArgv(t *testing.T) {
	f := drivertest.New()
	d := New(f)
	svc := drivers.Service{Name: "pg", EnvID: "E1", Container: &drivers.ContainerSpec{
		Name: "spwn-p-abcd-pg", Network: "spwn-abcd", Alias: "pg", Image: "postgres:17",
		Command: []string{"postgres", "-c", "fsync=on"},
		Publish: []drivers.PortPublish{{Host: 41001, Container: 5432}},
		Mounts:  []drivers.Mount{{Source: "/data/envs/E1/pgdata", Target: "/var/lib/postgresql/data"}},
		Env:     []string{"POSTGRES_PASSWORD=s3cret", "PGPORT=5432"},
		Labels:  map[string]string{LabelEnv: "E1", LabelService: "pg"},
	}}
	st, err := d.Start(context.Background(), svc)
	if err != nil || st.ContainerID == "" {
		t.Fatalf("Start = %+v, %v", st, err)
	}
	want := []string{
		"image inspect --format {{.Id}} postgres:17",
		"pull --quiet postgres:17",
		"network inspect --format {{.Id}} spwn-abcd",
		"network create --label spwn.env=E1 spwn-abcd",
		"rm --force spwn-p-abcd-pg",
		"run --detach --name spwn-p-abcd-pg --log-driver local --log-opt max-size=10m --log-opt max-file=3 --label spwn.env=E1 --label spwn.service=pg --network spwn-abcd --network-alias pg " +
			"--publish 127.0.0.1:41001:5432 --mount type=bind,source=/data/envs/E1/pgdata,target=/var/lib/postgresql/data " +
			"--env-file /dev/stdin postgres:17 postgres -c fsync=on",
	}
	if got := f.Commands(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, c := range f.CallLog() {
		if strings.Contains(strings.Join(c.Args, " "), "s3cret") {
			t.Errorf("a value reached argv: %v", c.Args)
		}
	}
	if run := f.CallLog()[len(f.CallLog())-1]; run.Stdin != "POSTGRES_PASSWORD=s3cret\nPGPORT=5432\n" {
		t.Errorf("env file = %q", run.Stdin)
	}
}

func TestExecWaitStopRemoveEnv(t *testing.T) {
	ctx := context.Background()
	f := drivertest.New()
	f.ExecExit = func(_ string, argv []string) int {
		if argv[len(argv)-1] == "fail" {
			return 3
		}
		return 0
	}
	d := New(f)
	svc := drivers.Service{Name: "db", EnvID: "E2", Container: &drivers.ContainerSpec{Name: "c-db", Image: "x", Network: "spwn-n",
		Labels: map[string]string{LabelEnv: "E2"}}}
	st, err := d.Start(ctx, svc)
	if err != nil {
		t.Fatal(err)
	}
	svc.Container.ID = st.ContainerID
	if code, err := d.Exec(ctx, svc, drivers.ExecRequest{Argv: []string{"sh", "-c", "ok"}, Env: []string{"A=1"}}); code != 0 || err != nil {
		t.Errorf("exec ok = %d, %v", code, err)
	}
	if code, err := d.Exec(ctx, svc, drivers.ExecRequest{Argv: []string{"sh", "-c", "fail"}}); code != 3 || err != nil {
		t.Errorf("exec fail = %d, %v", code, err)
	}
	if err := d.Pause(ctx, svc); err != nil {
		t.Fatal(err)
	}
	if running, paused, _ := d.State(ctx, nil, svc.Container.ID); !running || !paused {
		t.Errorf("state after pause = %v %v", running, paused)
	}
	_ = d.Resume(ctx, svc)
	waited := make(chan int, 1)
	go func() { code, _ := d.Wait(ctx, svc); waited <- code }()
	if err := d.Stop(ctx, svc); err != nil {
		t.Fatal(err)
	}
	<-waited
	if _, err := d.Start(ctx, svc); err != nil { // a leftover with the env's label
		t.Fatal(err)
	}
	if err := d.RemoveEnv(ctx, nil, "E2", "spwn-n"); err != nil {
		t.Fatal(err)
	}
	if r := f.Running(); len(r) != 0 {
		t.Errorf("containers left: %v", r)
	}
	if err := d.Available(ctx, nil); err != nil {
		t.Errorf("Available: %v", err)
	}
	f.Down = true
	if err := d.Available(ctx, nil); err == nil || !strings.Contains(err.Error(), "docker") {
		t.Errorf("Available with no engine = %v", err)
	}
}
