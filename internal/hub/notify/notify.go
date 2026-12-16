// Package notify tells the owner when a delivery starts to wait for them (ADR-0032). It decides
// what is news to whom, when to say it and when to try again. A Channel brings it there.
package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

// Message is one notification. Its texts are short, see Text. They are plain text, and only the
// body can have more than one line.
type Message struct {
	Title, Body string
	// Page is where in the web app it leads: what comes after the address of the Hub, such as
	// "#delivery/ID".
	Page string
	// Tag is the same for two messages when the newer one replaces the older.
	Tag string
	// Count is how many deliveries wait for the owner.
	Count int
}

// Target is one place that a channel brings messages to, such as a browser.
type Target struct {
	// ID is the target's own in its channel, and no target gets it again after another. It can be a
	// secret, so it is in no log.
	ID string
	// Name is what the owner calls it.
	Name string
	// Pos is the place in the event log up to which the target knows what waits. For a new one it is
	// the end of the log.
	Pos int64
}

// Channel is one way to reach the owner. It keeps its targets, also over a restart of the Hub. Its
// errors have no secrets in them.
type Channel interface {
	// Name is the channel's name in the log.
	Name() string
	// Targets returns all targets. One that is not among them has ended. When it comes back, it is a
	// new one: it has another ID, or a Pos at the end of the log. So one that only pauses stays in
	// the list, and Send keeps its messages or fails.
	Targets(ctx context.Context) ([]Target, error)
	// Send brings a message to a target. It returns nil only when the message was taken, and ErrGone
	// when the target wants no more.
	Send(ctx context.Context, id string, m Message) error
	// Told stores that a target knows what waits up to a place in the log.
	Told(ctx context.Context, id string, pos int64) error
	// Forget removes a target, also one that is not there any more.
	Forget(ctx context.Context, id string) error
}

// ErrGone is returned by a Channel when a target wants no more messages.
var ErrGone = errors.New("the target wants no more notifications")

const (
	// gather is the time between two messages to a target. What comes in between is in one.
	gather = time.Minute
	// Between two tries, the time doubles from the first of these to the second.
	again, atMost = time.Minute, time.Hour
)

// Notifier sends through one channel. Each channel has its own, so that none waits for another.
type Notifier struct {
	store   *store.Store
	clock   clock.Clock
	logger  *slog.Logger
	channel Channel

	sent map[string]*history // by the target's ID
}

// history is what Run keeps about a target. A Hub that starts again knows nothing of it.
type history struct {
	next  time.Time // before that, nothing is sent
	tries int       // that failed, one after the other
	told  int64     // the place in the log of the last one that was sent, also when it is not stored
}

// New makes a Notifier for a channel.
func New(db *store.Store, c clock.Clock, logger *slog.Logger, channel Channel) *Notifier {
	return &Notifier{store: db, clock: c, logger: logger.With("channel", channel.Name()), channel: channel, sent: map[string]*history{}}
}

// now is the time of day. Without the clock that stands still while the machine sleeps, because
// the Hub waits for a time of day too.
func (n *Notifier) now() time.Time { return n.clock.Now().Round(0) }

// Run sends until ctx ends.
func (n *Notifier) Run(ctx context.Context) {
	for {
		changed := n.store.Changed() // before the pass, so that it misses nothing
		var due <-chan time.Time
		if next := n.pass(ctx); !next.IsZero() {
			due = n.clock.At(next)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-due:
		}
	}
}

// pass sends what is due, and returns when the next one is, or the zero time.
func (n *Notifier) pass(ctx context.Context) (next time.Time) {
	targets, err := n.channel.Targets(ctx)
	if err != nil {
		return n.unread(ctx, err)
	}
	known := n.sent
	n.sent = map[string]*history{}
	// For all of them first: what was sent must not be forgotten when a read below fails.
	for _, t := range targets {
		if n.sent[t.ID] = known[t.ID]; n.sent[t.ID] == nil {
			n.sent[t.ID] = &history{}
		}
	}
	for i, t := range targets {
		// All is read anew for each, because the one before can have taken long.
		if i > 0 {
			if targets, err = n.channel.Targets(ctx); err != nil {
				return n.unread(ctx, err)
			}
			at := slices.IndexFunc(targets, func(now Target) bool { return now.ID == t.ID })
			if at < 0 {
				next = earlier(next, n.now().Add(again)) // another one can have taken its place
				continue
			}
			t = targets[at]
		}
		waiting, pos, err := n.store.WaitingForOwner(ctx)
		if err != nil {
			return n.unread(ctx, err)
		}
		next = earlier(next, n.tell(ctx, t, waiting, pos))
	}
	return next
}

// earlier returns the earlier of two times. The zero time stands for never.
func earlier(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

func (n *Notifier) unread(ctx context.Context, err error) (next time.Time) {
	if ctx.Err() == nil {
		n.logger.Error("what waits for the owner cannot be read", "error", err)
	}
	return n.now().Add(again)
}

// tell sends to one target what is new to it, and returns when to look again, or the zero time.
// pos is the end of the log that waiting is from.
func (n *Notifier) tell(ctx context.Context, t Target, waiting []store.ForOwner, pos int64) (next time.Time) {
	h := n.sent[t.ID]
	var fresh []store.ForOwner
	for _, d := range waiting {
		if d.Since > max(t.Pos, h.told) {
			fresh = append(fresh, d)
		}
	}
	switch {
	case len(fresh) == 0 && h.told <= t.Pos:
		return next
	case n.now().Before(h.next):
		return h.next
	}
	var err error
	if len(fresh) > 0 {
		if err = n.channel.Send(ctx, t.ID, Text(fresh, len(waiting))); err == nil {
			h.tries, h.next, h.told = 0, n.now().Add(gather), pos
		}
	}
	if err == nil {
		// When this fails, only this is done again, and not the notification.
		if err = n.channel.Told(ctx, t.ID, h.told); err == nil {
			return next
		}
	}
	if ctx.Err() != nil {
		return next
	}
	if errors.Is(err, ErrGone) {
		n.logger.Info("a target wants no more notifications", "target", t.Name)
		if err = n.channel.Forget(ctx, t.ID); err == nil {
			return n.now().Add(again) // another one can have taken its place
		}
	}
	wait := min(again<<min(h.tries, 10), atMost)
	h.tries++
	h.next = n.now().Add(wait)
	n.logger.Warn("a notification was not sent, or the Hub could not store that it was", "target", t.Name, "error", err, "next", wait)
	return h.next
}

// Text says what has started to wait, and how many wait in all.
func Text(fresh []store.ForOwner, count int) Message {
	headline := func(d store.ForOwner) string {
		what := "Stopped"
		if d.Status.State == events.DeliveryStateStateReady {
			what = "Ready"
		}
		return what + ": " + cleantext.Line(d.Title, 120)
	}
	if len(fresh) == 1 {
		d := fresh[0]
		body := fmt.Sprintf("%s#%d", d.Repo, int(d.Issue))
		if d.Status.State != events.DeliveryStateStateReady && d.Status.Reason != nil {
			body += "\n" + cleantext.Line(*d.Status.Reason, 300)
		}
		return Message{Title: headline(d), Body: body, Page: "#delivery/" + string(d.ID), Tag: string(d.ID), Count: count}
	}
	const shown = 4
	var lines []string
	for _, d := range fresh[:min(len(fresh), shown)] {
		lines = append(lines, headline(d))
	}
	if more := len(fresh) - shown; more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", more))
	}
	return Message{Title: fmt.Sprintf("%d deliveries need you", len(fresh)), Body: strings.Join(lines, "\n"), Page: "#", Tag: "several", Count: count}
}
