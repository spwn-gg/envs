package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spwn-gg/envs/internal/registry"
)

// update re-reads env id under the registry lock, applies fn and writes it back. Several processes write one record
// (the foreground owner, a fork adding a child, a reset taking over), so no writer may overwrite fields it does not
// own with a stale copy.
func (e *Engine) update(ctx context.Context, id string, fn func(*registry.Env)) (*registry.Env, error) {
	release, err := e.deps.Store.Lock(ctx)
	if err != nil {
		return nil, fmt.Errorf("locking registry: %w", err)
	}
	defer release()
	env, err := e.deps.Store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	fn(env)
	env.UpdatedAt = e.deps.Clock.Now()
	if err := e.deps.Store.Put(ctx, env); err != nil {
		return nil, err
	}
	return env, nil
}

// lookup finds an env by id or slug, else by worktree's primary env; it returns ErrNoEnv when there is none.
func (e *Engine) lookup(ctx context.Context, id, worktree string) (*registry.Env, error) {
	if id == "" {
		var err error
		id, err = e.deps.Store.ByWorktree(ctx, worktree)
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, ErrNoEnv
		}
	}
	env, err := e.deps.Store.Get(ctx, id)
	if err == nil && env != nil {
		return env, nil
	}
	if err != nil && !errors.Is(err, registry.ErrNotFound) && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// Not an id: try it as a slug.
	all, lerr := e.deps.Store.List(ctx)
	if lerr != nil {
		return nil, lerr
	}
	for _, x := range all {
		if x.Slug == id {
			return x, nil
		}
	}
	return nil, ErrNoEnv
}

// cloneEnv deep-copies an env record so it can be read or written outside a lock.
func cloneEnv(env *registry.Env) *registry.Env {
	cp := *env
	cp.Ports = copyMap(env.Ports)
	cp.Services = copyMap(env.Services)
	cp.Data = copyMap(env.Data)
	cp.Bases = copyMap(env.Bases)
	cp.Children = append([]string(nil), env.Children...)
	cp.PendingHooks = append([]string(nil), env.PendingHooks...)
	if env.Owner != nil {
		o := *env.Owner
		cp.Owner = &o
	}
	return &cp
}

func copyMap[V any](m map[string]V) map[string]V {
	if m == nil {
		return nil
	}
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// stateDirOf is the env's state directory; records written before StateDir existed use <worktree>/.spwn.
func stateDirOf(env *registry.Env) string {
	if env.StateDir != "" {
		return env.StateDir
	}
	return filepath.Join(env.Worktree, stateDirName)
}

// descendants returns env's descendants, deepest first, so they can be brought down before their parents.
func (e *Engine) descendants(ctx context.Context, env *registry.Env) ([]*registry.Env, error) {
	var out []*registry.Env
	var walk func(*registry.Env) error
	walk = func(x *registry.Env) error {
		for _, cid := range x.Children {
			c, err := e.deps.Store.Get(ctx, cid)
			if err != nil {
				if errors.Is(err, registry.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
					continue
				}
				return err
			}
			if err := walk(c); err != nil {
				return err
			}
			out = append(out, c)
		}
		return nil
	}
	return out, walk(env)
}
