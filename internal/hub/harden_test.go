package hub_test

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

func TestSecondHubOnSameDatabaseIsRefused(t *testing.T) {
	ctx := context.Background()
	f := start(t, hub.Limits{})
	second, err := store.Open(ctx, f.path, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.cfg
	cfg.Store = second
	if _, err := hub.New(ctx, cfg); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("second hub on the same database: %v, want already in use", err)
	}
	f.stop()
	if _, err := hub.New(ctx, cfg); err != nil {
		t.Errorf("hub after the first stopped: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Error(err)
	}
}

func TestUnreadableTaskDoesNotStallQueue(t *testing.T) {
	f := start(t, hub.Limits{})
	bad := f.create(spec("acme", "web"))
	f.untilState(bad, events.TaskStateQueued, "no runner connected")

	rawDSN := (&url.URL{Scheme: "file", Opaque: (&url.URL{Path: f.path}).EscapedPath(), RawQuery: "_pragma=busy_timeout(5000)"}).String()
	raw, err := sql.Open("sqlite", rawDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close() //nolint:errcheck // the test is over
	if _, err := raw.Exec("UPDATE tasks SET spec = ? WHERE id = ?", `{"agentId":""}`, bad); err != nil {
		t.Fatal(err)
	}
	good := f.create(spec("acme", "other"))
	f.until("the unreadable task is marked failed", func() bool {
		var state string
		err := raw.QueryRow("SELECT state FROM tasks WHERE id = ?", bad).Scan(&state)
		return err == nil && state == string(events.TaskStateFailed)
	})
	var reason string
	if err := raw.QueryRow("SELECT reason FROM tasks WHERE id = ?", bad).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(reason, "unreadable task:") {
		t.Errorf("reason is %q", reason)
	}
	if states := f.states(bad); len(states) < 2 || !strings.HasPrefix(states[len(states)-1], "failed (unreadable task:") {
		t.Errorf("states are %q", states)
	}

	m := f.connected("a", 1)
	m.accept(good)
	if got := f.task(good); got.State != events.TaskStateRunning {
		t.Errorf("readable task is %+v", got)
	}
}

func TestOfferIsSentAgainAfterDroppedConnection(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.connected("a", 1)
	task := f.create(spec("acme", "web"))
	first := expect[runner.LeaseOffer](m)
	if string(first.TaskID) != task {
		t.Fatalf("offered %s, want %s", first.TaskID, task)
	}
	if err := m.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	m.connect()
	again := expect[runner.LeaseOffer](m)
	if again.LeaseID != first.LeaseID || again.TaskID != first.TaskID || again.Attempt != first.Attempt ||
		again.LastSeq != first.LastSeq || again.Spec.Prompt != first.Spec.Prompt {
		t.Errorf("resent offer is %+v, want %+v", again, first)
	}
	m.send(runner.LeaseAccept{LeaseID: again.LeaseID})
	f.untilState(task, events.TaskStateRunning, "")
	m.finish(again.LeaseID, "ok")
	if got := f.task(task); got.State != events.TaskStateDone || got.Summary != "ok" {
		t.Errorf("task is %+v", got)
	}
}

func TestV1RunnerIsNotSentAnOfferAgain(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.connected("a", 1)
	task := f.create(spec("acme", "web"))
	first := expect[runner.LeaseOffer](m)
	if string(first.TaskID) != task {
		t.Fatalf("offered %s, want %s", first.TaskID, task)
	}
	if err := m.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	// A runner built before v2 offers only v1. It already took the offer and
	// must not receive it again, or it rejects or restarts the work.
	m.connectWith(runnerproto.SubprotocolV1)
	m.quiet()
	if got := f.task(task); got.State != events.TaskStateLeased || got.Attempts != 1 {
		t.Errorf("task is %+v, want the first lease still held", got)
	}
	m.send(runner.LeaseAccept{LeaseID: first.LeaseID})
	f.untilState(task, events.TaskStateRunning, "")
	m.finish(first.LeaseID, "ok")
	if got := f.task(task); got.State != events.TaskStateDone || got.Summary != "ok" {
		t.Errorf("task is %+v", got)
	}
}

func TestCancelledOfferIsNotSentAgainAfterDroppedConnection(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.connected("a", 1)
	task := f.create(spec("acme", "web"))
	if first := expect[runner.LeaseOffer](m); string(first.TaskID) != task {
		t.Fatalf("offered %s, want %s", first.TaskID, task)
	}
	if err := m.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	if err := f.hub.CancelTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	m.connect()
	m.quiet() // no offer for the cancelled task may arrive before this answer
	f.clock.Advance(ttl)
	f.untilState(task, events.TaskStateCancelled, "lease 1 of 3 lost")
}

func TestSecondHubOnSymlinkedDatabaseIsRefused(t *testing.T) {
	ctx := context.Background()
	f := start(t, hub.Limits{})
	alias := filepath.Join(t.TempDir(), "alias.db")
	if err := os.Symlink(f.path, alias); err != nil {
		t.Fatal(err)
	}
	second, err := store.Open(ctx, alias, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.cfg
	cfg.Store = second
	if _, err := hub.New(ctx, cfg); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("second hub through a symlinked path: %v, want already in use", err)
	}
	if err := second.Close(); err != nil {
		t.Error(err)
	}
}
