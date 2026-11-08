package data

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func publish(t *testing.T, s Store, m Meta) {
	t.Helper()
	staging, err := s.Staging()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Publish(staging, m); err != nil {
		t.Fatal(err)
	}
}

func TestPrune(t *testing.T) {
	t0 := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		keep    int
		inUse   map[string]bool
		removed []string
	}{
		{"keeps newest", 1, nil, []string{"s@1", "s@2"}},
		{"keep covers all", 3, nil, nil},
		{"in-use survives beyond keep", 1, map[string]bool{"s@1": true}, []string{"s@2"}},
		{"newest never removed even if keep is 0", 0, nil, []string{"s@1", "s@2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Store{Root: t.TempDir(), Project: "p"}
			for i, id := range []string{"s@1", "s@2", "s@3"} {
				publish(t, s, Meta{ID: id, Kind: KindGolden, Name: "s", Created: t0.Add(time.Duration(i) * time.Minute)})
			}
			publish(t, s, Meta{ID: "other@1", Kind: KindGolden, Name: "other", Created: t0})
			removed, err := s.Prune("s", tc.keep, tc.inUse, os.RemoveAll)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(removed, tc.removed) {
				t.Errorf("removed %v, want %v", removed, tc.removed)
			}
			if _, err := s.Get("s@3"); err != nil {
				t.Errorf("newest removed: %v", err)
			}
			if _, err := s.Get("other@1"); err != nil {
				t.Errorf("another name's snapshot removed: %v", err)
			}
		})
	}
}

func TestStagingInvisibleUntilPublished(t *testing.T) {
	s := Store{Root: t.TempDir(), Project: "p"}
	staging, err := s.Staging()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(staging, "db"), 0o755); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.List(); len(all) != 0 {
		t.Fatalf("staging listed: %+v", all)
	}
	if _, err := s.Get("x@1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get missing = %v", err)
	}
	if err := s.Publish(staging, Meta{ID: "x@1", Kind: KindSave, Name: "x"}); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.List(); len(all) != 1 {
		t.Errorf("published snapshot not listed")
	}
	again, _ := s.Staging()
	_ = os.MkdirAll(again, 0o755)
	if err := s.Publish(again, Meta{ID: "x@1"}); err == nil {
		t.Errorf("publishing over an existing id succeeded")
	}
}

func TestNextSaveAndLock(t *testing.T) {
	s := Store{Root: t.TempDir(), Project: "p"}
	if id, _ := s.NextSave("save"); id != "save@1" {
		t.Fatalf("first = %s", id)
	}
	publish(t, s, Meta{ID: "save@1", Kind: KindSave, Name: "save"})
	publish(t, s, Meta{ID: "save@7", Kind: KindSave, Name: "save"})
	if id, _ := s.NextSave("save"); id != "save@8" {
		t.Errorf("next = %s, want save@8", id)
	}
	release, err := s.Lock(context.Background(), "save")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := s.Lock(ctx, "save"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("second lock = %v, want a timeout", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if r2, err := s.Lock(context.Background(), "save"); err != nil {
		t.Errorf("lock after release: %v", err)
	} else {
		r2()
	}
}
