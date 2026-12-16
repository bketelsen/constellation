package hub_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// transcript makes a task that has ended, whose transcript has n events.
func (f *fixture) transcript(n int) (id string) {
	f.t.Helper()
	ctx := context.Background()
	machine, _, err := auth.NewRunner(ctx, f.db, string(newID()), store.Trust{Isolation: project.RunnerIsolationSandbox})
	f.ok(err)
	id = f.create(spec("acme", "web"))
	offer, err := f.db.Lease(ctx, id, 1, machine, f.clock.Now().Add(ttl))
	f.ok(err)
	var all []events.Event
	for seq := 1; seq <= n; seq++ {
		all = append(all, events.Event{ID: newID(), Seq: seq, Stream: "task/" + id, TS: f.clock.Now(), Type: events.EventTypeTextDelta, Data: []byte(`{"messageId":"m","delta":"x"}`)})
	}
	f.ok(f.db.AppendTaskEvents(ctx, machine, string(offer.LeaseID), all))
	f.ok(f.db.Finish(ctx, machine, &runner.TaskDone{LeaseID: offer.LeaseID, Status: runner.TaskDoneStatusDone}))
	return id
}

func (f *fixture) remove(id string) {
	f.t.Helper()
	_, err := f.db.RemoveTranscript(context.Background(), id, 10_000)
	f.ok(err)
}

// A client that comes back with an id from before a removal that it has not seen must not cross the gap.
// Its event can be in the log still, for example that of a task that goes on.
func TestAClientBehindARemovalStartsAnew(t *testing.T) {
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	open := f.write("thread/1", 1)[0]
	gone := f.transcript(5)
	end := f.write("thread/1", 1)[0]
	if got := f.listen(token, string(open.ID), "").event(); strings.HasPrefix(got.Stream, "thread/") {
		t.Fatalf("got %+v, want what comes after the event", got)
	}
	f.remove(gone)

	kept, err := f.db.EventsAfter(context.Background(), 0, nil, 100)
	f.ok(err)
	s := f.listen(token, string(open.ID), "")
	if m, err := s.next(); err != nil || m.event != "reset" || m.id != "" {
		t.Fatalf("got %+v, %v, want reset", m, err)
	}
	for _, want := range kept {
		if got := s.event(); got.ID != want.Event.ID {
			t.Fatalf("got %+v, want %+v", got, want.Event)
		}
	}
	// It has the whole log now, so it goes on without another reset.
	if live := f.write("thread/1", 1)[0]; s.event().ID != live.ID {
		t.Error("the live event did not come")
	}
	// These have missed nothing: what they asked for is there, or they were past it.
	for name, s := range map[string]*stream{
		"other streams": f.listen(token, string(open.ID), "stream=thread/1"),
		"another kind":  f.listen(token, string(open.ID), "stream=thread/*"),
	} {
		if got := s.event(); got.ID != end.ID {
			t.Errorf("%s: got %+v, want %+v", name, got, end)
		}
	}
	past := f.listen(token, string(end.ID), "")
	if got := past.event(); got.Stream != "thread/1" || got.Seq != 3 {
		t.Errorf("past the removal: got %+v", got)
	}
	// One that had an event that was removed, and one that begins now.
	if m, err := f.listen(token, string(open.ID), "stream=task/"+gone).next(); err != nil || m.event != "reset" {
		t.Errorf("the stream itself: got %+v, %v, want reset", m, err)
	}
	if got := f.listen(token, "", "stream=task/"+gone).event(); got.Seq != 5 {
		t.Errorf("a new client: got %+v, want the last event", got)
	}
}

