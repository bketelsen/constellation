package hub_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

// moving starts a delivery of an issue, which then waits for an event.
func (a *asked) moving(issue int) store.Delivery {
	a.t.Helper()
	d, _, err := a.db.Admit(context.Background(), store.Approval{Key: strconv.Itoa(issue), By: "ann", Project: "web", Repo: "acme/web", Issue: issue, Title: "Moves"}, a.clock.Now().Add(time.Hour))
	a.ok(err)
	return d
}

// movingNow returns the deliveries of "Moving" in the order of the home page.
func (a *asked) movingNow() (ids []string) {
	a.t.Helper()
	for _, d := range a.home().Deliveries {
		if w := d.Status.WaitsFor; w != events.DeliveryStateWaitsForNothing && w != events.DeliveryStateWaitsForOwner {
			ids = append(ids, string(d.ID))
		}
	}
	return ids
}

func (a *asked) home() (h api.Home) {
	a.t.Helper()
	if status := a.page(http.MethodGet, "/v1/home", "", &h); status != http.StatusOK {
		a.t.Fatalf("status %d", status)
	}
	return h
}

func (a *asked) oldOrder(turn string) int {
	a.t.Helper()
	return a.page(http.MethodPost, "/v1/chief/turns/"+turn+"/old-order", `{"changeId":"`+a.newID()+`"}`, new(api.ChiefOrder))
}

// save moves a delivery on, as the engine does.
func (a *asked) save(d *store.Delivery, state events.DeliveryStateState, waitsFor events.DeliveryStateWaitsFor, reason string) {
	a.t.Helper()
	a.clock.Advance(time.Second)
	d.State, d.WaitsFor, d.Reason, d.Until, d.Resume = state, waitsFor, reason, time.Time{}, ""
	switch waitsFor {
	case events.DeliveryStateWaitsForEvent:
		d.Until = a.clock.Now().Add(time.Hour)
	case events.DeliveryStateWaitsForOwner:
		d.Resume = events.DeliveryStateStateCoding
	}
	saved, err := a.db.SaveDelivery(context.Background(), store.DeliveryChange{Delivery: *d})
	a.ok(err)
	*d = saved
}

// A start is for an issue of one repository. The project can get another one, where the issue with this number has a delivery.
func TestAStartKeepsItsRepository(t *testing.T) {
	a, _, run, _ := startReading(t)
	a.call(run, "offer_start", `{"project":"web","number":8}`)
	a.say(string(run), "Here")
	a.done(string(run), `"status":"done","text":"Tap it."`)
	for _, d := range a.home().Deliveries {
		if d.Status.WaitsFor != events.DeliveryStateWaitsForNothing {
			open, err := a.db.Delivery(context.Background(), string(d.ID))
			a.ok(err)
			a.save(&open, events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "")
		}
	}
	p, err := a.db.Project(context.Background(), "web", 0)
	a.ok(err)
	p.Spec.Repo = "https://github.com/acme/new"
	_, _, err = a.db.ApplyProject(context.Background(), p.Spec, "ann", "")
	a.ok(err)
	_, _, err = a.db.Admit(context.Background(), store.Approval{Key: "other", By: "ann", Project: "web", Repo: "acme/new", Issue: 8, Title: "Other"}, a.clock.Now().Add(time.Hour))
	a.ok(err)
	if got := a.chief().Turns[0].Offers[0]; !got.Open || got.Delivery != nil || *got.Repo != "acme/web" {
		t.Errorf("the card has the delivery of another repository: %+v", got)
	}
}

