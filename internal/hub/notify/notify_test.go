package notify

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

var ctx = context.Background()

// channel keeps its targets in memory, and fails as the test says.
type channel struct {
	targets                []Target
	send, told, list, gone error
	// during is called while a message is on its way.
	during func(id string)
	got    []string // "target: title | body | page | tag | count"
}

func (*channel) Name() string { return "test" }

func (c *channel) Targets(context.Context) ([]Target, error) { return slices.Clone(c.targets), c.list }

func (c *channel) Send(_ context.Context, id string, m Message) error {
	if c.during != nil {
		c.during(id)
	}
	if c.send != nil {
		return c.send
	}
	c.got = append(c.got, fmt.Sprintf("%s: %s | %s | %s | %s | %d", id, m.Title, m.Body, m.Page, m.Tag, m.Count))
	return nil
}

func (c *channel) Told(_ context.Context, id string, pos int64) error {
	if c.told != nil {
		return c.told
	}
	for i := range c.targets {
		if c.targets[i].ID == id {
			c.targets[i].Pos = pos
		}
	}
	return nil
}

func (c *channel) Forget(_ context.Context, id string) error {
	if c.gone == nil {
		c.targets = slices.DeleteFunc(c.targets, func(t Target) bool { return t.ID == id })
	}
	return c.gone
}

type world struct {
	*testing.T
	*channel
	db    *store.Store
	clock *clock.Fake
	n     *Notifier
}

func (w *world) ok(err error) {
	w.Helper()
	if err != nil {
		w.Fatal(err)
	}
}

// newWorld has one target for each name. Each knows all that is there.
func newWorld(t *testing.T, names ...string) *world {
	w := &world{T: t, channel: &channel{}, clock: clock.NewFake(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))}
	var err error
	w.db, err = store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"), w.clock)
	w.ok(err)
	t.Cleanup(func() { w.ok(w.db.Close()) })
	_, _, err = w.db.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", "")
	w.ok(err)
	for _, name := range names {
		w.targets = append(w.targets, Target{ID: name, Name: name})
	}
	w.start()
	return w
}

// start makes a new Notifier, as a Hub that starts again does.
func (w *world) start() { w.n = New(w.db, w.clock, slog.New(slog.DiscardHandler), w.channel) }

func (w *world) admit(issue int) store.Delivery {
	w.Helper()
	d, _, err := w.db.Admit(ctx, store.Approval{Key: fmt.Sprint(issue), By: "me", Project: "web", Repo: "acme/web", Issue: issue, Title: fmt.Sprintf("Number <%d>", issue)}, w.clock.Now().Add(time.Hour))
	w.ok(err)
	return d
}

func (w *world) to(d *store.Delivery, state events.DeliveryStateState, reason string) {
	w.Helper()
	d.State, d.Reason, d.Pull, d.Head = state, cmp.Or(reason, "ready"), 9, strings.Repeat("a", 40)
	d.WaitsFor, d.Until, d.Resume = events.DeliveryStateWaitsForOwner, time.Time{}, events.DeliveryStateStateCoding
	if state == checking {
		d.WaitsFor, d.Until, d.Resume = events.DeliveryStateWaitsForEvent, w.clock.Now().Add(time.Hour), ""
	}
	saved, err := w.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: *d})
	w.ok(err)
	*d = saved
}

// expect does one pass, and wants the time to the next one and these messages.
func (w *world) expect(next time.Duration, want ...string) {
	w.Helper()
	w.got = nil
	at := w.n.pass(ctx)
	if !slices.Equal(w.got, want) {
		w.Errorf("got  %q\nwant %q", w.got, want)
	}
	if got := at.Sub(w.clock.Now()); at.IsZero() != (next == 0) || next != 0 && got != next {
		w.Errorf("the next one in %s, want %s", got, next)
	}
}

const (
	ready    = events.DeliveryStateStateReady
	stopped  = events.DeliveryStateStateNeedsOwner
	checking = events.DeliveryStateStateChecking
)

func TestTheOwnerIsToldOnce(t *testing.T) {
	w := newWorld(t, "x")
	old := w.admit(1)
	w.to(&old, stopped, "before")
	_, pos, err := w.db.WaitingForOwner(ctx)
	w.ok(err)
	w.targets[0].Pos = pos
	w.expect(0) // the owner knows the old one

	a := w.admit(2)
	w.expect(0)
	w.to(&a, ready, "")
	w.expect(0, "x: Ready: Number <2> | acme/web#2 | #delivery/"+a.ID+" | "+a.ID+" | 2")
	a.Labelled = !a.Labelled
	w.to(&a, ready, "") // only its label
	w.expect(0)

	// What comes within a minute is one, and says what is true at its time.
	b, c, d := w.admit(3), w.admit(4), w.admit(5)
	w.to(&b, stopped, "why\nso")
	w.clock.Advance(20 * time.Second)
	w.expect(40 * time.Second)
	w.to(&c, ready, "")
	w.to(&d, ready, "")
	w.to(&c, checking, "again")
	w.clock.Advance(40 * time.Second)
	w.expect(0, "x: 2 deliveries need you | Stopped: Number <3>\nReady: Number <5> | # | several | 4")

	// A Hub that starts again tells nothing twice.
	w.start()
	w.expect(0)
	w.to(&c, stopped, "why\nso")
	w.expect(0, "x: Stopped: Number <4> | acme/web#4\nwhy so | #delivery/"+c.ID+" | "+c.ID+" | 5")
	w.clock.Advance(time.Hour)
	w.to(&b, checking, "again")
	w.to(&b, stopped, "once more")
	w.expect(0, "x: Stopped: Number <3> | acme/web#3\nonce more | #delivery/"+b.ID+" | "+b.ID+" | 5")
}

