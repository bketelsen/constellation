package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

const (
	// gather is the time between two notifications of a browser. What comes in between is in one.
	gather = time.Minute
	// Between two tries, the time doubles from the first of these to the second.
	again, atMost = time.Minute, time.Hour
	// patience is how long a push service may take for an answer.
	patience = 20 * time.Second
)

// Notifier tells the browsers that want to know when a delivery starts to wait for the owner.
type Notifier struct {
	store  *store.Store
	clock  clock.Clock
	logger *slog.Logger
	client *http.Client
	key    *ecdsa.PrivateKey
	public string

	sent map[string]*history // by endpoint, only for Run

	mu     sync.Mutex
	proofs map[string]shown // by the host of the service
}

// history is what Run keeps about a browser. A Hub that starts again knows nothing of it.
type history struct {
	next  time.Time // before that, nothing is sent
	tries int       // that failed, one after the other
	told  int64     // the place in the log of the last one that was sent, also when it is not stored
}

// shown is a proof of the Hub's key. Apple wants the same one for at least an hour.
type shown struct {
	proof string
	until time.Time
}

// proofAge is how long a proof is good. RFC 8292 allows a day, and the clocks may differ.
const proofAge = 12 * time.Hour

// New makes a Notifier with the key that the store has. transport is how it reaches the push
// services, nil for the usual way.
func New(ctx context.Context, db *store.Store, c clock.Clock, logger *slog.Logger, transport http.RoundTripper) (*Notifier, error) {
	fresh, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	raw, err := fresh.Bytes()
	if err != nil {
		return nil, err
	}
	if raw, err = db.PushKey(ctx, raw); err != nil {
		return nil, err
	}
	key, err := parseKey(raw)
	if err != nil {
		return nil, fmt.Errorf("the key for push services: %w", err)
	}
	public, err := key.PublicKey.Bytes()
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: patience, Transport: transport,
		// A redirect could lead to a host that is no push service.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Notifier{store: db, clock: c, logger: logger, client: client, key: key, public: encode(public), sent: map[string]*history{}, proofs: map[string]shown{}}, nil
}

// Key is the public key that a browser needs to turn notifications on.
func (n *Notifier) Key() string { return n.public }

// Subscribe turns notifications on for a browser. It sends one to say so, and stores the
// subscription only when the push service has taken it: so the owner sees that it works.
func (n *Notifier) Subscribe(ctx context.Context, s store.PushSubscription) error {
	if err := n.send(ctx, s, api.PushMessage{Title: "Notifications are on", Body: "One comes when a delivery is ready for you or has stopped.", To: "#", Tag: "on"}); err != nil {
		return err
	}
	return n.store.Subscribe(ctx, s)
}

func (n *Notifier) send(ctx context.Context, s store.PushSubscription, m api.PushMessage) error {
	var text bytes.Buffer
	e := json.NewEncoder(&text)
	e.SetEscapeHTML(false) // it would make a < six times as long
	if err := e.Encode(m); err != nil {
		return err
	}
	proof, err := n.proof(s)
	if err != nil {
		return err
	}
	return send(ctx, n.client, proof, s, text.Bytes())
}

// proof returns the proof for the service of a browser, the last one while it is good for long enough.
func (n *Notifier) proof(s store.PushSubscription) (string, error) {
	if err := check(s); err != nil {
		return "", err
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return "", err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	if p := n.proofs[u.Host]; now.Add(time.Hour).Before(p.until) && !p.until.After(now.Add(proofAge)) {
		return p.proof, nil
	}
	until := now.Add(proofAge)
	made, err := proof(n.key, u.Host, until)
	if err == nil {
		n.proofs[u.Host] = shown{made, until}
	}
	return made, err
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
	all, err := n.store.Notices(ctx)
	if err != nil {
		return n.unread(ctx, err)
	}
	known := n.sent
	n.sent = map[string]*history{}
	for i, s := range all.Subscriptions {
		h := known[s.Endpoint]
		if h == nil {
			h = &history{}
		}
		n.sent[s.Endpoint] = h
		now := all
		if i > 0 { // the one before can have taken long
			if now, err = n.store.Notices(ctx); err != nil {
				return n.unread(ctx, err)
			}
		}
		if due := n.tell(ctx, now, s.Endpoint, h); !due.IsZero() && (next.IsZero() || due.Before(next)) {
			next = due
		}
	}
	return next
}

func (n *Notifier) unread(ctx context.Context, err error) (next time.Time) {
	if ctx.Err() == nil {
		n.logger.Error("what waits for the owner cannot be read", "error", err)
	}
	return n.now().Add(again)
}

// tell sends to one browser what is new to it, and returns when to look again, or the zero time.
func (n *Notifier) tell(ctx context.Context, all store.Notices, endpoint string, h *history) (next time.Time) {
	i := slices.IndexFunc(all.Subscriptions, func(s store.PushSubscription) bool { return s.Endpoint == endpoint })
	if i < 0 {
		return next // it has ended
	}
	s := all.Subscriptions[i]
	var fresh []store.ForOwner
	for _, d := range all.Waiting {
		if d.Since > max(s.Pos, h.told) {
			fresh = append(fresh, d)
		}
	}
	switch {
	case len(fresh) == 0 && h.told <= s.Pos:
		return next
	case n.now().Before(h.next):
		return h.next
	}
	var err error
	if len(fresh) > 0 {
		if err = n.send(ctx, s, message(fresh, len(all.Waiting))); err == nil {
			h.tries, h.next, h.told = 0, n.now().Add(gather), all.Pos
		}
	}
	if err == nil {
		// When this fails, only this is done again, and not the notification.
		if err = n.store.Notified(ctx, s, h.told); err == nil {
			return next
		}
	}
	if ctx.Err() != nil {
		return next
	}
	if errors.Is(err, ErrGone) {
		n.logger.Info("a browser has ended its notifications", "browser", s.Name)
		if err = n.store.Unsubscribe(ctx, s.BrowserID, s.Endpoint); err == nil {
			return next
		}
	}
	wait := min(again<<min(h.tries, 10), atMost)
	h.tries++
	h.next = n.now().Add(wait)
	n.logger.Warn("a notification was not sent, or the Hub could not store that it was", "browser", s.Name, "error", err, "next", wait)
	return h.next
}

// message says what has started to wait, and how many wait in all.
func message(fresh []store.ForOwner, count int) api.PushMessage {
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
		return api.PushMessage{Title: headline(d), Body: body, To: "#delivery/" + string(d.ID), Tag: string(d.ID), Count: count}
	}
	const shown = 4
	var lines []string
	for _, d := range fresh[:min(len(fresh), shown)] {
		lines = append(lines, headline(d))
	}
	if more := len(fresh) - shown; more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", more))
	}
	return api.PushMessage{Title: fmt.Sprintf("%d deliveries need you", len(fresh)), Body: strings.Join(lines, "\n"), To: "#", Tag: "several", Count: count}
}
