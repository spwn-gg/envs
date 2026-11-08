package doctor

import (
	"context"
	"errors"
	"fmt"
)

// fix implements Fix: fixes from a fresh scan, phase by phase, then a re-check.
func fix(ctx context.Context, opts Options, fo FixOptions) ([]Finding, Report, error) {
	first, err := scan(ctx, opts)
	if err != nil {
		return nil, Report{}, err
	}
	// A destructive fix is applied only to something the first check reported, so the caller can confirm exactly
	// what will be removed (FR-14).
	confirmed := map[string]bool{}
	for _, it := range first {
		if it.Destructive {
			confirmed[it.key()] = true
		}
	}
	fixed := []Finding{}
	var errs []error
	apply := func(items []item, ph phase) int {
		n := 0
		for _, it := range items {
			if it.phase != ph || it.fix == nil {
				continue
			}
			if it.Destructive && (!fo.Destructive || !confirmed[it.key()]) {
				continue
			}
			if it.engine && opts.Engine == nil {
				continue
			}
			if err := ctx.Err(); err != nil {
				errs = append(errs, err)
				return n
			}
			if err := it.fix(ctx); err != nil {
				errs = append(errs, fmt.Errorf("fixing %s %s: %w", it.Kind, target(it.Finding), err))
				continue
			}
			fixed = append(fixed, it.Finding)
			n++
		}
		return n
	}

	cur := first
	apply(cur, phaseThaw)
	if apply(cur, phaseRegistry) > 0 {
		// Moving a broken record aside can turn links and index entries to it into dangling ones; look again so
		// one --fix repairs them too.
		if cur, err = scan(ctx, opts); err != nil {
			return fixed, Report{}, errors.Join(append(errs, err)...)
		}
	}
	for ph := phaseLinks; ph < phaseNone; ph++ {
		apply(cur, ph)
	}
	after, err := Check(ctx, opts)
	if err != nil {
		errs = append(errs, err)
	}
	return fixed, after, errors.Join(errs...)
}

func target(f Finding) string {
	switch {
	case f.Path != "":
		return f.Path
	case f.Env != "":
		return "env " + f.Env
	}
	return f.Message
}
