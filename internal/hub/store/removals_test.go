package store_test

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const day = 24 * time.Hour

// history is a Hub's database in which the test makes work of different ages.
type history struct {
	t      *testing.T
	path   string
	clock  *clock.Fake
	db     *store.Store
	runner string
	leases map[string]string // by task
	names  map[string]string // of the tasks
}

func newHistory(t *testing.T) *history {
	t.Helper()
	h := &history{t: t, path: filepath.Join(t.TempDir(), "hub.db"), clock: clock.NewFake(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)),
		runner: "01JF8Z5Y0Q4M3V7K2N6P9R1T3W", leases: map[string]string{}, names: map[string]string{}}
	h.db = openAt(t, h.path, h.clock)
	h.check(h.db.AddToken(ctx, store.Token{ID: h.runner, Kind: "runner", Name: "r", Hash: []byte("h")}, &store.Trust{Isolation: project.RunnerIsolationSandbox}))
	_, _, err := h.db.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", "")
	h.check(err)
	return h
}

func (h *history) check(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

var work = api.NewTask{Project: "web", AgentID: "coder", Prompt: "Fix.", Model: sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}}}

// task makes a task that runs and has written an answer in parts, at a time that its runner says.
func (h *history) task(name string, parts int, says time.Time) (id string) {
	h.t.Helper()
	t, err := h.db.CreateTask(ctx, work, store.UserStarted)
	h.check(err)
	h.run(name, t.ID, parts, says)
	return t.ID
}

func (h *history) run(name, id string, parts int, says time.Time) {
	h.t.Helper()
	h.names[id] = name
	offer, err := h.db.Lease(ctx, id, 1, h.runner, h.clock.Now().Add(time.Hour))
	h.check(err)
	h.leases[id] = string(offer.LeaseID)
	_, err = h.db.Accept(ctx, h.runner, h.leases[id], h.clock.Now().Add(time.Hour))
	h.check(err)
	all := []events.Event{transcriptEvent(id, 1, says, "turn.started", `{"agentId":"coder"}`)}
	for range parts {
		all = append(all, transcriptEvent(id, len(all)+1, says, "text.delta", `{"messageId":"m","delta":"x"}`))
	}
	all = append(all, transcriptEvent(id, len(all)+1, says, "turn.finished",
		`{"usage":{"input":1,"output":2,"cacheRead":3,"cacheWrite":4,"totalTokens":10,"cost":0},"durationMs":1,"aborted":false}`))
	all = append(all, transcriptEvent(id, len(all)+1, says, "message.completed", `{"messageId":"m2","text":"the last"}`))
	h.check(h.db.AppendTaskEvents(ctx, h.runner, h.leases[id], all))
}

func transcriptEvent(task string, seq int, ts time.Time, typ events.EventType, data string) events.Event {
	return events.Event{ID: events.Ulid(ulid.Make().String()), Seq: seq, Stream: "task/" + task, TS: ts, Type: typ, Data: []byte(data)}
}

func (h *history) end(id string) {
	h.t.Helper()
	h.check(h.db.Finish(ctx, h.runner, &runner.TaskDone{LeaseID: events.Ulid(h.leases[id]), Status: runner.TaskDoneStatusDone}))
}

// step makes a delivery of an issue with one task, which ends.
func (h *history) step(name string, issue, parts int) store.Delivery {
	h.t.Helper()
	d, _, err := h.db.Admit(ctx, store.Approval{Key: fmt.Sprint(issue), By: "me", Project: "web", Repo: "acme/web", Issue: issue, Title: "T"}, h.clock.Now().Add(time.Hour))
	h.check(err)
	d.State, d.WaitsFor, d.Reason = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, "the coder"
	d, err = h.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Task: &store.DeliveryTask{Task: work,
		Step: runner.Step{DeliveryID: events.Ulid(d.ID), Kind: runner.StepKindCode, Base: "main", Branch: "b"}}})
	h.check(err)
	h.run(name, d.TaskID, parts, h.clock.Now())
	h.end(d.TaskID)
	return d
}

func (h *history) ready(d store.Delivery) store.Delivery {
	h.t.Helper()
	d.State, d.WaitsFor, d.Resume, d.Until, d.TaskID = events.DeliveryStateStateReady, events.DeliveryStateWaitsForOwner, events.DeliveryStateStateCoding, time.Time{}, ""
	d, err := h.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: d})
	h.check(err)
	return d
}

func (h *history) merged(d store.Delivery) {
	h.t.Helper()
	d.State, d.WaitsFor, d.Reason, d.Resume, d.Until, d.TaskID = events.DeliveryStateStateMerged, events.DeliveryStateWaitsForNothing, "", "", time.Time{}, ""
	_, err := h.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: d})
	h.check(err)
}

