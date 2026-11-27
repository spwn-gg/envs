package engine

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/config"
	"github.com/spwn-gg/envs/internal/registry"
)

// envFileWorld is a host-process world with two ports and an [env_file] that renders a template and overrides an
// automatic variable.
func envFileWorld(root string) *config.Spec {
	spec := testSpec(root)
	addPort(spec, "web", "web", config.ProtocolHTTP)
	addPort(spec, "", "pg", config.ProtocolTCP)
	spec.Ports[1].Env = "PGPORT"
	web := addService(spec, "web", "serve", map[string]string{"HELPER_PORTVAR": "WEB_PORT"})
	web.Healthcheck = healthcheck(config.Healthcheck{HTTP: "/"})
	spec.EnvFile.Environment = map[string]string{"API_URL": "http://127.0.0.1:{{ ports.web }}", "SPWN_WORKTREE": "overridden"}
	return spec
}

// TestEnvFileAtReady is PRD 016 FR-1, FR-3, FR-7, FR-9 and FR-10: up writes .spwn/env with the variables a host
// process gets, in order, with [env_file].environment overriding in place; status and AGENT.md name it; a shell
// can source it; down removes it.
func TestEnvFileAtReady(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := envFileWorld(root)
	ctx := context.Background()
	sess, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	env := sess.Env()
	path := filepath.Join(root, ".spwn", "env")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	web, pg := strconv.Itoa(env.Ports["web"]), strconv.Itoa(env.Ports["pg"])
	url := urls(spec, &env, e)["web"]
	if !strings.HasPrefix(url, "http://web."+env.Slug+".") {
		t.Fatalf("preview URL = %q", url)
	}
	want := "# spwn env " + env.ID + ": written by spwn up; do not edit\n" +
		"SPWN_ENV_ID=" + env.ID + "\nSPWN_ENV_SLUG=" + env.Slug + "\nSPWN_PARENT_ID=\nSPWN_WORKTREE=overridden\n" +
		"SPWN_PORT_WEB=" + web + "\nWEB_PORT=" + web + "\nSPWN_PORT_PG=" + pg + "\nPGPORT=" + pg + "\n" +
		"SPWN_URL_WEB=" + url + "\n" +
		"API_URL=http://127.0.0.1:" + web + "\n"
	if string(b) != want {
		t.Errorf("env file:\n%s\nwant:\n%s", b, want)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o644 {
		t.Errorf("mode = %o, want 644 without secrets", st.Mode().Perm())
	}
	if env.EnvFile != path || env.EnvFileFormat != "dotenv" {
		t.Errorf("record = %q %q, want %q dotenv", env.EnvFile, env.EnvFileFormat, path)
	}
	st, err := e.Status(ctx, env.ID, "", spec)
	if err != nil {
		t.Fatal(err)
	}
	if st.EnvFile == nil || st.EnvFile.Path != ".spwn/env" || st.EnvFile.Format != "dotenv" {
		t.Errorf("status env_file = %+v, want .spwn/env dotenv", st.EnvFile)
	}
	agent, _ := os.ReadFile(filepath.Join(root, ".spwn", "AGENT.md"))
	if !strings.Contains(string(agent), "are in `.spwn/env` (dotenv)") {
		t.Errorf("AGENT.md does not name the env file:\n%s", agent)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		cmd := exec.Command(sh, "-c", `. ./.spwn/env && printf %s "$WEB_PORT:$API_URL"`)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != web+":http://127.0.0.1:"+web {
			t.Errorf("sourcing the file: %v %q", err, out)
		}
	}

	if err := sess.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("the env file survived down")
	}
	if _, err := os.Stat(filepath.Join(root, ".spwn", ".gitignore")); err != nil {
		t.Error(".spwn/.gitignore is gone after down")
	}
}