func TestAChannelThatFails(t *testing.T) {
	w := newWorld(t, "x")
	a, b := w.admit(1), w.admit(2)
	w.to(&a, ready, "")
	w.to(&b, ready, "")
	w.send = errors.New("no way")
	for _, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		w.expect(want * time.Minute)
		w.expect(want * time.Minute) // nothing is tried before its time
		w.clock.Advance(want * time.Minute)
	}
	w.send = nil
	w.to(&a, checking, "again") // it does not wait any more
	w.expect(0, "x: Ready: Number <2> | acme/web#2 | #delivery/"+b.ID+" | "+b.ID+" | 1")

	// Who wants no more is forgotten, as soon as that can be stored.
	w.clock.Advance(time.Hour)
	w.to(&a, ready, "")
	w.send, w.gone = ErrGone, errors.New("the store is full")
	w.expect(time.Minute)
	w.clock.Advance(time.Minute)
	w.gone = nil
	w.expect(time.Minute)
	if len(w.targets) != 0 {
		t.Errorf("%v are still there", w.targets)
	}
	w.expect(0)
}

// What is true can change while a message is on its way.
func TestWhileAMessageIsSent(t *testing.T) {
	w := newWorld(t, "a", "b")
	d := w.admit(1)
	w.to(&d, ready, "")
	first := ": Ready: Number <1> | acme/web#1 | #delivery/" + d.ID + " | " + d.ID + " | 1"
	w.during = func(string) { w.to(&d, checking, "again") }
	w.expect(0, "a"+first) // the delivery goes on, so b gets nothing
	w.during = nil
	w.to(&d, ready, "")
	w.clock.Advance(time.Hour)
	w.expect(0, "a"+first, "b"+first)

	// Meanwhile b turns them off and on again, so it knows the news. Then another one takes its
	// place, with what b did not know.
	w.clock.Advance(time.Hour)
	again := func() { w.to(&d, checking, "again"); w.to(&d, ready, "") }
	again()
	w.during = func(string) { _, w.targets[1].Pos, _ = w.db.WaitingForOwner(ctx) }
	w.expect(0, "a"+first)
	w.clock.Advance(time.Hour)
	again()
	w.during = func(string) { w.targets[1].ID = "c" }
	w.expect(time.Minute, "a"+first)
	w.during = nil
	w.expect(0, "c"+first)
}

// What was sent is not sent again, whatever fails after it.
func TestNothingIsSentTwice(t *testing.T) {
	w := newWorld(t, "a", "b")
	d := w.admit(1)
	w.to(&d, ready, "")
	text := ": Ready: Number <1> | acme/web#1 | #delivery/" + d.ID + " | " + d.ID + " | 1"
	w.told = errors.New("the store is full")
	w.expect(time.Minute, "a"+text, "b"+text)
	w.clock.Advance(time.Minute)
	w.expect(2 * time.Minute)

	// The database cannot be read after the first target. The second is not forgotten by that.
	raw := w.db
	closed, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"), w.clock)
	w.ok(err)
	w.ok(closed.Close())
	w.n.store = closed
	w.expect(time.Minute)
	w.n.store = raw
	w.list = errors.New("the store is busy")
	w.expect(time.Minute)
	w.list = nil

	w.clock.Advance(time.Hour)
	w.told = nil
	w.expect(0)
	w.start() // and now it is stored
	w.expect(0)
}

func TestRun(t *testing.T) {
	w := newWorld(t, "x")
	sent := make(chan string, 10)
	w.n.channel = told{w.channel, sent}
	run, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() { defer close(ended); w.n.Run(run) }()
	wait := func() {
		t.Helper()
		select {
		case <-sent:
		case <-time.After(10 * time.Second):
			t.Fatal("nothing is sent")
		}
	}
	a, b := w.admit(1), w.admit(2)
	w.to(&a, ready, "")
	wait()
	w.to(&b, ready, "")
	w.clock.Advance(gather)
	wait()
	stop()
	<-ended
}

// told says when a message was sent and that was stored. Only then the next minute has begun.
type told struct {
	*channel
	sent chan string
}

func (c told) Told(ctx context.Context, id string, pos int64) error {
	defer func() { c.sent <- id }()
	return c.channel.Told(ctx, id, pos)
}
