package hubclient

import (
	"context"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

type waitExecutor struct{}

func (waitExecutor) Execute(ctx context.Context, _ Task, _ func(events.Body) error) (Result, error) {
	<-ctx.Done()
	return Result{Status: runner.TaskDoneStatusCancelled}, nil
}

func TestLeaseDeadlineUsesWallClock(t *testing.T) {
	base := time.Now()
	fake := clock.NewFake(base)
	c := &Client{
		cfg:  Config{Clock: fake, Hello: runner.Hello{Slots: 1}, Executor: waitExecutor{}, Logger: slog.New(slog.DiscardHandler)},
		wake: make(chan struct{}, 1), running: map[string]bool{}, seen: map[string]struct{}{}, ttl: time.Second,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		c.tasks.Wait()
	}()
	offer := &runner.LeaseOffer{TaskID: events.Ulid(ulid.Make().String()), LeaseID: events.Ulid(ulid.Make().String()), Attempt: 1}
	c.take(ctx, offer)

	c.mu.Lock()
	l := c.find(offer.LeaseID)
	if l == nil {
		c.mu.Unlock()
		t.Fatal("the lease was not taken")
	}
	deadline := l.deadline
	c.mu.Unlock()
	if !reflect.DeepEqual(deadline, deadline.Round(0)) {
		t.Fatalf("lease deadline %v keeps a monotonic reading; suspend time would not expire it", deadline)
	}
	if !deadline.Equal(base.Add(time.Second)) {
		t.Errorf("lease deadline is %v, want %v", deadline, base.Add(time.Second))
	}
}
