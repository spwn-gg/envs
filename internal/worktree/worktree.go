package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// CloneRequest describes a clone-mode worktree fork (PRD 005 FR-6).
type CloneRequest struct {
	// Parent is the worktree being forked: a linked worktree or the repository's main checkout.
	Parent string
	// Dst is the new worktree's path; it must not exist.
	Dst string
	// Branch is created at the parent's HEAD and checked out in Dst.
	Branch string
	// CopyTree copies a directory tree (the data/fs backend's Clone); dst must not exist.
	CopyTree func(ctx context.Context, src, dst string) error
	// KeepState lists paths under the parent's .spwn/ to keep in the copy (e.g. "hooks"); the rest of .spwn/ is
	// dropped. .spwn/.gitignore is always kept, so the state directory stays ignored in the copy.
	KeepState []string
	// Env is the environment git runs with; nil means os.Environ().
	Env []string
}

// CloneResult reports the new worktree.
type CloneResult struct {
	Path   string
	Branch string
	// Base is the commit the branch starts at (the parent's HEAD).
	Base string
}

// stateDirName is spwn's per-worktree state directory.
const stateDirName = ".spwn"

// Clone copies Parent's whole working tree (tracked, untracked and ignored files) to Dst with CopyTree and registers
// it as a linked worktree of the same repository on a new Branch at the parent's HEAD, with a copy of the parent's
// index, so `git status` in Dst matches the parent's. On failure nothing is left behind: no directory, no
// worktree registration, no branch.
func Clone(ctx context.Context, req CloneRequest) (res CloneResult, err error) {
	if req.Parent == "" || req.Dst == "" || req.Branch == "" {
		return CloneResult{}, errors.New("worktree clone: parent, dst and branch are required")
	}
	if req.CopyTree == nil {
		return CloneResult{}, errors.New("worktree clone: CopyTree is required")
	}
	g := git{env: req.Env}
	parent, err := filepath.Abs(req.Parent)
	if err != nil {
		return CloneResult{}, err
	}
	dst, err := filepath.Abs(req.Dst)
	if err != nil {
		return CloneResult{}, err
	}

	head, err := g.out(ctx, parent, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil || head == "" {
		return CloneResult{}, fmt.Errorf("worktree clone: parent %s has no commits", parent)
	}
	parentIndex, err := g.path(ctx, parent, "index")
	if err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: locating parent index: %w", err)
	}
	if _, err := os.Lstat(dst); err == nil {
		return CloneResult{}, fmt.Errorf("worktree clone: %s already exists", dst)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return CloneResult{}, fmt.Errorf("worktree clone: %w", err)
	}
	if _, err := g.out(ctx, parent, "check-ref-format", "--branch", req.Branch); err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: invalid branch name %q: %w", req.Branch, err)
	}
	if g.branchExists(ctx, parent, req.Branch) {
		return CloneResult{}, fmt.Errorf("worktree clone: branch %s already exists", req.Branch)
	}

	// Undo everything this call created if any later step fails.
	var registered, branched bool
	var tmpParent string
	defer func() {
		if err == nil {
			return
		}
		bg := context.WithoutCancel(ctx)
		if registered {
			_, _ = g.out(bg, parent, "worktree", "remove", "--force", "--force", dst)
		}
		_ = removeAll(dst)
		if tmpParent != "" {
			_ = removeAll(tmpParent)
		}
		_, _ = g.out(bg, parent, "worktree", "prune")
		if branched {
			_, _ = g.out(bg, parent, "branch", "-D", req.Branch)
		}
	}()

	// 1. Copy the whole tree, then drop the copied git metadata and spwn state that must not travel.
	if err = req.CopyTree(ctx, parent, dst); err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: copying %s: %w", parent, err)
	}
	if err = removeAll(filepath.Join(dst, ".git")); err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: removing copied .git: %w", err)
	}
	keep := append([]string{".gitignore"}, req.KeepState...)
	if err = pruneState(filepath.Join(dst, stateDirName), keep); err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: pruning %s: %w", stateDirName, err)
	}

	// 2. Register an empty linked worktree named like dst, then move its .git file into dst.
	tmpParent, err = os.MkdirTemp(filepath.Dir(dst), ".spwn-wt-")
	if err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: %w", err)
	}
	tmp := filepath.Join(tmpParent, filepath.Base(dst))
	if _, err = g.out(ctx, parent, "worktree", "add", "--no-checkout", "-b", req.Branch, tmp, head); err != nil {
		branched = g.branchExists(context.WithoutCancel(ctx), parent, req.Branch)
		return CloneResult{}, fmt.Errorf("worktree clone: registering worktree: %w", err)
	}
	registered, branched = true, true
	if err = os.Rename(filepath.Join(tmp, ".git"), filepath.Join(dst, ".git")); err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: moving .git: %w", err)
	}
	if err = removeAll(tmpParent); err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: %w", err)
	}
	tmpParent = ""
	if _, err = g.out(ctx, dst, "worktree", "repair"); err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: repairing worktree: %w", err)
	}

	// 3. Give the child the parent's index, so staged changes carry over and status matches.
	childIndex, err := g.path(ctx, dst, "index")
	if err != nil {
		return CloneResult{}, fmt.Errorf("worktree clone: locating child index: %w", err)
	}
	if err = copyFile(parentIndex, childIndex); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return CloneResult{}, fmt.Errorf("worktree clone: copying index: %w", err)
	}
	return CloneResult{Path: dst, Branch: req.Branch, Base: head}, nil
}

// Sibling returns "<parent>-<slug>", or with a numeric suffix ("-2", "-3", ...) if that path exists.
func Sibling(parent, slug string) string {
	parent = filepath.Clean(parent)
	base := parent + "-" + slug
	if _, err := os.Lstat(base); errors.Is(err, fs.ErrNotExist) {
		return base
	}
	for i := 2; ; i++ {
		p := base + "-" + strconv.Itoa(i)
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			return p
		}
	}
}