// The page gets a card only when the answer is there and the runner has got what the tool said. The card has its
// button only as long as the change fits, also when it was made elsewhere.
func TestOffersOfTheChief(t *testing.T) {
	a, stopped, run, _ := startReading(t)
	goes := a.moving(12)
	offers := func() []api.ChiefOffer { return a.chief().Turns[0].Offers }
	a.call(run, "offer_start", `{"project":"web","number":8}`)
	a.call(run, "offer_change", `{"delivery":"[[delivery/`+stopped.ID+`]]","change":"cancel"}`)
	a.call(run, "offer_change", `{"delivery":"`+goes.ID+`","change":"cancel"}`)
	a.call(run, "offer_change", `{"delivery":"`+stopped.ID+`","change":"retry","note":" Use the other menu. "}`) // in place of the cancel
	a.callAs(run, 99, "offer_start", `{"project":"web","number":9}`)                                             // the runner does not get the answer
	a.say(string(run), "I have prepared")
	if got := offers(); len(got) != 0 {
		t.Errorf("before the end: %+v", got)
	}
	a.done(string(run), `"status":"done","text":"Tap what you want."`)
	got := offers()
	if len(got) != 3 || got[0].Kind != "start" || *got[0].Project != "web" || *got[0].Number != 8 || got[0].Delivery != nil || !got[0].Open ||
		got[1].Kind != "cancel" || string(*got[1].Delivery) != goes.ID || !got[1].Open ||
		got[2].Kind != "retry" || string(*got[2].Delivery) != stopped.ID || *got[2].Note != "Use the other menu." || !got[2].Open {
		t.Fatalf("%+v", got)
	}
	if c := a.chief(); len(c.Deliveries) != 2 {
		t.Errorf("the cards miss their records: %+v", c.Deliveries)
	}

	// The same changes, made elsewhere.
	started := a.moving(8)
	if got := offers(); got[0].Open || string(*got[0].Delivery) != started.ID {
		t.Errorf("after the start: %+v", got[0])
	}
	a.save(&started, events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "")
	if got := offers(); got[0].Open || string(*got[0].Delivery) != started.ID {
		t.Errorf("after the end of what was started: %+v", got[0])
	}
	a.save(&stopped, events.DeliveryStateStateChecking, events.DeliveryStateWaitsForEvent, "the checks")
	if got := offers(); got[2].Open {
		t.Errorf("after the retry: %+v", got[2])
	}
	a.save(&stopped, events.DeliveryStateStateNeedsOwner, events.DeliveryStateWaitsForOwner, "something else")
	if got := offers(); got[2].Open {
		t.Errorf("the note is for where it stopped before: %+v", got[2])
	}
	a.save(&goes, events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "")
	if got := offers(); got[1].Open {
		t.Errorf("after the cancel: %+v", got[1])
	}

	// The next run begins without any, and what fails has none.
	a.ask("And now?", "")
	run = a.nextWithTools().Run
	a.call(run, "offer_start", `{"project":"web","number":10}`)
	a.done(string(run), `"status":"failed","reason":"lost","text":"I have"`)
	if got := offers(); len(got) != 0 {
		t.Errorf("of a run that failed: %+v", got)
	}
}

