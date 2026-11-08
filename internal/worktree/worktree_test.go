package worktree

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitEnv isolates git from the user's configuration.
func gitEnv() []string {
	env := append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=spwn test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=spwn test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	return env
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git{env: gitEnv()}.out(context.Background(), dir, args...)
	if err != nil {
		t.Fatalf("git %v in %s: %v", args, dir, err)
	}
	return out
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyTree is a plain recursive copy standing in for the data/fs backend's Clone.
func copyTree(_ context.Context, src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return errors.New("dst exists")
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		default:
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, in); err != nil {
				out.Close()
				return err
			}
			return out.Close()
		}
	})
}

// newRepo makes a repository with one commit and returns the main checkout's path.
func newRepo(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, root, "init", "-q", "-b", "main")
	write(t, filepath.Join(root, "tracked.txt"), "v1\n")
	write(t, filepath.Join(root, "staged.txt"), "v1\n")
	write(t, filepath.Join(root, ".gitignore"), "node_modules/\n")
	gitT(t, root, "add", ".")
	gitT(t, root, "commit", "-q", "-m", "initial")
	return root
}

// dirty adds every kind of working-tree state Clone must carry, plus spwn state it must prune.
func dirty(t *testing.T, wt string) {
	t.Helper()
	write(t, filepath.Join(wt, "untracked.txt"), "new\n")
	write(t, filepath.Join(wt, "node_modules", "x", "index.js"), "ignored\n")
	write(t, filepath.Join(wt, "staged.txt"), "v2 staged\n")
	gitT(t, wt, "add", "staged.txt")
	write(t, filepath.Join(wt, "tracked.txt"), "v2 unstaged\n")
	write(t, filepath.Join(wt, ".spwn", ".gitignore"), "*\n")
	write(t, filepath.Join(wt, ".spwn", "hooks", "create.deps.hash"), "abc\n")
	write(t, filepath.Join(wt, ".spwn", "logs", "x.log"), "log\n")
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestClone(t *testing.T) {
	requireGit(t)
	for _, tc := range []struct {
		name   string
		parent func(t *testing.T) string
	}{
		{"main checkout", newRepo},
		{"linked worktree", func(t *testing.T) string {
			main := newRepo(t)
			linked := filepath.Join(filepath.Dir(main), "linked")
			gitT(t, main, "worktree", "add", "-q", "-b", "feature", linked)
			return linked
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			parent := tc.parent(t)
			dirty(t, parent)
			parentStatus := gitT(t, parent, "status", "--porcelain")
			parentBranch := gitT(t, parent, "rev-parse", "--abbrev-ref", "HEAD")
			parentHead := gitT(t, parent, "rev-parse", "HEAD")

			dst := Sibling(parent, "k7mq")
			res, err := Clone(ctx, CloneRequest{
				Parent: parent, Dst: dst, Branch: "spwn/k7mq", CopyTree: copyTree,
				KeepState: []string{"hooks"}, Env: gitEnv(),
			})
			if err != nil {
				t.Fatalf("Clone: %v", err)
			}
			if res.Base != parentHead || res.Branch != "spwn/k7mq" || !samePath(res.Path, dst) {
				t.Errorf("result = %+v, want base %s", res, parentHead)
			}

			for _, f := range []string{"untracked.txt", "node_modules/x/index.js", "staged.txt", "tracked.txt", ".spwn/hooks/create.deps.hash", ".spwn/.gitignore"} {
				if !exists(filepath.Join(dst, f)) {
					t.Errorf("child is missing %s", f)
				}
			}
			if exists(filepath.Join(dst, ".spwn", "logs")) {
				t.Errorf("child kept .spwn/logs")
			}
			if b, _ := os.ReadFile(filepath.Join(dst, "tracked.txt")); string(b) != "v2 unstaged\n" {
				t.Errorf("child tracked.txt = %q", b)
			}
			if got := gitT(t, dst, "status", "--porcelain"); got != parentStatus {
				t.Errorf("child status:\n%s\nwant parent's:\n%s", got, parentStatus)
			}
			if got := gitT(t, dst, "diff", "--cached", "--name-only"); got != "staged.txt" {
				t.Errorf("child staged = %q, want staged.txt", got)
			}
			if got := gitT(t, dst, "rev-parse", "--abbrev-ref", "HEAD"); got != "spwn/k7mq" {
				t.Errorf("child branch = %q", got)
			}
			if got := gitT(t, dst, "rev-parse", "HEAD"); got != parentHead {
				t.Errorf("child HEAD = %s, want %s", got, parentHead)
			}
			if !strings.Contains(gitT(t, parent, "worktree", "list", "--porcelain"), "worktree "+canonical(dst)) {
				t.Errorf("parent's worktree list does not include %s", dst)
			}
			if got := gitT(t, parent, "status", "--porcelain"); got != parentStatus {
				t.Errorf("parent status changed:\n%s", got)
			}
			if got := gitT(t, parent, "rev-parse", "--abbrev-ref", "HEAD"); got != parentBranch {
				t.Errorf("parent branch changed to %s", got)
			}
			if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(dst), ".spwn-wt-*")); len(matches) > 0 {
				t.Errorf("temporary directories left behind: %v", matches)
			}
		})
	}
}