// TestEnvFileJSONCustomPath is FR-2 and FR-5: a custom path inside the worktree and the JSON form.
func TestEnvFileJSONCustomPath(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := envFileWorld(root)
	spec.EnvFile.Path, spec.EnvFile.Format = "cfg/app.env.json", "json"
	ctx := context.Background()
	sess, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	defer func() {
		_ = sess.Stop(ctx)
		_ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
	}()
	env := sess.Env()
	b, err := os.ReadFile(filepath.Join(root, "cfg", "app.env.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	web := strconv.Itoa(env.Ports["web"])
	for k, want := range map[string]string{"_spwn": env.ID, "SPWN_ENV_SLUG": env.Slug, "WEB_PORT": web,
		"API_URL": "http://127.0.0.1:" + web, "SPWN_WORKTREE": "overridden", "SPWN_URL_WEB": urls(spec, &env, e)["web"]} {
		if m[k] != want {
			t.Errorf("%s = %q, want %q", k, m[k], want)
		}
	}
	st, _ := e.Status(ctx, env.ID, "", spec)
	if st.EnvFile == nil || st.EnvFile.Path != "cfg/app.env.json" || st.EnvFile.Format != "json" {
		t.Errorf("status env_file = %+v", st.EnvFile)
	}
	agent, _ := os.ReadFile(filepath.Join(root, ".spwn", "AGENT.md"))
	if !strings.Contains(string(agent), "`cfg/app.env.json` (json): read it from there") {
		t.Errorf("AGENT.md line:\n%s", agent)
	}
}

// TestEnvFileSecretsNeedGitignore is FR-4 and FR-8: with secrets listed, up fails before writing unless git
// ignores the path; once it does, the file holds the secret and is 0600. The default path is ignored already.
func TestEnvFileSecretsNeedGitignore(t *testing.T) {
	root := t.TempDir()
	gitRepo(t, root)
	e := newTestEngine(t, t.TempDir())
	spec := envFileWorld(root)
	addSecret(spec, "TOKEN", "MY_TOKEN")
	spec.EnvFile.Secrets = []string{"TOKEN"}
	spec.EnvFile.Path = ".env.local"
	ctx := context.Background()
	c := caller(root, "MY_TOKEN=s3cr3t-value")

	sess, err := e.Up(ctx, UpOptions{Caller: c, Spec: spec})
	if err == nil || !strings.Contains(err.Error(), "git does not ignore .env.local") {
		t.Fatalf("up without a gitignore entry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".env.local")); !os.IsNotExist(err) {
		t.Error("the file was written before the check failed")
	}
	if sess != nil {
		_ = sess.Stop(ctx)
	}

	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".env.local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess, err = e.Up(ctx, UpOptions{Caller: c, Spec: spec})
	if err != nil {
		t.Fatalf("up with the path ignored: %v", err)
	}
	defer func() {
		_ = sess.Stop(ctx)
		_ = e.Down(ctx, DownOptions{Caller: c, Worktree: root, Spec: spec})
	}()
	b, err := os.ReadFile(filepath.Join(root, ".env.local"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\nTOKEN=s3cr3t-value\n") {
		t.Errorf("listed secret missing:\n%s", b)
	}
	if st, _ := os.Stat(filepath.Join(root, ".env.local")); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600 with secrets", st.Mode().Perm())
	}

	// The default path sits under .spwn/, which spwn's own .gitignore covers.
	root2 := t.TempDir()
	gitRepo(t, root2)
	spec2 := envFileWorld(root2)
	addSecret(spec2, "TOKEN", "MY_TOKEN")
	spec2.EnvFile.Secrets = []string{"TOKEN"}
	sess2, err := e.Up(ctx, UpOptions{Caller: caller(root2, "MY_TOKEN=x"), Spec: spec2})
	if err != nil {
		t.Fatalf("up with secrets at the default path: %v", err)
	}
	defer func() {
		_ = sess2.Stop(ctx)
		_ = e.Down(ctx, DownOptions{Caller: caller(root2), Worktree: root2, Spec: spec2})
	}()
	if st, _ := os.Stat(filepath.Join(root2, ".spwn", "env")); st == nil || st.Mode().Perm() != 0o600 {
		t.Errorf("default path with secrets: %v", st)
	}
}

// TestEnvFileNeverClobbersUserFile is FR-6: a file spwn did not write makes up fail and stays intact; a marked file
// from an earlier env is replaced.
func TestEnvFileNeverClobbersUserFile(t *testing.T) {
	root := t.TempDir()
	e := newTestEngine(t, t.TempDir())
	spec := envFileWorld(root)
	ctx := context.Background()
	path := filepath.Join(root, ".spwn", "env")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("MINE=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err == nil || !strings.Contains(err.Error(), "not written by spwn") || !strings.Contains(err.Error(), path) {
		t.Fatalf("up over a user's file: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "MINE=1\n" {
		t.Errorf("user's file changed: %q", b)
	}
	if sess != nil {
		_ = sess.Stop(ctx)
	}

	if err := os.WriteFile(path, []byte("# spwn env OLD: written by spwn up; do not edit\nOLD=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess, err = e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatalf("up over a marked file: %v", err)
	}
	defer func() {
		_ = sess.Stop(ctx)
		_ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
	}()
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "SPWN_ENV_ID="+sess.Env().ID+"\n") || strings.Contains(string(b), "OLD=") {
		t.Errorf("marked file not replaced:\n%s", b)
	}
}

// TestEnvFileForks is FR-2 for forks: a clone-mode child writes its own file in its worktree with its ports, a
// shared-worktree child writes under .spwn/forks/<slug>/ and its down removes only that; the parent's file never
// changes.
func TestEnvFileForks(t *testing.T) {
	e := newTestEngine(t, t.TempDir())
	root := t.TempDir()
	spec := forkFixture(t, root)
	ctx := context.Background()
	parent, err := e.Up(ctx, UpOptions{Caller: caller(root), Spec: spec})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	defer func() {
		_ = parent.Stop(ctx)
		_ = e.Down(ctx, DownOptions{Caller: caller(root), Worktree: root, Spec: spec})
	}()
	penv := parent.Env()
	ppath := filepath.Join(root, ".spwn", "env")
	before, err := os.ReadFile(ppath)
	if err != nil {
		t.Fatal(err)
	}

	child, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: penv.ID}})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	cenv := child.Env()
	cpath := filepath.Join(cenv.Worktree, ".spwn", "env")
	cb, err := os.ReadFile(cpath)
	if err != nil {
		t.Fatal(err)
	}
	wantLines := []string{"SPWN_ENV_ID=" + cenv.ID, "SPWN_PARENT_ID=" + penv.ID, "SPWN_WORKTREE=" + cenv.Worktree}
	for n, p := range cenv.Ports {
		wantLines = append(wantLines, "SPWN_PORT_"+envName(n)+"="+strconv.Itoa(p))
	}
	for _, want := range wantLines {
		if !strings.Contains(string(cb), want+"\n") {
			t.Errorf("clone child's file lacks %q:\n%s", want, cb)
		}
	}
	if cenv.EnvFile != cpath {
		t.Errorf("child record %q, want %q", cenv.EnvFile, cpath)
	}
	if after, _ := os.ReadFile(ppath); string(after) != string(before) {
		t.Errorf("parent's file changed by the fork:\n%s", after)
	}
	_ = child.Stop(ctx)
	if err := e.Down(ctx, DownOptions{Caller: caller(root), ID: cenv.ID, Spec: spec}); err != nil {
		t.Fatal(err)
	}

	shared, _, err := e.Fork(ctx, ForkOptions{Caller: caller(root), Spec: spec, Parent: Target{ID: penv.ID}, Worktree: "shared"})
	if err != nil {
		t.Fatalf("shared fork: %v", err)
	}
	senv := shared.Env()
	spath := filepath.Join(root, ".spwn", "forks", senv.Slug, "env")
	sb, err := os.ReadFile(spath)
	if err != nil {
		t.Fatalf("shared child's file: %v", err)
	}
	if !strings.Contains(string(sb), "SPWN_ENV_ID="+senv.ID+"\n") {
		t.Errorf("shared child's file:\n%s", sb)
	}
	if st, _ := e.Status(ctx, senv.ID, "", spec); st.EnvFile == nil || st.EnvFile.Path != filepath.Join(".spwn", "forks", senv.Slug, "env") {
		t.Errorf("shared child status env_file = %+v", st.EnvFile)
	}
	if after, _ := os.ReadFile(ppath); string(after) != string(before) {
		t.Errorf("parent's file changed by the shared fork:\n%s", after)
	}
	_ = shared.Stop(ctx)
	if err := e.Down(ctx, DownOptions{Caller: caller(root), ID: senv.ID, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(spath); !os.IsNotExist(err) {
		t.Error("shared child's file survived its down")
	}
	if _, err := os.Stat(ppath); err != nil {
		t.Error("the shared child's down took the parent's file")
	}
}

// TestEnvFileParkedAndResumed: a parked env keeps its file (its ports are kept too), and the resume rewrites it
// at ready with the same content.
func TestEnvFileParkedAndResumed(t *testing.T) {
	w := newLockWorld(t)
	_, spec1 := w.worktree(1)
	_, spec2 := w.worktree(1)
	ctx := context.Background()
	s1 := w.up(spec1, &LockRequest{NoWait: true})
	e1 := s1.Env()
	path := filepath.Join(spec1.Root, ".spwn", "env")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("env file after up: %v", err)
	}
	s2 := w.up(spec2, &LockRequest{NoWait: true})
	e2 := s2.Env()

	// Park e1 by handing the slot to the waiting e2.
	go func() {
		_, _ = w.e.Lock(ctx, LockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}, Wait: true, Timeout: 20 * time.Second})
	}()
	waitFor(t, "env2 queued", func() bool { return w.lock().Position(e2.ID) == 1 })
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}}); err != nil {
		t.Fatal(err)
	}
	w.waitState(e2.ID, registry.StateRunning)
	w.assertParked(e1)
	if parked, err := os.ReadFile(path); err != nil || string(parked) != string(before) {
		t.Errorf("parked env's file: %v\n%s", err, parked)
	}

	// Resume e1: it queues, e2 unlocks, e1 comes back at ready and writes the file again.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if r, err := w.e.Lock(ctx, LockOptions{Caller: caller(spec1.Root), Target: Target{ID: e1.ID}, Wait: false}); err != nil || r.State != LockWaiting {
		t.Fatalf("lock while held: %+v %v", r, err)
	}
	if _, err := w.e.Unlock(ctx, UnlockOptions{Caller: caller(spec2.Root), Target: Target{ID: e2.ID}}); err != nil {
		t.Fatal(err)
	}
	w.waitState(e1.ID, registry.StateRunning)
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("env file after resume: %v", err)
	}
	if string(after) != string(before) {
		t.Errorf("resumed file differs:\n%s\nwas:\n%s", after, before)
	}
}