// A client that is connected, and slow, is behind a removal too. It gets a reset before anything
// from after the gap.
func TestALiveClientBehindARemovalStartsAnew(t *testing.T) {
	const many = 600 // more than two reads of the log
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	gone := f.transcript(many)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/events?stream=task/"+gone, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	const read = 256 // what the Hub has read when the client has the tenth event
	c := &slowClient{ResponseRecorder: httptest.NewRecorder(), onEvent: func(n int) {
		switch n {
		case 10:
			f.remove(gone)
		case read + 1:
			cancel()
		}
	}}
	f.hub.Handler().ServeHTTP(c, req) // returns when the stream ends
	var got []string
	for line := range strings.Lines(c.Body.String()) {
		if _, after, ok := strings.Cut(line, `"seq":`); ok {
			seq, _, _ := strings.Cut(after, ",")
			got = append(got, seq)
		} else if strings.HasPrefix(line, "event: ") {
			got = append(got, strings.TrimSpace(line))
		}
	}
	var want []string
	for seq := 1; seq <= read; seq++ {
		want = append(want, strconv.Itoa(seq))
	}
	want = append(want, "event: reset", strconv.Itoa(many))
	if !slices.Equal(got, want) {
		t.Errorf("the client got %v, want %v", got, want)
	}
}

// stepped says when something waits for the clock, and can wake it early.
type stepped struct {
	*clock.Fake
	waits chan time.Time
	early chan time.Time
}

func (s stepped) At(t time.Time) <-chan time.Time {
	ch := s.Fake.At(t)
	s.waits <- t
	out := make(chan time.Time, 1)
	go func() {
		select {
		case now := <-ch:
			out <- now
		case now := <-s.early:
			out <- now
		}
	}()
	return out
}

// The Hub counts days that its timer makes, over its restarts and whatever its clock says then, and
// never fewer than the least.
func TestPruneCountsDays(t *testing.T) {
	const day = 24 * time.Hour
	waits, early := make(chan time.Time), make(chan time.Time)
	f := start(t, hub.Limits{})
	var cancel func()
	boot := func() {
		f.stop()
		f.cfg.Clock = stepped{f.clock, waits, early}
		f.open() // no scheduler, so that only Prune waits for the clock
		ctx, stop := context.WithCancel(context.Background())
		ended := make(chan struct{})
		go func() { defer close(ended); f.hub.Prune(ctx, 1) }()
		cancel = func() { stop(); <-ended }
	}
	// next waits until Prune does, and says for how long.
	next := func(want time.Duration) {
		t.Helper()
		select {
		case due := <-waits:
			if d := due.Sub(f.clock.Now()); d != want {
				t.Fatalf("the next day is in %s, want %s", d, want)
			}
		case <-time.After(patience):
			t.Fatal("Prune does not wait for the clock")
		}
	}
	left := func(id string, want int) {
		t.Helper()
		all, err := f.db.EventsAfter(context.Background(), 0, []string{"task/" + id}, 2000)
		f.ok(err)
		if len(all) != want {
			t.Errorf("the transcript has %d events, want %d", len(all), want)
		}
	}
	old := f.transcript(1200)
	boot()
	next(day) // the first one began at once
	young := f.transcript(3)
	for range 2 {
		f.clock.Advance(day)
		next(day)
	}
	// Somebody sets the time of day, and the timer wakes early: the rest of the day is still to come.
	f.clock.Advance(time.Hour)
	early <- time.Time{}
	next(23 * time.Hour)
	f.clock.Advance(23 * time.Hour)
	next(day)
	// A restart does not begin a day.
	f.clock.Advance(10 * time.Hour)
	cancel()
	boot()
	next(14 * time.Hour)
	f.clock.Advance(14 * time.Hour)
	next(day)
	// A clock that is years behind at the start makes the day as long as any.
	f.clock.Advance(-1000 * day)
	cancel()
	boot()
	next(day)
	f.clock.Advance(day)
	next(day)
	f.clock.Advance(day)
	next(day)
	left(old, 1200)
	f.clock.Advance(day)
	next(day)
	left(old, 1)
	left(young, 3)
	if log := f.log.String(); !strings.Contains(log, "old transcripts removed") || !strings.Contains(log, "tasks=1 events=1199") {
		t.Errorf("the log has %s", log)
	}
	// One that is years ahead makes one day too early, and no more.
	cancel()
	f.clock.Advance(1000 * day)
	boot()
	next(day)
	left(young, 1)
	// Without the flag the days are forgotten, so nothing goes at once when it is there again.
	cancel()
	last := f.transcript(3)
	for range hub.MinKeepDays {
		f.ok(f.db.BeginDay(context.Background()))
	}
	f.hub.Prune(context.Background(), 0)
	boot()
	next(day)
	left(last, 3)
	cancel()
}
