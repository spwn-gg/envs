package registry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func sampleEnv(id, worktree string, created time.Time) *Env {
	return &Env{
		ID: id, Slug: "k7mq", Project: "orders", Worktree: worktree, State: StateRunning,
		PortBase: 41230, PortCount: 10, Ports: map[string]int{"api": 41230},
		Services: map[string]ServiceRecord{
			"api": {PID: 123, PGID: 123, StartTime: created.UTC(), State: "running", Restarts: 1, Ready: true},
		},
		Owner:     &Process{PID: 99, StartTime: created.UTC()},
		CreatedAt: created.UTC(), UpdatedAt: created.UTC(),
	}
}

func TestPutGetRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := Open(t.TempDir())
	want := sampleEnv(NewID(time.Now()), "/w/a", time.Now().Truncate(time.Second))
	if err := s.Put(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, want.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip mismatch:\ngot  %+v\nwant %+v", got, want)
	}
}

func TestPutIsAtomicAndLeavesNoTempFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := Open(dir)
	e := sampleEnv(NewID(time.Now()), "/w/a", time.Now())
	for i := range 20 {
		setRestarts(e, i)
		if err := s.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, "envs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != e.ID+".json" {
		var names []string
		for _, de := range entries {
			names = append(names, de.Name())
		}
		t.Fatalf("envs dir holds %v, want only %s.json", names, e.ID)
	}
	fi, _ := os.Stat(filepath.Join(dir, "envs", e.ID+".json"))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("record mode %v, want 0600", fi.Mode().Perm())
	}
}

// setRestarts changes the record so successive writes differ.
func setRestarts(e *Env, n int) {
	r := e.Services["api"]
	r.Restarts = n
	e.Services["api"] = r
}

func TestConcurrentReadersSeeWholeRecords(t *testing.T) {
	ctx := context.Background()
	s := Open(t.TempDir())
	e := sampleEnv(NewID(time.Now()), "/w/a", time.Now())
	e.Failure = strings.Repeat("x", 64<<10) // large enough that a torn write would be visible
	if err := s.Put(ctx, e); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			c := *e
			c.UpdatedAt = time.Now()
			if err := s.Put(ctx, &c); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for range 200 {
		got, err := s.Get(ctx, e.ID)
		if err != nil {
			t.Fatalf("reader saw a broken record: %v", err)
		}
		if len(got.Failure) != len(e.Failure) {
			t.Fatalf("reader saw a torn record")
		}
	}
	close(stop)
	wg.Wait()
}

