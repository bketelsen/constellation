package hubclient_test

import (
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// New validates hello with the configured frame ID source, so a fake-clock
// test need not read the real clock.
func TestNewValidatesHelloWithFrameIDSource(t *testing.T) {
	const id = events.Ulid("01JF8Z5Y0Q4M3V7K2N6P9R1T3W")
	var calls atomic.Int32
	cfg := hubclient.Config{
		URL: "https://hub.example", Token: "t", Hello: hello(string(id), 1),
		Executor: make(executor, 1), Clock: clock.NewFake(epoch),
		Logger:  slog.New(slog.DiscardHandler),
		FrameID: func() events.Ulid { calls.Add(1); return id },
	}
	if _, err := hubclient.New(cfg); err != nil {
		t.Fatalf("New returned %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("New used the frame ID source %d times, want once for hello validation", got)
	}
	cfg.FrameID = func() events.Ulid { return "not-a-ulid" }
	if c, err := hubclient.New(cfg); err == nil || c != nil {
		t.Fatalf("New with an invalid frame ID returned %v, %v; want a refusal", c, err)
	}
}

// A result that cannot be encoded stops the client with that error instead of
// vanishing while the connection keeps renewing the lease.
func TestFailingFrameIDStopsRunInsteadOfDroppingResult(t *testing.T) {
	f := newFakeHub(t)
	fake := clock.NewFake(epoch)
	const id = events.Ulid("01JF8Z5Y0Q4M3V7K2N6P9R1T3W")
	var fail, encodeCalls atomic.Int32
	frameID := func() events.Ulid {
		encodeCalls.Add(1)
		if fail.Add(-1) >= 0 {
			return "not-a-ulid"
		}
		return id
	}
	calls, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t",
		Hello: hello(string(newID()), 1), Clock: fake, FrameID: frameID})
	p := f.welcome()
	expect[runner.Heartbeat](p)
	p.offer(newID(), 0)
	run := get(t, calls, "call")
	expect[runner.LeaseAccept](p)

	// Two failed encodes would exhaust the source, so a later heartbeat would
	// succeed if the client kept going.
	fail.Store(2)
	before := encodeCalls.Load()
	run.end(hubclient.Result{Status: runner.TaskDoneStatusDone, Summary: "done"}, nil)
	err := get(t, ended, "end of Run")
	if err == nil || !strings.Contains(err.Error(), "cannot encode task result") {
		t.Fatalf("Run returned %v, want the task result encode error", err)
	}
	if got := encodeCalls.Load() - before; got != 1 {
		t.Errorf("frame ID source called %d times after the task ended, want only the result attempt", got)
	}
	stop()
}