func TestCloneUndoesOnFailure(t *testing.T) {
	requireGit(t)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, parent string) CloneRequest
	}{
		{"copy fails midway", func(t *testing.T, parent string) CloneRequest {
			return CloneRequest{Branch: "spwn/fail", CopyTree: func(ctx context.Context, src, dst string) error {
				write(t, filepath.Join(dst, "partial.txt"), "x")
				return errors.New("disk full")
			}}
		}},
		{"branch exists", func(t *testing.T, parent string) CloneRequest {
			gitT(t, parent, "branch", "spwn/taken")
			return CloneRequest{Branch: "spwn/taken", CopyTree: copyTree}
		}},
		{"dst exists", func(t *testing.T, parent string) CloneRequest {
			return CloneRequest{Branch: "spwn/dst", CopyTree: copyTree}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			parent := newRepo(t)
			dirty(t, parent)
			req := tc.setup(t, parent)
			req.Parent, req.Env = parent, gitEnv()
			req.Dst = filepath.Join(filepath.Dir(parent), "child")
			if tc.name == "dst exists" {
				write(t, filepath.Join(req.Dst, "keep.txt"), "mine")
			}
			branchesBefore := gitT(t, parent, "branch", "--list")
			listBefore := gitT(t, parent, "worktree", "list", "--porcelain")

			if _, err := Clone(ctx, req); err == nil {
				t.Fatal("Clone succeeded, want failure")
			}
			if tc.name == "dst exists" {
				if b, _ := os.ReadFile(filepath.Join(req.Dst, "keep.txt")); string(b) != "mine" {
					t.Errorf("existing dst was touched")
				}
			} else if exists(req.Dst) {
				t.Errorf("dst %s left behind", req.Dst)
			}
			if got := gitT(t, parent, "branch", "--list"); got != branchesBefore {
				t.Errorf("branches changed:\n%s\nwant:\n%s", got, branchesBefore)
			}
			if got := gitT(t, parent, "worktree", "list", "--porcelain"); got != listBefore {
				t.Errorf("worktree registrations changed:\n%s", got)
			}
			if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(parent), ".spwn-wt-*")); len(matches) > 0 {
				t.Errorf("temporary directories left behind: %v", matches)
			}
		})
	}
}

func TestCloneRefusesEmptyRepo(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	gitT(t, root, "init", "-q")
	_, err := Clone(context.Background(), CloneRequest{
		Parent: root, Dst: root + "-x", Branch: "spwn/x", CopyTree: copyTree, Env: gitEnv(),
	})
	if err == nil || !strings.Contains(err.Error(), "no commits") {
		t.Fatalf("err = %v, want no commits", err)
	}
}

