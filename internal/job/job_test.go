package job

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/spwn-gg/envs/internal/api"
)

func collect(t *testing.T, tb *Table, id string) []api.JobEvent {
	t.Helper()
	ch, err := tb.Subscribe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []api.JobEvent
	for ev := range ch {
		out = append(out, ev)
	}
	return out
}

func TestJobStreamsAndResult(t *testing.T) {
	tb := NewTable()
	id, _ := tb.Start(context.Background(), "up", "e1", func(ctx context.Context, log func(string)) (any, error) {
		log("one")
		log("two")
		return map[string]string{"slug": "abcd"}, nil
	})
	evs := collect(t, tb, id)
	if len(evs) != 3 || evs[0].Message != "one" || evs[2].Kind != api.JobDone || string(evs[2].Result) != `{"slug":"abcd"}` {
		t.Fatalf("events = %+v", evs)
	}
	// A late subscriber replays everything.
	if again := collect(t, tb, id); len(again) != 3 {
		t.Errorf("replay = %+v", again)
	}
	if j, _ := tb.Get(id); j.State != StateDone {
		t.Errorf("state = %s", j.State)
	}
}

func TestJobsSerializePerEnv(t *testing.T) {
	tb := NewTable()
	var mu sync.Mutex
	var order []string
	running := map[string]int{}
	maxSame := 0
	run := func(env, name string) string {
		id, _ := tb.Start(context.Background(), name, env, func(ctx context.Context, log func(string)) (any, error) {
			mu.Lock()
			running[env]++
			if running[env] > maxSame {
				maxSame = running[env]
			}
			order = append(order, name+"+")
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
			mu.Lock()
			running[env]--
			order = append(order, name+"-")
			mu.Unlock()
			return nil, nil
		})
		return id
	}
	start := time.Now()
	ids := []string{run("e1", "a"), run("e1", "b"), run("e2", "c")}
	for _, id := range ids {
		_ = tb.Wait(context.Background(), id)
	}
	if maxSame != 1 {
		t.Errorf("two jobs on one env overlapped")
	}
	if el := time.Since(start); el > 140*time.Millisecond {
		t.Errorf("jobs on different envs did not overlap (%s)", el)
	}
}

func TestJobCancel(t *testing.T) {
	tb := NewTable()
	id, _ := tb.Start(context.Background(), "up", "e1", func(ctx context.Context, log func(string)) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	time.Sleep(10 * time.Millisecond)
	if err := tb.Cancel(id); err != nil {
		t.Fatal(err)
	}
	evs := collect(t, tb, id)
	last := evs[len(evs)-1]
	if last.Kind != api.JobFailed || last.Error == nil || last.Error.Code != "cancelled" {
		t.Errorf("last event = %+v", last)
	}
	// A queued job behind a cancelled one still runs.
	id2, _ := tb.Start(context.Background(), "down", "e1", func(ctx context.Context, log func(string)) (any, error) { return nil, nil })
	if err := tb.Wait(context.Background(), id2); err != nil {
		t.Fatal(err)
	}
	if j, _ := tb.Get(id2); j.State != StateDone {
		t.Errorf("follow-up job state = %s", j.State)
	}
	if _, err := tb.Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(nope) = %v", err)
	}
	if tb.Active() != 0 {
		t.Errorf("active = %d", tb.Active())
	}
}

func TestJobRetention(t *testing.T) {
	tb := NewTable()
	clock := time.Now()
	tb.now = func() time.Time { return clock }
	id, _ := tb.Start(context.Background(), "x", "", func(ctx context.Context, log func(string)) (any, error) { return nil, nil })
	_ = tb.Wait(context.Background(), id)
	clock = clock.Add(11 * time.Minute)
	_, _ = tb.Start(context.Background(), "y", "", func(ctx context.Context, log func(string)) (any, error) { return nil, nil })
	if _, err := tb.Get(id); !errors.Is(err, ErrNotFound) {
		t.Errorf("old job still retained")
	}
}
