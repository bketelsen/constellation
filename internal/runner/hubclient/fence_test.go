package hubclient_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// fence is a client with a 5 s heartbeat and a Hub that answers a ping only
// while the test reads. The Hub's lease time is 15 s.
type fence struct {
	t     *testing.T
	hub   *fakeHub
	clock *clock.Fake
	calls executor
	p     *peer
}

func newFence(t *testing.T) *fence {
	f := &fence{t: t, hub: newFakeHub(t), clock: clock.NewFake(epoch)}
	calls, ended, stop := client(t, hubclient.Config{URL: f.hub.url, Token: "t", Hello: hello(string(newID()), 2), Clock: f.clock})
	f.calls = calls
	t.Cleanup(func() {
		stop()
		if err := get(t, ended, "end of Run"); err != nil {
			t.Error(err)
		}
	})
	f.p = f.hub.welcome()
	expect[runner.Heartbeat](f.p)
	return f
}

// take offers a task with so much of its lease left and returns its run.
func (f *fence) take(left time.Duration) call {
	f.t.Helper()
	f.p.send(runner.LeaseOffer{TaskID: newID(), LeaseID: newID(), Attempt: 1, LeaseTtlMs: int(left.Milliseconds()), Spec: spec()})
	run := get(f.t, f.calls, "call")
	f.t.Cleanup(func() { run.end(hubclient.Result{}, context.Canceled) })
	return run
}

// answer reads until the client has seen the answer to its heartbeat: it sends
// the event only after that.
func (f *fence) answer(run call) {
	f.t.Helper()
	if err := run.emit(delta("x")); err != nil {
		f.t.Fatal(err)
	}
	expect[runner.TaskEvent](f.p)
}

// endsAt checks that the task is stopped at this time and not before.
func (f *fence) endsAt(run call, at time.Duration) {
	f.t.Helper()
	f.clock.Advance(epoch.Add(at - time.Nanosecond).Sub(f.clock.Now()))
	if run.ctx.Err() != nil || !run.task.Held() {
		f.t.Errorf("the task was stopped before %s", at)
	}
	f.clock.Advance(time.Nanosecond)
	if run.task.Held() {
		f.t.Errorf("the lease is held after %s", at)
	}
	get(f.t, run.ctx.Done(), "end of the task at "+at.String())
	if cause := context.Cause(run.ctx); !errors.Is(cause, hubclient.ErrLeaseLost) {
		f.t.Errorf("cause is %v, want ErrLeaseLost", cause)
	}
}

// The Hub gives a task to another runner 15 s after the last heartbeat that
// listed it arrived. The runner stops the task one heartbeat before that.
func TestTaskStopsOneHeartbeatBeforeTheLeaseEnds(t *testing.T) {
	t.Run("without an answered heartbeat", func(t *testing.T) {
		f := newFence(t)
		f.clock.Advance(4 * time.Second) // the Hub may have made the offer 4 s ago
		run := f.take(15 * time.Second)
		expect[runner.LeaseAccept](f.p)
		f.clock.Advance(time.Second)
		f.endsAt(run, 10*time.Second) // the heartbeat at 5 s had no answer
	})
	t.Run("after an answered heartbeat", func(t *testing.T) {
		f := newFence(t)
		run := f.take(15 * time.Second)
		expect[runner.LeaseAccept](f.p)
		f.clock.Advance(5 * time.Second)
		expect[runner.Heartbeat](f.p)
		f.answer(run)
		f.endsAt(run, 15*time.Second)
	})
	t.Run("offered after the heartbeat that was answered", func(t *testing.T) {
		f := newFence(t)
		f.take(15 * time.Second)
		expect[runner.LeaseAccept](f.p)
		f.clock.Advance(5 * time.Second)
		if beat := expect[runner.Heartbeat](f.p); len(beat.Leases) != 1 {
			t.Fatalf("heartbeat %+v", beat)
		}
		late := f.take(15 * time.Second)
		expect[runner.LeaseAccept](f.p) // after the answer
		f.endsAt(late, 10*time.Second)
	})
	t.Run("offered again after a lost connection", func(t *testing.T) {
		f := newFence(t)
		run := f.take(6 * time.Second)
		expect[runner.LeaseAccept](f.p)
		f.endsAt(run, time.Second)
	})
	t.Run("offered with less than the margin left", func(t *testing.T) {
		f := newFence(t)
		f.p.send(runner.LeaseOffer{TaskID: newID(), LeaseID: newID(), Attempt: 1, LeaseTtlMs: 5000, Spec: spec()})
		if got := expect[runner.LeaseReject](f.p); got.Reason != "too little of the lease is left" {
			t.Errorf("rejected with %q", got.Reason)
		}
	})
	t.Run("a Hub with a shorter heartbeat", func(t *testing.T) {
		f := newFence(t)
		run := f.take(15 * time.Second)
		lease := expect[runner.LeaseAccept](f.p).LeaseID
		if err := f.p.ws.CloseNow(); err != nil {
			t.Fatal(err)
		}
		stop := move(f.clock, 100*time.Millisecond) // the client waits before it dials again
		f.p = get(t, f.hub.conns, "connection")
		stop()
		expect[runner.Hello](f.p)
		at := f.clock.Now().Sub(epoch) // no earlier than the hello
		f.p.send(runner.Welcome{Config: runner.Config{HeartbeatMs: 1000, Slots: 1}})
		if beat := expect[runner.Heartbeat](f.p); len(beat.Leases) != 1 || beat.Leases[0] != lease {
			t.Fatalf("heartbeat %+v, want %s", beat, lease)
		}
		f.clock.Advance(epoch.Add(at + 2*time.Second).Sub(f.clock.Now())) // the old lease would end at 10 s
		get(t, run.ctx.Done(), "end of the task")
	})
}