func TestRemove(t *testing.T) {
	requireGit(t)
	for _, tc := range []struct {
		name        string
		change      func(t *testing.T, child string)
		force       bool
		wantRemoved bool
		wantReason  string
	}{
		{"clean", nil, false, true, ""},
		{"ignored files do not block", func(t *testing.T, child string) {
			write(t, filepath.Join(child, "node_modules", "y", "a.js"), "x")
			write(t, filepath.Join(child, ".spwn", "logs", "a.log"), "x")
		}, false, true, ""},
		{"uncommitted change", func(t *testing.T, child string) {
			write(t, filepath.Join(child, "tracked.txt"), "edited\n")
		}, false, false, "uncommitted changes"},
		{"untracked file", func(t *testing.T, child string) {
			write(t, filepath.Join(child, "new.txt"), "x")
		}, false, false, "uncommitted changes"},
		{"new commit", func(t *testing.T, child string) {
			write(t, filepath.Join(child, "tracked.txt"), "committed\n")
			gitT(t, child, "commit", "-q", "-am", "work")
		}, false, false, "1 commits not on another branch"},
		{"force with uncommitted change", func(t *testing.T, child string) {
			write(t, filepath.Join(child, "tracked.txt"), "edited\n")
		}, true, true, ""},
		{"force with new commit", func(t *testing.T, child string) {
			write(t, filepath.Join(child, "tracked.txt"), "committed\n")
			gitT(t, child, "commit", "-q", "-am", "work")
		}, true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			parent := newRepo(t)
			write(t, filepath.Join(parent, ".spwn", ".gitignore"), "*\n")
			dst := Sibling(parent, "c")
			res, err := Clone(ctx, CloneRequest{Parent: parent, Dst: dst, Branch: "spwn/c", CopyTree: copyTree, Env: gitEnv()})
			if err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(t, dst)
			}
			got, err := Remove(ctx, dst, res.Branch, res.Base, tc.force, gitEnv())
			if err != nil {
				t.Fatalf("Remove: %v", err)
			}
			if got.Removed != tc.wantRemoved || got.Reason != tc.wantReason {
				t.Fatalf("Remove = %+v, want removed %v reason %q", got, tc.wantRemoved, tc.wantReason)
			}
			branchThere := strings.Contains(gitT(t, parent, "branch", "--list", "spwn/c"), "spwn/c")
			listed := strings.Contains(gitT(t, parent, "worktree", "list", "--porcelain"), canonical(dst))
			if tc.wantRemoved {
				if exists(dst) || branchThere || listed {
					t.Errorf("after removal: dir %v, branch %v, registered %v", exists(dst), branchThere, listed)
				}
			} else if !exists(dst) || !branchThere || !listed {
				t.Errorf("kept worktree incomplete: dir %v, branch %v, registered %v", exists(dst), branchThere, listed)
			}
		})
	}
}

func TestRemoveNotAWorktree(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	for name, path := range map[string]string{
		"missing":       filepath.Join(t.TempDir(), "nope"),
		"plain dir":     t.TempDir(),
		"subdirectory":  filepath.Join(newRepo(t), "sub"),
		"main checkout": newRepo(t),
	} {
		t.Run(name, func(t *testing.T) {
			if name == "subdirectory" {
				_ = os.MkdirAll(path, 0o755)
			}
			got, err := Remove(ctx, path, "", "", true, gitEnv())
			if err != nil {
				t.Fatalf("Remove: %v", err)
			}
			if got.Removed {
				t.Errorf("removed %s", path)
			}
			if name != "missing" && !exists(path) {
				t.Errorf("%s was deleted", path)
			}
		})
	}
}

func TestRemovePrunesStaleRegistration(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	parent := newRepo(t)
	dst := Sibling(parent, "s")
	if _, err := Clone(ctx, CloneRequest{Parent: parent, Dst: dst, Branch: "spwn/s", CopyTree: copyTree, Env: gitEnv()}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dst); err != nil {
		t.Fatal(err)
	}
	got, err := Remove(ctx, dst, "spwn/s", "", false, gitEnv())
	if err != nil || got.Removed {
		t.Fatalf("Remove = %+v, %v; want not removed, no error", got, err)
	}
}

func TestSibling(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "orders")
	if got := Sibling(parent, "k7mq"); got != parent+"-k7mq" {
		t.Errorf("Sibling = %s", got)
	}
	_ = os.MkdirAll(parent+"-k7mq", 0o755)
	if got := Sibling(parent, "k7mq"); got != parent+"-k7mq-2" {
		t.Errorf("Sibling with one taken = %s", got)
	}
	_ = os.MkdirAll(parent+"-k7mq-2", 0o755)
	if got := Sibling(parent+"/", "k7mq"); got != parent+"-k7mq-3" {
		t.Errorf("Sibling with two taken = %s", got)
	}
}