// The card of a new issue has the words of the chief, and shows what has become of it on every page.
func TestTheChiefPreparesANewIssue(t *testing.T) {
	a, _, run, _ := startReading(t)
	for _, title := range []string{"Close the menu", "Another thing"} {
		a.call(run, "offer_issue", `{"project":"web","title":"`+title+`","text":"The first text."}`)
	}
	a.call(run, "offer_issue", `{"project":"web","title":" Close the menu","text":"It\u202e stays\r\nopen. "}`) // in place of the first one
	a.done(string(run), `"status":"done","text":"Tap it."`)
	turn := 0
	card := func() api.ChiefOffer {
		t.Helper()
		offers := a.chief().Turns[turn].Offers
		if len(offers) != 2 || *offers[0].Title != "Another thing" || *offers[0].ID == *offers[1].ID {
			t.Fatalf("%+v", offers)
		}
		return offers[1]
	}
	o := card()
	if o.Kind != "issue" || *o.Project != "web" || *o.Repo != "acme/web" || *o.Title != "Close the menu" || *o.Text != "It\\u202e stays\nopen." || !o.Open || o.Unsure != nil || o.Number != nil || o.Delivery != nil {
		t.Fatalf("%+v", o)
	}
	ctx := context.Background()
	ask := func() string {
		t.Helper()
		id := a.newID()
		a.ok(a.db.AskNewIssue(ctx, store.NewIssue{Change: store.Change{ID: id, Request: "x"}, Offer: string(*o.ID), Project: "web", Repo: "acme/web", Browser: "phone"}))
		return id
	}
	a.ok(a.db.EndNewIssue(ctx, ask(), 0, "GitHub refuses it"))
	if got := card(); !got.Open || got.Unsure != nil {
		t.Errorf("after GitHub has refused it: %+v", got)
	}
	draft := func(state string) {
		t.Helper()
		a.ask("And now?", "")
		next := a.nextWithTools()
		if !strings.Contains(next.Prompt, `open.","state":"`+state+`"}]`) {
			t.Errorf("the chief does not hear that its draft is %q: %s", state, next.Prompt)
		}
		a.done(string(next.Run), `"status":"failed","reason":"lost","text":""`)
		turn++
	}
	draft("GitHub refused to open it")
	id := ask()
	if got := card(); got.Open || got.Unsure != nil {
		t.Errorf("while the Hub asks: %+v", got)
	}
	// The next question has the draft in its conversation.
	a.ask("Make it shorter.", "")
	next := a.nextWithTools()
	for _, want := range []string{`"newIssues":[{"project":"web","title":"Another thing","text":"The first text.","state":"not tapped"},`, `stays\nopen.","state":"nobody knows yet whether GitHub has opened it"}]`} {
		if !strings.Contains(next.Prompt, want) {
			t.Errorf("no %s in %s", want, next.Prompt)
		}
	}
	a.done(string(next.Run), `"status":"failed","reason":"lost","text":""`)
	turn++
	a.clock.Advance(time.Minute)
	if got := card(); !got.Open || got.Unsure == nil || !*got.Unsure {
		t.Errorf("when nobody knows: %+v", got)
	}
	a.ok(a.db.EndNewIssue(ctx, id, 21, ""))
	if got := card(); got.Open || got.Unsure != nil || *got.Number != 21 || got.Delivery != nil {
		t.Errorf("when it is there: %+v", got)
	}
	draft("opened")
	// The project had another repository for a while, which has an issue with the same number.
	old := a.newID()
	a.ok(a.db.AskNewIssue(ctx, store.NewIssue{Change: store.Change{ID: old, Request: "x"}, Offer: string(*a.chief().Turns[turn].Offers[0].ID), Project: "web", Repo: "acme/old", Browser: "phone"}))
	a.ok(a.db.EndNewIssue(ctx, old, 21, ""))
	d := a.moving(21)
	if got := a.chief().Turns[turn].Offers[0]; *got.Number != 21 || got.Delivery != nil {
		t.Errorf("the card has the delivery of another repository: %+v", got)
	}
	if got := card(); got.Open || *got.Number != 21 || string(*got.Delivery) != d.ID {
		t.Errorf("after the start: %+v", got)
	}
}

