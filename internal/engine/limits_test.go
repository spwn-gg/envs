package engine

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/data/fs"
	"github.com/spwn-gg/envs/internal/registry"
)

func TestMaxEnvs(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	ctx := context.Background()
	type world struct {
		root string
		spec *config.Spec
		sess *Session
	}
	var ws []*world
	for range 3 {
		root := t.TempDir()
		spec := testSpec(root)
		spec.Limits.MaxEnvs = 2
		w := addService(spec, "w", "sleep", nil)
		w.Healthcheck = healthcheck(config.Healthcheck{Log: "sleeping"})
		ws = append(ws, &world{root: root, spec: spec})
	}
	for _, w := range ws[:2] {
		w.sess = mustUp(t, e, w.spec)
		t.Cleanup(func() { cleanupEnv(t, e, w.sess, w.spec) })
	}
	extra, err := e.Up(ctx, UpOptions{Caller: caller(ws[2].root), Spec: ws[2].spec})
	if err == nil {
		t.Cleanup(func() { cleanupEnv(t, e, extra, ws[2].spec) })
	}
	if !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "[limits].max_envs is 2") {
		t.Fatalf("third up: %v, want the max_envs limit", err)
	}
	if all, _ := e.deps.Store.List(ctx); len(all) != 2 {
		t.Errorf("%d records after a refused up, want 2 (nothing allocated)", len(all))
	}
	// A stopped env frees its slot; its data stays.
	if err := ws[1].sess.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	s3, err := e.Up(ctx, UpOptions{Caller: caller(ws[2].root), Spec: ws[2].spec})
	if err != nil {
		t.Fatalf("up after stopping one: %v", err)
	}
	t.Cleanup(func() { cleanupEnv(t, e, s3, ws[2].spec) })
	// Bringing the stopped env back up would make three live envs.
	if again, err := e.Up(ctx, UpOptions{Caller: caller(ws[1].root), Spec: ws[1].spec}); !errors.Is(err, ErrLimit) {
		if err == nil {
			t.Cleanup(func() { cleanupEnv(t, e, again, ws[1].spec) })
		}
		t.Errorf("re-up of the stopped env: %v, want the limit", err)
	}
}

func TestMaxForks(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := forkFixture(t, root)
	spec.Agent.MaxForks = 1
	ctx := context.Background()
	parent := mustUp(t, e, spec)
	penv := parent.Env()
	child, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: penv.ID}})
	if err != nil {
		t.Fatalf("first fork: %v", err)
	}
	_ = child
	_, _, err = e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: penv.ID}})
	if !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "[agent].max_forks is 1") {
		t.Fatalf("second fork: %v, want the max_forks limit", err)
	}
	if all, _ := e.deps.Store.List(ctx); len(all) != 2 {
		t.Errorf("%d records after a refused fork, want 2", len(all))
	}
	if err := e.Down(ctx, DownOptions{Caller: caller(root), ID: penv.ID, Spec: spec, RemoveWorktree: true}); err != nil {
		t.Fatal(err)
	}
}

func TestMaxForksCountsDescendants(t *testing.T) {
	spec := testSpec(t.TempDir())
	spec.Agent.MaxForks = 2
	mk := func(id, parent string, st registry.State) *registry.Env {
		return &registry.Env{ID: id, Slug: id, Parent: parent, State: st, Project: spec.Name}
	}
	root := mk("root", "", registry.StateRunning)
	a := mk("a", "root", registry.StateRunning)
	b := mk("b", "a", registry.StateRunning)
	gone := mk("gone", "root", registry.StateStopped)
	all := []*registry.Env{root, a, b, gone}
	// root has two live descendants (a, b); a fork of root, a or b would make a third under root.
	for _, p := range []*registry.Env{root, a, b} {
		err := checkMaxForks(spec, all, p)
		if !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "env root already has 2 live forks (a, b)") {
			t.Errorf("fork of %s: %v", p.ID, err)
		}
	}
	b.State = registry.StateFailed
	if err := checkMaxForks(spec, all, a); err != nil {
		t.Errorf("fork with one live descendant: %v", err)
	}
	spec.Agent.MaxForks = 0
	if err := checkMaxForks(spec, all, root); err == nil || !strings.Contains(err.Error(), "forks are disabled") {
		t.Errorf("max_forks = 0: %v", err)
	}
}

func TestLimitErrorCode(t *testing.T) {
	var coded interface{ Code() string }
	err := checkMaxEnvs(&config.Spec{Name: "p", Limits: config.Limits{MaxEnvs: 1}},
		[]*registry.Env{{ID: "x", Slug: "x", Project: "p", State: registry.StateRunning}}, "")
	if !errors.As(err, &coded) || coded.Code() != "limit" {
		t.Errorf("error %v has no limit code", err)
	}
}

func TestFullCopyWarnings(t *testing.T) {
	for _, tc := range []struct {
		name string
		copy bool
	}{{"copy backend warns", true}, {"clone backend is quiet", false}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEngine(t, t.TempDir())
			if tc.copy {
				e.deps.Detect = func(context.Context, string) (fs.Backend, error) { return fs.NewCopy(), nil }
			} else if runtime.GOOS != "darwin" {
				t.Skip("needs a copy-on-write temp dir (APFS)")
			}
			root := t.TempDir()
			spec := goldenFixture(t, root, filepath.Join(t.TempDir(), "steps"))
			var upLog, forkLog strings.Builder
			ctx := context.Background()
			s, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec, Log: &upLog})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = e.Down(ctx, DownOptions{Caller: caller(root), ID: s.Env().ID, Spec: spec, RemoveWorktree: true})
			})
			_, _, err = e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: s.Env().ID}, Worktree: "shared", Log: &forkLog})
			if err != nil {
				t.Fatal(err)
			}
			for what, log := range map[string]string{"up": upLog.String(), "fork": forkLog.String()} {
				warned := strings.Contains(log, "has no copy-on-write")
				if warned != tc.copy {
					t.Errorf("%s warned=%v, want %v:\n%s", what, warned, tc.copy, log)
				}
			}
			if tc.copy && !strings.Contains(forkLog.String(), "this fork copies") {
				t.Errorf("fork warning does not name the fork:\n%s", forkLog.String())
			}
		})
	}
}