func TestGetMissing(t *testing.T) {
	s := Open(t.TempDir())
	_, err := s.Get(context.Background(), "01ARZ3NDEKTSV4RRFFQ69G5FAV")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestInvalidIDs(t *testing.T) {
	s := Open(t.TempDir())
	ctx := context.Background()
	for _, id := range []string{"", "../escape", "a/b", "x.y"} {
		t.Run(id, func(t *testing.T) {
			if _, err := s.Get(ctx, id); err == nil || errors.Is(err, ErrNotFound) {
				t.Fatalf("Get(%q) = %v, want invalid id", id, err)
			}
			if err := s.Put(ctx, &Env{ID: id}); err == nil {
				t.Fatalf("Put(%q) succeeded", id)
			}
		})
	}
}

func TestList(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := Open(dir)
	if got, err := s.List(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty store List = %v, %v", got, err)
	}
	base := time.Now()
	var ids []string
	for i := range 3 {
		created := base.Add(time.Duration(2-i) * time.Minute) // written newest first
		e := sampleEnv(NewID(created), "/w/"+string(rune('a'+i)), created)
		ids = append(ids, e.ID)
		if err := s.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	// Stray files are ignored.
	os.WriteFile(filepath.Join(dir, "envs", ".x.json.tmp-1"), []byte("{"), 0o600)
	os.WriteFile(filepath.Join(dir, "envs", "notes.txt"), []byte("hi"), 0o600)
	got, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("List returned %d records", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].CreatedAt.After(got[i].CreatedAt) {
			t.Fatal("List not sorted oldest first")
		}
	}
	sort.Strings(ids)
	if got[0].ID != ids[0] {
		t.Fatalf("oldest record is %s, want %s (ULIDs sort by time)", got[0].ID, ids[0])
	}
}

func TestWorktreeIndex(t *testing.T) {
	ctx := context.Background()
	s := Open(t.TempDir())
	wt := t.TempDir()
	e := sampleEnv(NewID(time.Now()), wt, time.Now())

	t.Run("absent", func(t *testing.T) {
		if id, err := s.ByWorktree(ctx, wt); id != "" || err != nil {
			t.Fatalf("ByWorktree = %q, %v", id, err)
		}
	})
	t.Run("index pointing at missing record is absent", func(t *testing.T) {
		if err := s.Index(ctx, wt, e.ID); err != nil {
			t.Fatal(err)
		}
		if id, err := s.ByWorktree(ctx, wt); id != "" || err != nil {
			t.Fatalf("ByWorktree = %q, %v", id, err)
		}
	})
	t.Run("present", func(t *testing.T) {
		if err := s.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
		if id, err := s.ByWorktree(ctx, wt); id != e.ID || err != nil {
			t.Fatalf("ByWorktree = %q, %v", id, err)
		}
	})
	t.Run("equivalent spellings of the path", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(wt, link); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{wt + "/", wt + "/./", link} {
			if id, err := s.ByWorktree(ctx, p); id != e.ID || err != nil {
				t.Fatalf("ByWorktree(%q) = %q, %v", p, id, err)
			}
		}
	})
	t.Run("unindex", func(t *testing.T) {
		if err := s.Unindex(ctx, wt); err != nil {
			t.Fatal(err)
		}
		if err := s.Unindex(ctx, wt); err != nil {
			t.Fatalf("second Unindex: %v", err)
		}
		if id, _ := s.ByWorktree(ctx, wt); id != "" {
			t.Fatalf("ByWorktree after Unindex = %q", id)
		}
	})
}

