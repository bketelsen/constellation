package store

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// gateContext stalls the batch transaction until the test lets it go, so the
// test can tell a writer waiting for its own commit from one draining the
// queue for every later writer too.
type gateContext struct {
	context.Context
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newGateContext() *gateContext {
	return &gateContext{Context: context.Background(), entered: make(chan struct{}), release: make(chan struct{})}
}

func (c *gateContext) Err() error {
	c.once.Do(func() { close(c.entered) })
	<-c.release
	return nil
}

// A writer's call returns when its own batch commits, not after every batch
// waiting behind it. One runner handler drains the shared batch queue off its
// own goroutine, so sustained writes cannot hold up its ack or heartbeat and
// lose the lease.
func TestBatchWriterDoesNotDrainLaterBatches(t *testing.T) {
	ctx := context.Background()
	c := clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	s, err := Open(ctx, filepath.Join(t.TempDir(), "hub.db"), c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	runnerID := ulid.Make().String()
	if err := s.AddToken(ctx, Token{ID: runnerID, Kind: "runner", Name: "r", Hash: []byte("h")},
		&Trust{Isolation: project.RunnerIsolationSandbox}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://example.com/r.git"}, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	newTask := api.NewTask{Project: "web", AgentID: "coder", Prompt: "Fix it.",
		Model: sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}}}
	leases := make([]string, 2)
	evs := make([]events.Event, 2)
	for i := range leases {
		task, err := s.CreateTask(ctx, newTask, UserStarted)
		if err != nil {
			t.Fatal(err)
		}
		offer, err := s.Lease(ctx, task.ID, 1, runnerID, c.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		leases[i] = string(offer.LeaseID)
		evs[i] = events.Event{
			ID: events.Ulid(ulid.Make().String()), Stream: "task/" + task.ID, Seq: 1,
			TS: c.Now().UTC(), Type: events.EventTypeTextDelta, Data: []byte(`{"messageId":"m","delta":"x"}`),
		}
	}

	enqueued := make(chan events.Ulid, 2)
	s.enqueueHook = func(req *eventRequest) { enqueued <- req.ev.ID }

	ctxA, ctxB := newGateContext(), newGateContext()
	var releaseA, releaseB sync.Once
	defer func() {
		releaseA.Do(func() { close(ctxA.release) })
		releaseB.Do(func() { close(ctxB.release) })
	}()
	doneA := make(chan error, 1)
	go func() { doneA <- s.AppendTaskEvent(ctxA, runnerID, leases[0], &evs[0]) }()
	select {
	case <-ctxA.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first writer did not start a batch")
	}
	if id := <-enqueued; id != evs[0].ID {
		t.Fatalf("first enqueued event is %s, want %s", id, evs[0].ID)
	}

	doneB := make(chan error, 1)
	go func() { doneB <- s.AppendTaskEvent(ctxB, runnerID, leases[1], &evs[1]) }()
	select {
	case id := <-enqueued:
		if id != evs[1].ID {
			t.Fatalf("second enqueued event is %s, want %s", id, evs[1].ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second writer did not join the pending queue")
	}

	releaseA.Do(func() { close(ctxA.release) })
	select {
	case <-ctxB.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the second writer did not start a later batch")
	}
	select {
	case err := <-doneA:
		if err != nil {
			t.Fatalf("first writer: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the first writer is still draining a later batch")
	}
	releaseB.Do(func() { close(ctxB.release) })
	if err := <-doneB; err != nil {
		t.Fatalf("second writer: %v", err)
	}
}