// The order changes once for a question, the owner sees it on both pages, and a tap puts exactly the old one back.
func TestTheOrderOfTheChief(t *testing.T) {
	a, _, run, _ := startReading(t)
	one, two, three := a.moving(11).ID, a.moving(12).ID, a.moving(13).ID
	is := func(when string, want ...string) {
		t.Helper()
		if got := a.movingNow(); !slices.Equal(got, want) {
			t.Errorf("%s: the order is %v, not %v", when, got, want)
		}
	}
	if r, _ := a.call(run, "order", `{"deliveries":["`+one+`"]}`); r.Failed || a.home().ChiefOrder != nil {
		t.Errorf("what comes first already: %+v", r)
	}
	// The answer is lost, and the runner sends the call again.
	for range 2 {
		if r, _ := a.callAs(run, 50, "order", `{"deliveries":["delivery/`+three+`","`+two+`"]}`); r.Failed {
			t.Errorf("%+v", r)
		}
	}
	is("after the order", three, two, one)
	turn := a.chief().Turns[0]
	if o := turn.Order; o == nil || o.Turn != turn.ID || !o.Undo || o.UndoneAt != nil || len(o.Deliveries) != 2 || string(o.Deliveries[0]) != three {
		t.Fatalf("%+v", o)
	}
	if o := a.home().ChiefOrder; o == nil || o.Turn != turn.ID {
		t.Errorf("the home page: %+v", o)
	}
	four := a.moving(14).ID // stays at the end
	if status := a.page(http.MethodPost, "/v1/chief/turns/"+string(turn.ID)+"/old-order", `{}`, new(api.ChiefOrder)); status != http.StatusBadRequest {
		t.Errorf("without an id: status %d", status)
	}
	for range 2 { // the second one is from another page, or the answer was lost
		if status := a.oldOrder(string(turn.ID)); status != http.StatusOK {
			t.Errorf("status %d", status)
		}
	}
	is("after the button", one, two, three, four)
	if o := a.chief().Turns[0].Order; o.Undo || o.UndoneAt == nil || a.home().ChiefOrder != nil {
		t.Errorf("%+v", o)
	}
	if status := a.oldOrder(a.newID()); status != http.StatusConflict {
		t.Errorf("a turn without an order: status %d", status)
	}
	a.done(string(run), `"status":"done","text":"ok"`)

	// Once somebody has changed it since, or after a day, the old order stays away.
	again := func(ids string) string {
		t.Helper()
		turn := a.ask("Another order", "")
		run := a.nextWithTools().Run
		if r, _ := a.call(run, "order", `{"deliveries":[`+ids+`]}`); r.Failed {
			t.Errorf("%+v", r)
		}
		a.done(string(run), `"status":"done","text":"ok"`)
		return string(turn.ID)
	}
	older := again(`"` + two + `"`)
	newer := again(`"` + three + `"`)
	if c := a.chief(); !c.Turns[0].Order.Undo || c.Turns[1].Order.Undo || string(a.home().ChiefOrder.Turn) != newer {
		t.Errorf("%+v, %+v", c.Turns[0].Order, c.Turns[1].Order)
	}
	if status := a.oldOrder(older); status != http.StatusConflict {
		t.Errorf("the older one: status %d", status)
	}
	a.oldOrder(newer)
	if status := a.oldOrder(older); status != http.StatusConflict {
		t.Errorf("the older one, after the newer: status %d", status)
	}
	is("after the newer", two, one, three, four)
	// What was put before it has ended, so the places are those that the chief gave. The order was changed all the same.
	covered, five := again(`"`+three+`"`), a.moving(15)
	again(`"` + five.ID + `"`)
	a.save(&five, events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "")
	if status := a.oldOrder(covered); status != http.StatusConflict || a.home().ChiefOrder != nil {
		t.Errorf("after the end of what came before it: status %d", status)
	}
	first, six := again(`"`+one+`"`), a.moving(16)
	a.ok(a.db.MoveFirst(context.Background(), six.ID, store.Change{}))
	a.save(&six, events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "")
	if status := a.oldOrder(first); status != http.StatusConflict || a.home().ChiefOrder != nil {
		t.Errorf("after the end of what the owner put before it: status %d", status)
	}
	is("after all of these", one, three, two, four)
	moved := again(`"` + four + `"`)
	a.ok(a.db.MoveFirst(context.Background(), one, store.Change{}))
	if status := a.oldOrder(moved); status != http.StatusConflict {
		t.Errorf("after the owner's own: status %d", status)
	}
	is("after the owner's own", one, four, three, two)
	late := again(`"` + two + `"`)
	a.clock.Advance(24 * time.Hour)
	if status := a.oldOrder(late); status != http.StatusConflict || a.home().ChiefOrder != nil {
		t.Errorf("after a day: status %d", status)
	}
}
