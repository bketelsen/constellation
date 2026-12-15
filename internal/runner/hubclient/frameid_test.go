package hubclient_test

import (
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/pkg/schema/events"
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
