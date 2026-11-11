package mcp

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/spwn-gg/envs/internal/api"
	"github.com/spwn-gg/envs/internal/config"
)

func TestToolsHideLockWhileOff(t *testing.T) {
	all := []string{"env_status", "env_logs", "env_exec", "env_reset", "env_snapshot", "env_fork", "env_lock", "env_unlock"}
	spec := &config.Spec{Agent: config.Agent{Tools: all}}
	if got := Tools(spec, false); slicesHas(got, ToolEnvLock) || slicesHas(got, ToolEnvUnlock) || len(got) != 6 {
		t.Errorf("active = 0: %v", got)
	}
	spec.Limits.Active = 1
	if got := Tools(spec, false); !reflect.DeepEqual(got, all) {
		t.Errorf("active = 1: %v", got)
	}
	if got := Tools(spec, true); got[len(got)-1] != ToolEnvDestroy {
		t.Errorf("destroy enabled: %v", got)
	}
}

func slicesHas(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

type fakeDaemon struct {
	reqs  []api.Request
	reply api.JobEvent
}

func (f *fakeDaemon) Run(ctx context.Context, req api.Request, onEvent func(api.JobEvent)) (api.JobEvent, error) {
	f.reqs = append(f.reqs, req)
	return f.reply, nil
}

func TestLockToolsAskAsTheSession(t *testing.T) {
	f := &fakeDaemon{reply: api.JobEvent{Kind: api.JobDone, Result: json.RawMessage(`{"state":"waiting","holder":"api1","position":2}`)}}
	sess := api.Session{ID: "s1", PID: 42}
	no := false
	out, err := envLock(context.Background(), f, "ENV", sess, LockInput{Wait: &no, Timeout: "5m"})
	if err != nil || out.State != "waiting" || out.Holder != "api1" || out.Position != 2 {
		t.Fatalf("env_lock = %+v %v", out, err)
	}
	var a api.LockArgs
	if err := json.Unmarshal(f.reqs[0].Args, &a); err != nil {
		t.Fatal(err)
	}
	if f.reqs[0].Verb != api.VerbLock || a.ID != "ENV" || !a.NoWait || a.Timeout != "5m" || a.Session == nil || a.Session.ID != "s1" {
		t.Errorf("lock request = %+v %+v", f.reqs[0], a)
	}
	// wait defaults to true.
	if _, err := envLock(context.Background(), f, "ENV", sess, LockInput{}); err != nil {
		t.Fatal(err)
	}
	a = api.LockArgs{}
	_ = json.Unmarshal(f.reqs[1].Args, &a)
	if a.NoWait {
		t.Errorf("wait did not default to true")
	}

	// env_unlock always parks (no keep-running).
	f.reply = api.JobEvent{Kind: api.JobDone, Result: json.RawMessage(`{"state":"parked","next":"web2"}`)}
	u, err := envUnlock(context.Background(), f, "ENV")
	if err != nil || u.State != "parked" || u.Next == nil || *u.Next != "web2" {
		t.Fatalf("env_unlock = %+v %v", u, err)
	}
	var ua api.UnlockArgs
	_ = json.Unmarshal(f.reqs[2].Args, &ua)
	if ua.KeepRunning || ua.Force || ua.ID != "ENV" {
		t.Errorf("unlock args = %+v", ua)
	}

	// The FR-6 error reaches the agent with its code and the new holder.
	f.reply = api.JobEvent{Kind: api.JobFailed, Error: &api.Error{Code: api.CodeLockLost, Message: "env a lost its lock; web2 holds it now; call env_lock"}}
	if _, err := envLock(context.Background(), f, "ENV", sess, LockInput{}); err == nil || !strings.Contains(err.Error(), "lock_lost") ||
		!strings.Contains(err.Error(), "web2") {
		t.Errorf("lost lock error = %v", err)
	}
}