// RemoveResult says whether Remove removed the worktree, and why not.
type RemoveResult struct {
	Removed bool
	// Reason is set when Removed is false: "uncommitted changes" or "N commits not on another branch".
	Reason string
}

// Remove removes the linked worktree at path and deletes branch, but only when the worktree has no uncommitted
// changes (ignored files do not count) and branch has no commits beyond base; otherwise it leaves both and says
// why. force removes regardless. A path that is not a registered worktree is not an error. The repository's main
// checkout is never removed.
func Remove(ctx context.Context, path, branch, base string, force bool, env []string) (RemoveResult, error) {
	g := git{env: env}
	abs, err := filepath.Abs(path)
	if err != nil {
		return RemoveResult{}, err
	}
	if _, err := os.Stat(abs); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return RemoveResult{Reason: "not a worktree"}, nil
		}
		return RemoveResult{}, err
	}
	top, err := g.out(ctx, abs, "rev-parse", "--show-toplevel")
	if err != nil || !samePath(top, abs) {
		return RemoveResult{Reason: "not a worktree"}, nil
	}
	main, registered, err := g.lookupWorktree(ctx, abs)
	if err != nil {
		return RemoveResult{}, err
	}
	if !registered {
		_, _ = g.out(ctx, main, "worktree", "prune")
		return RemoveResult{Reason: "not a worktree"}, nil
	}
	if samePath(main, abs) {
		return RemoveResult{Reason: "main worktree"}, nil
	}

	hasBranch := branch != "" && g.branchExists(ctx, main, branch)
	if !force {
		status, err := g.out(ctx, abs, "status", "--porcelain", "--untracked-files=normal")
		if err != nil {
			return RemoveResult{}, fmt.Errorf("worktree remove: %w", err)
		}
		if status != "" {
			return RemoveResult{Reason: "uncommitted changes"}, nil
		}
		if hasBranch && base != "" {
			n, err := g.out(ctx, main, "rev-list", "--count", base+".."+"refs/heads/"+branch)
			if err != nil {
				return RemoveResult{}, fmt.Errorf("worktree remove: counting commits: %w", err)
			}
			if n != "0" {
				return RemoveResult{Reason: n + " commits not on another branch"}, nil
			}
		}
	}

	if _, err := g.out(ctx, main, "worktree", "remove", "--force", abs); err != nil {
		return RemoveResult{}, fmt.Errorf("worktree remove: %w", err)
	}
	if _, err := os.Lstat(abs); err == nil {
		if err := removeAll(abs); err != nil {
			return RemoveResult{}, fmt.Errorf("worktree remove: %w", err)
		}
	}
	if hasBranch {
		if _, err := g.out(ctx, main, "branch", "-D", branch); err != nil {
			return RemoveResult{}, fmt.Errorf("worktree remove: deleting branch: %w", err)
		}
	}
	return RemoveResult{Removed: true}, nil
}

// git runs git with a fixed environment.
type git struct {
	env []string
}

// out runs `git -C dir args...` and returns trimmed stdout; stderr is folded into the error.
func (g git) out(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if g.env != nil {
		cmd.Env = g.env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// path resolves `git rev-parse --git-path name` in dir to an absolute path.
func (g git) path(ctx context.Context, dir, name string) (string, error) {
	p, err := g.out(ctx, dir, "rev-parse", "--git-path", name)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p), nil
}

func (g git) branchExists(ctx context.Context, dir, branch string) bool {
	_, err := g.out(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// lookupWorktree returns the repository's main worktree and whether abs is a registered worktree of it.
func (g git) lookupWorktree(ctx context.Context, abs string) (main string, registered bool, err error) {
	list, err := g.out(ctx, abs, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false, fmt.Errorf("worktree remove: %w", err)
	}
	for _, line := range strings.Split(list, "\n") {
		wt, ok := strings.CutPrefix(line, "worktree ")
		if !ok {
			continue
		}
		if main == "" {
			main = wt
		}
		if samePath(wt, abs) {
			registered = true
		}
	}
	if main == "" {
		return "", false, errors.New("worktree remove: no worktrees listed")
	}
	return main, registered, nil
}

// pruneState removes everything under dir except the keep paths (relative to dir) and their ancestors.
func pruneState(dir string, keep []string) error {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	clean := make([]string, 0, len(keep))
	for _, k := range keep {
		k = filepath.Clean(filepath.FromSlash(k))
		if k != "." && k != "" && !strings.HasPrefix(k, "..") {
			clean = append(clean, k)
		}
	}
	return pruneDir(dir, "", clean)
}

func pruneDir(root, rel string, keep []string) error {
	entries, err := os.ReadDir(filepath.Join(root, rel))
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(rel, e.Name())
		kept, ancestor := false, false
		for _, k := range keep {
			if k == p {
				kept = true
			} else if strings.HasPrefix(k, p+string(filepath.Separator)) {
				ancestor = true
			}
		}
		switch {
		case kept:
		case ancestor && e.IsDir():
			if err := pruneDir(root, p, keep); err != nil {
				return err
			}
		default:
			if err := removeAll(filepath.Join(root, p)); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeAll is os.RemoveAll that also removes read-only directories.
func removeAll(path string) error {
	err := os.RemoveAll(path)
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, werr error) error {
		if werr == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// copyFile copies src over dst atomically, creating dst's directory.
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".index-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// samePath compares two paths after resolving symlinks (macOS /var is /private/var).
func samePath(a, b string) bool {
	return canonical(a) == canonical(b)
}

func canonical(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}
