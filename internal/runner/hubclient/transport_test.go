package hubclient

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

type nopExecutor struct{}

func (nopExecutor) Execute(context.Context, Task, func(events.Body) error) (Result, error) {
	return Result{}, nil
}

func TestPlaintextLoopbackTransportKeepsDefaultDialAndIdleLimits(t *testing.T) {
	dialer := loopbackDialer()
	if dialer.Timeout != 30*time.Second {
		t.Errorf("dial timeout = %v, want 30s", dialer.Timeout)
	}
	if dialer.KeepAlive != 30*time.Second {
		t.Errorf("dial keep-alive = %v, want 30s", dialer.KeepAlive)
	}

	const runnerID = events.Ulid("01JF8Z5Y0Q4M3V7K2N6P9R1T3W")
	hello := runner.Hello{
		RunnerID: runnerID,
		Version:  "test",
		Slots:    1,
		Labels:   []project.Label{},
		Facts:    runner.Facts{Os: "linux", Arch: "amd64", Cpus: 1, MemoryMiB: 1, Tools: runner.FactsTools{}},
	}
	for _, raw := range []string{"http://127.0.0.1:8484", "ws://localhost:8484"} {
		c, err := New(Config{
			URL: raw, Token: "t", Hello: hello, Executor: nopExecutor{},
			Clock:   clock.NewFake(time.Unix(0, 0)),
			Logger:  slog.New(slog.DiscardHandler),
			FrameID: func() events.Ulid { return runnerID },
		})
		if err != nil {
			t.Fatalf("New(%q) returned %v", raw, err)
		}
		tr, ok := c.http.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("New(%q) transport is %T, want *http.Transport", raw, c.http.Transport)
		}
		if tr.Proxy != nil {
			t.Errorf("New(%q) transport uses a proxy, want none", raw)
		}
		if tr.DialContext == nil {
			t.Errorf("New(%q) transport has no dial context", raw)
		}
		if tr.MaxIdleConns != 100 {
			t.Errorf("New(%q) MaxIdleConns = %d, want 100", raw, tr.MaxIdleConns)
		}
		if tr.IdleConnTimeout != 90*time.Second {
			t.Errorf("New(%q) IdleConnTimeout = %v, want 90s", raw, tr.IdleConnTimeout)
		}
	}
}