func TestDelete(t *testing.T) {
	ctx := context.Background()
	s := Open(t.TempDir())
	wt := t.TempDir()
	old := sampleEnv(NewID(time.Now()), wt, time.Now())
	next := sampleEnv(NewID(time.Now().Add(time.Second)), wt, time.Now())
	for _, e := range []*Env{old, next} {
		if err := s.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Index(ctx, wt, next.ID); err != nil {
		t.Fatal(err)
	}

	t.Run("deleting a non-primary env keeps the index", func(t *testing.T) {
		if err := s.Delete(ctx, old.ID); err != nil {
			t.Fatal(err)
		}
		if id, _ := s.ByWorktree(ctx, wt); id != next.ID {
			t.Fatalf("index lost: %q", id)
		}
	})
	t.Run("deleting the primary env removes the index", func(t *testing.T) {
		if err := s.Delete(ctx, next.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, next.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("record survived: %v", err)
		}
		if _, err := os.Stat(s.indexPath(wt)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("index entry survived: %v", err)
		}
	})
	t.Run("deleting a missing env is not an error", func(t *testing.T) {
		if err := s.Delete(ctx, next.ID); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLockSerializes(t *testing.T) {
	s := Open(t.TempDir())
	ctx := context.Background()
	var inside, maxInside atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := s.Lock(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			n := inside.Add(1)
			for {
				m := maxInside.Load()
				if n <= m || maxInside.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
			inside.Add(-1)
			if err := release(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if maxInside.Load() != 1 {
		t.Fatalf("%d holders at once, want 1", maxInside.Load())
	}
}

func TestLockHonoursContext(t *testing.T) {
	s := Open(t.TempDir())
	release, err := s.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.Lock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second Lock = %v, want deadline exceeded", err)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatal("second Lock returned before the deadline")
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatalf("double release: %v", err)
	}
	r2, err := s.Lock(context.Background())
	if err != nil {
		t.Fatalf("Lock after release: %v", err)
	}
	r2()
}

func TestNewID(t *testing.T) {
	t.Run("format", func(t *testing.T) {
		id := NewID(time.Now())
		if len(id) != 26 {
			t.Fatalf("len %d", len(id))
		}
		for _, c := range id {
			if !strings.ContainsRune(crockford, c) {
				t.Fatalf("%q has non-Crockford %q", id, c)
			}
		}
		if id[0] > '7' {
			t.Fatalf("first character %q exceeds 3 bits", id[0])
		}
	})
	t.Run("known timestamp", func(t *testing.T) {
		// The ULID spec's example time 1469918176385 ms encodes as 01ARYZ6S41.
		id := NewID(time.UnixMilli(1469918176385))
		if !strings.HasPrefix(id, "01ARYZ6S41") {
			t.Fatalf("timestamp prefix %q", id[:10])
		}
	})
	t.Run("sorts by time and is unique", func(t *testing.T) {
		seen := map[string]bool{}
		prev := ""
		for i := range 100 {
			id := NewID(time.UnixMilli(int64(1_700_000_000_000 + i)))
			if seen[id] {
				t.Fatalf("duplicate %s", id)
			}
			seen[id] = true
			if id <= prev {
				t.Fatalf("%s does not sort after %s", id, prev)
			}
			prev = id
		}
	})
}

func TestNewSlug(t *testing.T) {
	s := NewSlug(nil)
	if len(s) != 4 {
		t.Fatalf("slug %q", s)
	}
	for _, c := range s {
		if !strings.ContainsRune(slugAlphabet, c) {
			t.Fatalf("slug %q has %q", s, c)
		}
	}
	calls := 0
	got := NewSlug(func(c string) bool {
		calls++
		return calls < 5
	})
	if calls != 5 || len(got) != 4 {
		t.Fatalf("NewSlug retried %d times, want 5", calls)
	}
}

func TestScanReportsBrokenRecords(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := Open(dir)
	now := time.Now()
	for _, e := range []*Env{sampleEnv("B", "/w/b", now.Add(time.Second)), sampleEnv("A", "/w/a", now)} {
		if err := s.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	envs := filepath.Join(dir, "envs")
	for name, content := range map[string]string{
		"BAD.json":         "{not json",
		"WRONG.json":       `{"id":"OTHER"}`,
		"a.b.json":         "{}",
		"OLD.json.corrupt": "{",  // not a record file
		".tmp.json":        "{}", // hidden: a torn temp file
	} {
		if err := os.WriteFile(filepath.Join(envs, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, broken, err := s.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "A" || got[1].ID != "B" {
		t.Fatalf("Scan envs = %v, want A, B", got)
	}
	want := []string{filepath.Join(envs, "BAD.json"), filepath.Join(envs, "WRONG.json"), filepath.Join(envs, "a.b.json")}
	if !reflect.DeepEqual(broken, want) {
		t.Fatalf("Scan broken = %v, want %v", broken, want)
	}
	if _, err := s.List(ctx); err == nil {
		t.Fatal("List succeeded with a broken record")
	}

	t.Run("missing dir", func(t *testing.T) {
		envs, broken, err := Open(filepath.Join(t.TempDir(), "none")).Scan(ctx)
		if err != nil || envs != nil || broken != nil {
			t.Fatalf("Scan = %v, %v, %v", envs, broken, err)
		}
	})
}

func TestIndexEntries(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := Open(dir)
	if got, err := s.IndexEntries(ctx); err != nil || got != nil {
		t.Fatalf("IndexEntries on empty state = %v, %v", got, err)
	}
	if err := s.Put(ctx, sampleEnv("A", "/w/a", time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := s.Index(ctx, "/w/a", "A"); err != nil {
		t.Fatal(err)
	}
	if err := s.Index(ctx, "/w/gone", "GONE"); err != nil {
		t.Fatal(err)
	}
	// A worktree placed in the same directory is not an entry.
	if err := os.MkdirAll(filepath.Join(dir, "worktrees", "orders-k7mq"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "worktrees", "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.IndexEntries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, e := range got {
		keys[e.ID] = e.Key
		if e.File != filepath.Join(dir, "worktrees", e.Key) {
			t.Errorf("entry %s file %s", e.Key, e.File)
		}
	}
	if len(got) != 2 || keys["A"] == "" || keys["GONE"] == "" {
		t.Fatalf("IndexEntries = %+v, want entries for A and GONE", got)
	}
	if !sort.SliceIsSorted(got, func(i, j int) bool { return got[i].Key < got[j].Key }) {
		t.Fatalf("IndexEntries not sorted: %+v", got)
	}

	for range 2 { // idempotent
		if err := s.UnindexKey(ctx, keys["GONE"]); err != nil {
			t.Fatal(err)
		}
	}
	got, err = s.IndexEntries(ctx)
	if err != nil || len(got) != 1 || got[0].ID != "A" {
		t.Fatalf("after UnindexKey: %+v, %v", got, err)
	}
	if id, _ := s.ByWorktree(ctx, "/w/a"); id != "A" {
		t.Fatalf("ByWorktree(/w/a) = %q after removing another entry", id)
	}
	for _, bad := range []string{"", "orders-k7mq", "../lock", strings.Repeat("A", 64)} {
		if err := s.UnindexKey(ctx, bad); err == nil {
			t.Errorf("UnindexKey(%q) succeeded", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "worktrees", "orders-k7mq")); err != nil {
		t.Fatalf("worktree directory touched: %v", err)
	}
}

func TestLockRoundTripAndRemoval(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := Open(dir)
	empty, err := s.GetLock(ctx, "orders")
	if err != nil || empty.Project != "orders" || !empty.Empty() {
		t.Fatalf("missing lock = %+v, %v", empty, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	want := &Lock{Project: "orders", Active: 1,
		Holders: []LockHolder{{EnvID: "A", Slug: "aaaa", Since: now, LastActive: now, LeaseExpires: now.Add(time.Minute),
			LockIdle: time.Minute, Sessions: []LockSession{{ID: "s1", PID: 7, StartTime: now}}}},
		Queue: []LockWaiter{{EnvID: "B", Slug: "bbbb", RequestedAt: now}, {EnvID: "C", Slug: "cccc", RequestedAt: now, Failed: true}},
		Lost:  []LockLoss{{EnvID: "D", Reason: "lease expired", By: "aaaa", At: now}}, UpdatedAt: now}
	if err := s.PutLock(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetLock(ctx, "orders")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip:\ngot  %+v\nwant %+v (%v)", got, want, err)
	}
	if got.Holder("A") == nil || got.Holder("B") != nil || got.Position("B") != 1 || got.Position("C") != 2 ||
		got.Position("A") != 0 || got.Loss("D") == nil || got.Loss("A") != nil {
		t.Errorf("accessors wrong on %+v", got)
	}
	cp := got.Clone()
	cp.Holders[0].Sessions[0].ID = "changed"
	cp.Queue[0].Slug = "changed"
	if got.Holders[0].Sessions[0].ID != "s1" || got.Queue[0].Slug != "bbbb" {
		t.Error("Clone shares memory with the original")
	}
	other := &Lock{Project: "billing", Queue: []LockWaiter{{EnvID: "Z"}}}
	if err := s.PutLock(ctx, other); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListLocks(ctx)
	if err != nil || len(all) != 2 || all[0].Project != "billing" || all[1].Project != "orders" {
		t.Fatalf("ListLocks = %+v, %v", all, err)
	}
	// An empty lock removes its file, leaving no temp files behind.
	if err := s.PutLock(ctx, &Lock{Project: "orders"}); err != nil {
		t.Fatal(err)
	}
	des, _ := os.ReadDir(filepath.Join(dir, "locks"))
	if len(des) != 1 {
		t.Errorf("locks dir after removal holds %d files", len(des))
	}
	if err := s.PutLock(ctx, &Lock{}); err == nil {
		t.Error("a lock without a project was written")
	}
}

func TestParked(t *testing.T) {
	e := &Env{State: StateStopped, StoppedReason: StoppedLock}
	if !e.Parked() {
		t.Error("stopped by the lock is parked")
	}
	e.StoppedReason = ""
	if e.Parked() {
		t.Error("a plain stopped env is not parked")
	}
	e.State, e.StoppedReason = StateRunning, StoppedLock
	if e.Parked() {
		t.Error("a running env is not parked")
	}
}
