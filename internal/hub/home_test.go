package hub_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

// The home page gets all that it shows in one answer.
func TestHome(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	home := func() (h api.Home) {
		t.Helper()
		status, answer := f.request(http.MethodGet, "/v1/home", client, "")
		if status != http.StatusOK {
			t.Fatalf("status %d: %s", status, answer)
		}
		f.ok(wire.API.Decode([]byte(answer), &h))
		return h
	}
	if h := home(); !h.At.Equal(f.clock.Now()) || len(h.Deliveries) != 0 || h.MovesDeliveries || h.Runners != 0 || h.Drain.On || h.Drain.Running != 0 {
		t.Errorf("at the start: %+v", h)
	}

	f.hub.Deliveries = &engine{}
	d := f.admit("Title", "why")
	m := f.connected("a", 1)
	m.accept(f.create(spec("acme", "other")))
	f.drain(http.MethodPost, client, `{"reason":"update"}`, http.StatusOK)
	f.clock.Advance(time.Second)
	if h := home(); !h.At.Equal(f.clock.Now()) || len(h.Deliveries) != 1 || string(h.Deliveries[0].ID) != d.ID || !h.MovesDeliveries || h.Runners != 1 ||
		!h.Drain.On || *h.Drain.Reason != "update" || h.Drain.Running != 1 {
		t.Errorf("with work: %+v", h)
	}
	_ = m.ws.CloseNow()
	// The end of a connection stores no event that f.until could wait for.
	for deadline := time.Now().Add(patience); home().Runners != 0; {
		if time.Now().After(deadline) {
			t.Fatal("the Hub still counts a runner that is gone")
		}
	}
}

type pulls []delivery.RepoPulls

func (p pulls) Latest() []delivery.RepoPulls { return p }

// The other pull requests are those that no open delivery has.
func TestOtherPulls(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	home := func() (h api.Home) {
		t.Helper()
		_, answer := f.request(http.MethodGet, "/v1/home", client, "")
		f.ok(wire.API.Decode([]byte(answer), &h))
		return h
	}
	if h := home(); h.OtherPulls != nil {
		t.Errorf("without GitHub: %+v", h.OtherPulls)
	}
	f.hub.Pulls = pulls(nil)
	if h := home(); h.OtherPulls != nil {
		t.Errorf("before the first read: %+v", h.OtherPulls)
	}
	at := f.clock.Now()
	f.hub.Pulls = pulls{
		{Repo: "acme/api", Err: errors.New("down")},
		{Repo: "acme/web", At: at, More: true, Pulls: []delivery.OpenPull{
			{Number: 8, Title: "Made by a delivery", By: "robot[bot]", CreatedAt: at, Draft: true, Review: delivery.ReviewNeeded},
			{Number: 9, Title: "Other", By: "bob", CreatedAt: at, Review: delivery.ReviewApproved, Checks: delivery.ChecksPassed},
		}},
		{Project: "old", Err: errors.New("no spec")},
	}
	numbers := func() string {
		t.Helper()
		all := home().OtherPulls
		if len(all) != 3 || *all[0].Repo != "acme/api" || all[2].Repo != nil || *all[2].Project != "old" || *all[2].Error != "no spec" || all[0].At != nil || *all[0].Error != "down" || len(all[0].Pulls) != 0 || !all[1].At.Equal(at) || !all[1].More || all[1].Error != nil {
			t.Fatalf("%+v", all)
		}
		var found []string
		for _, p := range all[1].Pulls {
			found = append(found, fmt.Sprint(p.Number))
		}
		return strings.Join(found, " ")
	}
	if got := numbers(); got != "8 9" {
		t.Errorf("without a delivery: %s", got)
	}
	d := f.admit("Title", "why") // with the pull request 9, as far as it knows
	f.hub.Pulls.(pulls)[1].Pulls[0].Branch = delivery.Branch(d)
	if got := numbers(); got != "" {
		t.Errorf("with a delivery that does not know its new pull request: %s", got)
	}
	f.hub.Pulls.(pulls)[1].Pulls[0].Branch = ""
	save := func(state events.DeliveryStateState, waits events.DeliveryStateWaitsFor) {
		t.Helper()
		d.State, d.WaitsFor, d.Until, d.Reason, d.Pull, d.Head = state, waits, time.Time{}, "", 8, strings.Repeat("a", 40)
		if waits == events.DeliveryStateWaitsForOwner {
			d.Reason, d.Resume = "look", events.DeliveryStateStateCoding
		} else {
			d.Resume = ""
		}
		var err error
		d, err = f.db.SaveDelivery(context.Background(), store.DeliveryChange{Delivery: d})
		f.ok(err)
	}
	save(events.DeliveryStateStateNeedsOwner, events.DeliveryStateWaitsForOwner)
	if got := numbers(); got != "9" {
		t.Errorf("with an open delivery: %s", got)
	}
	// It has ended after GitHub was asked, so nobody knows whether the pull request is still open.
	save(events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing)
	if got := numbers(); got != "9" {
		t.Errorf("with a delivery that has just ended: %s", got)
	}
	// GitHub still has it open after that.
	at = f.clock.Now().Add(time.Second)
	f.hub.Pulls.(pulls)[1].At = at
	if got := numbers(); got != "8 9" {
		t.Errorf("with a cancelled delivery: %s", got)
	}
}

// The files of the app need no session, and only the addresses of the app have them.
func TestThePage(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	asPage := func(r *http.Request) { // such as from a link in another page
		r.Header.Del("Origin")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
	}
	for _, way := range []func(*http.Request){asPage, func(r *http.Request) { viaTailnet("bob@example.com")(r); asPage(r) }} {
		resp := f.fromPage(http.MethodGet, "/", "", way)
		// Without make web there is no app, and the Hub says so.
		if built := resp.StatusCode == http.StatusOK; !built && resp.StatusCode != http.StatusNotFound {
			t.Errorf("the page: %d", resp.StatusCode)
		}
		if policy := resp.Header.Get("Content-Security-Policy"); !strings.HasPrefix(policy, "default-src 'none'; script-src 'self';") {
			t.Errorf("the policy is %q", policy)
		}
	}
	elsewhere := func(r *http.Request) { r.Host = "evil.example" }
	for _, path := range []string{"/", "/app/app.js"} {
		if got := f.fromPage(http.MethodGet, path, "", elsewhere).StatusCode; got != http.StatusForbidden {
			t.Errorf("%s at another address: %d", path, got)
		}
	}
	for _, path := range []string{"/app/.gitignore", "/app/", "/other"} {
		if got := f.fromPage(http.MethodGet, path, "").StatusCode; got != http.StatusNotFound {
			t.Errorf("%s: %d", path, got)
		}
	}
}