// old returns the names of the tasks whose transcripts are from work that ended longer ago.
func (h *history) old(keep time.Duration) string {
	h.t.Helper()
	ids, err := h.db.OldTranscripts(ctx, h.clock.Now().Add(-keep))
	h.check(err)
	var names []string
	for _, id := range ids {
		names = append(names, h.names[id])
	}
	return strings.Join(names, " ")
}

// seqs returns the numbers of the events in the transcript of a task.
func (h *history) seqs(id string) (seqs []int) {
	h.t.Helper()
	all, err := h.db.EventsAfter(ctx, 0, []string{"task/" + id}, 10_000)
	h.check(err)
	for _, e := range all {
		seqs = append(seqs, e.Event.Seq)
	}
	return seqs
}

// Only what ended long ago is old, by the Hub's time of the end and in the order of the log. What a
// runner says about the time changes nothing, and a delivery that goes on keeps all its tasks.
func TestWhatIsOld(t *testing.T) {
	h := newHistory(t)
	h.end(h.task("alone", 3, h.clock.Now()))
	// The clock of this runner is far ahead, and its events came before those that follow.
	h.end(h.task("from-the-future", 3, h.clock.Now().Add(1000*day)))
	runs := h.task("runs", 3, h.clock.Now())
	h.merged(h.step("merged", 1, 3))
	waits := h.ready(h.step("waits", 2, 3))
	later := h.ready(h.step("merged-later", 3, 3))
	if got := h.old(10 * day); got != "" {
		t.Errorf("old at once: %q", got)
	}
	h.clock.Advance(5 * day)
	h.merged(later)
	// A buffered transcript of a runner whose clock is far behind.
	h.end(h.task("from-the-past", 3, h.clock.Now().Add(-1000*day)))
	h.clock.Advance(5 * day)
	if got := h.old(10 * day); got != "" {
		t.Errorf("old a second before: %q", got)
	}
	h.clock.Advance(time.Second)
	if got := h.old(10 * day); got != "alone from-the-future merged" {
		t.Errorf("old after 10 days: %q", got)
	}
	h.clock.Advance(5 * day)
	if got := h.old(10 * day); got != "alone from-the-future merged merged-later from-the-past" {
		t.Errorf("old after 15 days: %q", got)
	}
	// The database itself refuses the others, whoever asks.
	for name, id := range map[string]string{"runs": runs, "waits": waits.TaskID} {
		if id == "" {
			list, err := h.db.WholeDelivery(ctx, waits.ID)
			h.check(err)
			id = string(list.Tasks[0].ID)
		}
		if n, err := h.db.RemoveTranscript(ctx, id, 100); n != 0 || err == nil || !strings.Contains(err.Error(), "has not ended") {
			t.Errorf("%s: removed %d, %v", name, n, err)
		}
		if got := h.seqs(id); !slices.Equal(got, []int{1, 2, 3, 4, 5, 6}) {
			t.Errorf("%s: the transcript has %v", name, got)
		}
	}
}

// The Hub's clock was wrong for a while. What ended then is in the log after something recent, so
// it is recent.
func TestOneWrongTimeMakesNothingOld(t *testing.T) {
	h := newHistory(t)
	h.end(h.task("first", 3, h.clock.Now()))
	h.clock.Advance(20 * day)
	h.end(h.task("second", 3, h.clock.Now()))
	h.clock.Advance(-1000 * day)
	h.end(h.task("wrong", 3, h.clock.Now()))
	h.merged(h.step("wrong-delivery", 1, 3))
	h.clock.Advance(1000 * day)
	if got := h.old(10 * day); got != "first" {
		t.Errorf("old: %q", got)
	}
	// A delivery that ended a moment ago is recent, also when no task has an event since.
	h = newHistory(t)
	d := h.ready(h.step("merged-now", 1, 3))
	h.clock.Advance(20 * day)
	h.merged(d)
	if got := h.old(10 * day); got != "" {
		t.Errorf("old: %q", got)
	}
}

