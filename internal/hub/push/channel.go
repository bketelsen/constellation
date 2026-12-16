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
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/notify"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

// patience is how long a push service may take for an answer.
const patience = 20 * time.Second

// ErrNotStored says that the push service took the first notification, and the Hub could not store
// the subscription.
var ErrNotStored = errors.New("the subscription is not stored")

// Channel is a notify.Channel for browsers. Its targets are their subscriptions.
type Channel struct {
	store  *store.Store
	clock  clock.Clock
	client *http.Client
	key    *ecdsa.PrivateKey
	public string
}

var _ notify.Channel = (*Channel)(nil)

// target is the ID of a subscription. The session is in it, so a browser that is paired anew is
// another target, also at the same address.
func target(s store.PushSubscription) string { return s.BrowserID + " " + s.Endpoint }

// New makes a Channel with the key that the store has. transport is how it reaches the push
// services, nil for the usual way.
func New(ctx context.Context, db *store.Store, c clock.Clock, transport http.RoundTripper) (*Channel, error) {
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
	return &Channel{store: db, clock: c, client: client, key: key, public: encode(public)}, nil
}

// Name implements notify.Channel.
func (*Channel) Name() string { return "browsers" }

// Targets implements notify.Channel.
func (c *Channel) Targets(ctx context.Context) (all []notify.Target, err error) {
	subscriptions, err := c.store.PushSubscriptions(ctx)
	for _, s := range subscriptions {
		all = append(all, notify.Target{ID: target(s), Name: s.Name, Pos: s.Pos})
	}
	return all, err
}

// Send implements notify.Channel. A browser whose session has ended wants no more.
func (c *Channel) Send(ctx context.Context, id string, m notify.Message) error {
	subscriptions, err := c.store.PushSubscriptions(ctx)
	if err != nil {
		return err
	}
	for _, s := range subscriptions {
		if target(s) == id {
			return c.send(ctx, s, m)
		}
	}
	return notify.ErrGone
}

// Told implements notify.Channel.
func (c *Channel) Told(ctx context.Context, id string, pos int64) error {
	browserID, endpoint, _ := strings.Cut(id, " ")
	return c.store.PushTold(ctx, browserID, endpoint, pos)
}

// Forget implements notify.Channel.
func (c *Channel) Forget(ctx context.Context, id string) error {
	browserID, endpoint, _ := strings.Cut(id, " ")
	return c.store.Unsubscribe(ctx, browserID, endpoint)
}

// Key is the public key that a browser needs to turn notifications on.
func (c *Channel) Key() string { return c.public }

// Subscribe turns notifications on for a browser. It sends one to say so, and stores the
// subscription only when the push service has taken it: so the owner sees that it works.
func (c *Channel) Subscribe(ctx context.Context, s store.PushSubscription) error {
	if err := c.send(ctx, s, notify.Message{Title: "Notifications are on", Body: "One comes when a delivery is ready for you or has stopped.", Page: "#", Tag: "on"}); err != nil {
		return err
	}
	if err := c.store.Subscribe(ctx, s); err != nil {
		return fmt.Errorf("%w: %w", ErrNotStored, err)
	}
	return nil
}

func (c *Channel) send(ctx context.Context, s store.PushSubscription, m notify.Message) error {
	var text bytes.Buffer
	e := json.NewEncoder(&text)
	e.SetEscapeHTML(false) // it would make a < six times as long
	if err := e.Encode(api.PushMessage{Title: m.Title, Body: m.Body, To: m.Page, Tag: m.Tag, Count: m.Count}); err != nil {
		return err
	}
	if err := check(s); err != nil {
		return err
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return ErrService
	}
	proof, err := proof(c.key, u.Host, proofEnd(c.clock.Now()))
	if err != nil {
		return err
	}
	return send(ctx, c.client, proof, s, text.Bytes())
}

// proofEnd returns the time up to which a proof that is made now is good. Apple refuses a new proof
// for each message, and wants one to stay for an hour. So it is the same time for 12 hours, also
// after a restart, and the proof with it. It is 1 to 13 hours ahead; RFC 8292 allows a day.
func proofEnd(now time.Time) time.Time { return now.Truncate(12 * time.Hour).Add(13 * time.Hour) }