// The events with the tokens stay, and the last one. The page of the delivery says the same as before,
// and that the transcript is gone.
func TestWhatARemovalLeaves(t *testing.T) {
	h := newHistory(t)
	d := h.step("old", 1, 5) // 1 starts the turn, 2 to 6 are the answer, 7 ends the turn and 8 is the last
	h.merged(d)
	before, err := h.db.WholeDelivery(ctx, d.ID)
	h.check(err)
	if before.Tasks[0].TranscriptRemoved != nil {
		t.Error("nothing was removed yet")
	}
	for i, want := range []struct {
		n    int64
		left []int
	}{{2, []int{1, 4, 5, 6, 7, 8}}, {2, []int{1, 6, 7, 8}}, {1, []int{1, 7, 8}}, {0, []int{1, 7, 8}}} {
		n, err := h.db.RemoveTranscript(ctx, d.TaskID, 2)
		if err != nil || n != want.n || !slices.Equal(h.seqs(d.TaskID), want.left) {
			t.Errorf("batch %d: removed %d, %v, left %v, want %+v", i, n, err, h.seqs(d.TaskID), want)
		}
	}
	after, err := h.db.WholeDelivery(ctx, d.ID)
	h.check(err)
	got, was := after.Tasks[0], before.Tasks[0]
	if got.TranscriptRemoved == nil || !*got.TranscriptRemoved {
		t.Error("the answer does not say that the transcript was removed")
	}
	if got.Tokens != was.Tokens || got.Tokens.Total != 10 || !got.TokensComplete || *got.LastEvent != *was.LastEvent || !got.EndedAt.Equal(*was.EndedAt) {
		t.Errorf("the task is %+v, want %+v", got, was)
	}
	h.clock.Advance(100 * day)
	if got := h.old(10 * day); got != "" {
		t.Errorf("%q is old again", got)
	}
	// A runner that comes back much later and repeats an event cannot bring it back.
	if err := h.db.AppendTaskEvent(ctx, h.runner, h.leases[d.TaskID], new(transcriptEvent(d.TaskID, 3, h.clock.Now(), "text.delta", `{"messageId":"m","delta":"x"}`))); !errors.Is(err, store.ErrLeaseLost) {
		t.Errorf("a repeated event: %v", err)
	}
}

// A reader is behind a removal only when it can have missed something of what it asked for.
func TestRemovedAfter(t *testing.T) {
	h := newHistory(t)
	_, err := appendTo(h.db, "thread/1")
	h.check(err)
	a, b := h.task("a", 3, h.clock.Now()), h.task("b", 3, h.clock.Now())
	h.end(a)
	h.end(b)
	for _, id := range []string{a, b} {
		_, err := h.db.RemoveTranscript(ctx, id, 100)
		h.check(err)
	}
	all, err := h.db.EventsAfter(ctx, 0, nil, 100)
	h.check(err)
	place := map[string]int64{}
	for _, e := range all {
		place[fmt.Sprintf("%s %d", e.Event.Stream, e.Event.Seq)] = e.Pos
	}
	last, err := h.db.LastRemoval(ctx)
	h.check(err)
	for name, tc := range map[string]struct {
		pos     int64
		streams []string
		known   int64
		want    bool
	}{
		"before both":                     {pos: 1, want: true},
		"before both, knows the first":    {pos: 1, known: last - 1, want: true},
		"before both, knows both":         {pos: 1, known: last},
		"between the two":                 {pos: place["task/"+b+" 1"], want: true},
		"between the two, only the first": {pos: place["task/"+b+" 1"], streams: []string{"task/" + a}},
		"the stream itself":               {pos: 1, streams: []string{"thread/1", "task/" + b}, want: true},
		"the kind":                        {pos: 1, streams: []string{"task/*"}, want: true},
		"another kind":                    {pos: 1, streams: []string{"task-state/*", "delivery/*"}},
		"after both":                      {pos: place["task/"+b+" 5"]},
	} {
		if got, err := h.db.RemovedAfter(ctx, tc.pos, tc.streams, tc.known); err != nil || got != tc.want {
			t.Errorf("%s: %v, %v, want %v", name, got, err, tc.want)
		}
	}
}

// No event goes without the row that tells the readers.
func TestNoEventGoesInSilence(t *testing.T) {
	h := newHistory(t)
	id := h.task("old", 5, h.clock.Now())
	h.end(id)
	_, err := h.db.RemoveTranscript(ctx, id, 2)
	h.check(err)
	db, err := sql.Open("sqlite", "file:"+h.path)
	h.check(err)
	defer db.Close() //nolint:errcheck // the test is over
	for change, want := range map[string]string{
		"DELETE FROM events WHERE stream LIKE 'task/%' AND seq = 5":                    "append-only",
		"DELETE FROM events WHERE stream LIKE 'task-state/%'":                          "append-only",
		"UPDATE events SET seq = 99 WHERE stream LIKE 'task/%' AND seq = 5":            "append-only",
		"INSERT INTO removals (stream, pos) VALUES ('task-state/" + id + "', 99)":      "has not ended",
		"INSERT OR REPLACE INTO removals (stream, pos) VALUES ('task/" + id + "', 99)": "has not ended",
	} {
		if _, err := db.ExecContext(ctx, change); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", change, err)
		}
	}
}
