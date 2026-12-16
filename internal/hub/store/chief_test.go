package store_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

type chiefs struct {
	*testing.T
	*store.Store
	now  *clock.Fake
	path string
}

func newChiefs(t *testing.T) chiefs {
	now := clock.NewFake(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	path := filepath.Join(t.TempDir(), "hub.db")
	c := chiefs{t, openAt(t, path, now), now, path}
	for _, name := range []string{"a", "b"} {
		if err := c.AddToken(ctx, store.Token{ID: name, Kind: "runner", Name: name, Hash: []byte(name)}, &store.Trust{Isolation: "sandbox", Chief: true}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (c chiefs) id() string {
	return ulid.MustNew(ulid.Timestamp(c.now.Now()), ulid.DefaultEntropy()).String()
}

func (c chiefs) ask(question string) store.ChiefTurn {
	c.Helper()
	turn, err := c.AskChief(ctx, c.id(), "phone", question, false)
	if err != nil {
		c.Fatal(err)
	}
	return turn
}

func (c chiefs) take(id, runner string) store.ChiefTurn {
	c.Helper()
	turn, ok, err := c.TakeChief(ctx, id, runner, "sonnet", store.ChiefRefs{})
	if err != nil || !ok {
		c.Fatalf("%s does not get the turn: %v", runner, err)
	}
	return turn
}

func (c chiefs) say(runner, run, text string) bool {
	c.Helper()
	goOn, err := c.SayChief(ctx, runner, run, text, nil)
	if err != nil {
		c.Fatal(err)
	}
	return goOn
}

// is compares the newest turn: its state, its answer and a part of its reason.
func (c chiefs) is(state, answer, reason string) store.ChiefTurn {
	c.Helper()
	all, err := c.ChiefTurns(ctx, 1)
	if err != nil || len(all) != 1 {
		c.Fatalf("%v, %v", all, err)
	}
	if t := all[0]; string(t.State) != state || t.Answer != answer || !strings.Contains(t.Reason, reason) || (reason == "") != (t.Reason == "") {
		c.Fatalf("%+v, want %s, %q because of %q", t, state, answer, reason)
	}
	return all[0]
}

// A page can send a question as often as it wants, and only one is open at a time.
func TestAskTheChiefOnce(t *testing.T) {
	c := newChiefs(t)
	first := c.ask("What needs me?")
	again, err := c.AskChief(ctx, first.ID, "phone", "What needs me?", false)
	if err != nil || !reflect.DeepEqual(again, first) {
		t.Errorf("the same question again: %+v, %v", again, err)
	}
	for name, tc := range map[string]struct {
		id, question string
		want         error
	}{
		"the id of another question": {first.ID, "And now?", store.ErrChiefOther},
		"while one is open":          {c.id(), "And now?", store.ErrChiefBusy},
		"an old one":                 {ulid.MustNew(ulid.Timestamp(c.now.Now().Add(-25*time.Hour)), ulid.DefaultEntropy()).String(), "And now?", store.ErrChiefTime},
	} {
		if _, err := c.AskChief(ctx, tc.id, "phone", tc.question, false); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if stopped, changed, err := c.StopChief(ctx, first.ID); err != nil || !changed || stopped.State != "stopped" {
		t.Errorf("%+v, %v", stopped, err)
	}
	if _, changed, err := c.StopChief(ctx, first.ID); err != nil || changed {
		t.Errorf("a second stop: %v, %v", changed, err)
	}
	c.ask("And now?")
	if _, _, err := c.StopChief(ctx, c.id()); !errors.Is(err, store.ErrNoTurn) {
		t.Errorf("%v", err)
	}
}

// Only the newest run of a turn that goes on can change it.
func TestALateWordChangesNothing(t *testing.T) {
	c := newChiefs(t)
	id := c.ask("What needs me?").ID
	one := c.take(id, "a")
	if _, ok, err := c.TakeChief(ctx, id, "b", "sonnet", store.ChiefRefs{}); ok || err != nil {
		t.Fatalf("two runners have it: %v", err)
	}
	c.now.Advance(2 * time.Second)
	if !c.say("a", one.RunID, "Two") || c.say("b", one.RunID, "No") {
		t.Error("the words of a run are from its runner, and only from it")
	}
	if got := c.is("running", "Two", ""); got.First.Sub(got.At) != 2*time.Second {
		t.Errorf("the first words came at %s", got.First)
	}

	c.now.Advance(store.ChiefPatience)
	c.is("waiting", "", "")
	two := c.take(id, "b")
	late := func(when string) {
		t.Helper()
		if c.say("a", one.RunID, "Late") {
			t.Errorf("the older run goes on %s", when)
		}
		if _, ok, err := c.EndChief(ctx, "a", one.RunID, store.ChiefEnd{Text: "Late"}); ok || err != nil {
			t.Errorf("the older run ends the turn %s: %v", when, err)
		}
	}
	late("while another one runs")
	if _, ok, err := c.EndChief(ctx, "a", two.RunID, store.ChiefEnd{Text: "No"}); ok || err != nil {
		t.Errorf("a runner ends the run of another one: %v", err)
	}
	c.is("running", "", "")
	if _, ok, err := c.EndChief(ctx, "b", two.RunID, store.ChiefEnd{Text: "Two need you", Usage: events.Usage{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4}}); !ok || err != nil {
		t.Fatal(err)
	}
	late("after the end")
	if c.say("b", two.RunID, "More") {
		t.Error("a run goes on after its end")
	}
	if got := c.is("done", "Two need you", ""); got.Input != 1 || got.Output != 2 || got.CacheRead != 3 || got.CacheWrite != 4 || got.Ended.IsZero() {
		t.Errorf("%+v", got)
	}

	// After a stop the text stays, and the run is over.
	turn := c.take(c.ask("And now?").ID, "a")
	c.say("a", turn.RunID, "So far")
	if _, _, err := c.StopChief(ctx, turn.ID); err != nil {
		t.Fatal(err)
	}
	if c.say("a", turn.RunID, "So far and more") {
		t.Error("it goes on after a stop")
	}
	c.is("stopped", "So far", "")
}

// Every question ends, whatever happens to its runners.
func TestAQuestionEnds(t *testing.T) {
	c := newChiefs(t)
	began := c.ask("Is anybody there?").At
	c.now.Advance(store.ChiefPatience - time.Millisecond)
	c.is("waiting", "", "")
	c.now.Advance(26 * time.Hour) // nobody has looked, and that does not matter
	if got := c.is("failed", "", "No runner"); got.Ended.Sub(began) != store.ChiefPatience {
		t.Errorf("it ended after %s", got.Ended.Sub(began))
	}

	id := c.ask("Who is lost?").ID
	c.take(id, "a")
	c.now.Advance(store.ChiefPatience)
	c.say("b", c.take(id, "b").RunID, "So")
	c.now.Advance(store.ChiefPatience)
	c.is("failed", "So", "lost twice")

	// One runner had it, and then nobody looked for a while, or the clock was wrong.
	c.take(c.ask("Who comes after it?").ID, "a")
	c.now.Advance(26 * time.Hour)
	c.is("failed", "", "The runner was lost, and no other")

	// A runner that starts again asks for what it had.
	id = c.ask("Who starts again?").ID
	one := c.take(id, "a")
	if two := c.take(id, "a"); two.RunID == one.RunID || c.say("a", one.RunID, "x") || !c.say("a", two.RunID, "y") {
		t.Error("the second run is not the one that counts")
	}
	if _, ok, err := c.TakeChief(ctx, id, "a", "sonnet", store.ChiefRefs{}); ok || err != nil {
		t.Errorf("a third run: %v", err)
	}
	c.is("failed", "y", "lost twice")

	turn := c.take(c.ask("Who takes too long?").ID, "a")
	for c.say("a", turn.RunID, "On") {
		c.now.Advance(5 * time.Second)
	}
	if got := c.is("failed", "On", "longer than 3 minutes"); got.Ended.Sub(got.At) != store.ChiefRunTime {
		t.Errorf("it ended after %s", got.Ended.Sub(got.At))
	}
}

// A runner whose token was revoked gets no question and changes no answer, also with a request that was
// open before.
func TestARevokedRunner(t *testing.T) {
	c := newChiefs(t)
	turn := c.take(c.ask("What needs me?").ID, "a")
	c.say("a", turn.RunID, "Two")
	if err := c.Revoke(ctx, "runner", "a"); err != nil {
		t.Fatal(err)
	}
	if c.say("a", turn.RunID, "No") {
		t.Error("its run goes on")
	}
	if _, ok, err := c.EndChief(ctx, "a", turn.RunID, store.ChiefEnd{Text: "No"}); ok || err != nil {
		t.Errorf("it ends the turn: %v", err)
	}
	if _, ok, err := c.TakeChief(ctx, turn.ID, "a", "sonnet", store.ChiefRefs{}); ok || !errors.Is(err, store.ErrNoToken) {
		t.Errorf("it gets its turn again: %t, %v", ok, err)
	}
	c.is("running", "Two", "")
	c.now.Advance(store.ChiefPatience)
	c.is("waiting", "", "")
	if _, ok, err := c.TakeChief(ctx, turn.ID, "a", "sonnet", store.ChiefRefs{}); ok || !errors.Is(err, store.ErrNoToken) {
		t.Errorf("it gets a turn that waits: %t, %v", ok, err)
	}
	c.take(turn.ID, "b")
}

// A Hub that was down gives a run the time to come back.
func TestAChiefOutlivesTheHub(t *testing.T) {
	c := newChiefs(t)
	turn := c.take(c.ask("What needs me?").ID, "a")
	c.now.Advance(time.Hour)
	if err := c.ExtendChief(ctx); err != nil {
		t.Fatal(err)
	}
	if !c.say("a", turn.RunID, "Two") {
		t.Error("the run is over")
	}
	c.now.Advance(store.ChiefPatience)
	c.is("failed", "Two", "longer than 3 minutes")
}

// A plan that is used up stops questions and the tasks of Claude Code, and nothing else.
func TestALimitOfTheChief(t *testing.T) {
	c := newChiefs(t)
	turn := c.take(c.ask("What needs me?").ID, "a")
	if _, ok, err := c.EndChief(ctx, "a", turn.RunID, store.ChiefEnd{Text: "Tw", Reason: "429", Limited: time.Hour}); !ok || err != nil {
		t.Fatal(err)
	}
	until := c.now.Now().Add(time.Hour)
	if got := c.is("failed", "Tw", "reached its limit"); !got.Retry.Equal(until) {
		t.Errorf("%+v", got)
	}
	if pauses, err := c.Pauses(ctx); err != nil || len(pauses) != 1 || !pauses["claude"].Equal(until) {
		t.Errorf("%v, %v", pauses, err)
	}
	c.now.Advance(time.Minute)
	if got := c.ask("And now?"); got.State != "failed" || !got.Retry.Equal(until) || got.Ended.IsZero() {
		t.Errorf("a question in the pause: %+v", got)
	}
	c.now.Advance(time.Hour)
	if got := c.ask("And now?"); got.State != "waiting" {
		t.Errorf("a question after it: %+v", got)
	}
}

// A turn goes after 90 whole days that were counted, and not because of what the clock says.
func TestOldTurnsGo(t *testing.T) {
	c := newChiefs(t)
	day := func() int64 {
		t.Helper()
		n, err := c.ChiefDay(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if due, err := c.NextChiefDay(ctx); err != nil || !due.IsZero() {
		t.Errorf("%s, %v", due, err)
	}
	old := c.ask("Old?")
	day() // it is open, so this day does not count for it
	if _, _, err := c.StopChief(ctx, old.ID); err != nil {
		t.Fatal(err)
	}
	c.now.Advance(1000 * 24 * time.Hour)
	for range store.ChiefDays { // the first can begin right after the turn
		if day() != 0 {
			t.Fatal("it goes too early")
		}
	}
	young := c.ask("Young?")
	if day() != 1 {
		t.Error("it stays")
	}
	if all, err := c.ChiefTurns(ctx, 10); err != nil || len(all) != 1 || all[0].ID != young.ID {
		t.Errorf("%+v, %v", all, err)
	}
	if due, err := c.NextChiefDay(ctx); err != nil || !due.Equal(c.now.Now().Add(24*time.Hour)) {
		t.Errorf("%s, %v", due, err)
	}
	// Whatever a later program asks for, the database does not let a younger one go.
	db, err := sql.Open("sqlite", c.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	if _, err := db.ExecContext(ctx, "DELETE FROM chief_turns"); err == nil || !strings.Contains(err.Error(), "kept for 90 days") {
		t.Errorf("%v", err)
	}
}

// An order goes with its turn, and not before. The places that it gave stay.
func TestAnOldOrderGoes(t *testing.T) {
	c := newChiefs(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, _, err := c.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", "")
	check(err)
	var ids []string
	for issue := range 2 {
		d, _, err := c.Admit(ctx, store.Approval{Key: strconv.Itoa(issue), By: "me", Project: "web", Repo: "acme/web", Issue: issue + 1, Title: "T"}, c.now.Now().Add(time.Hour))
		check(err)
		ids = append([]string{d.ID}, ids...)
	}
	run := c.take(c.ask("The second one first.").ID, "a")
	if changed, goOn, err := c.OrderChief(ctx, "a", run.RunID, ids); err != nil || !changed || !goOn {
		t.Fatalf("%t, %t, %v", changed, goOn, err)
	}
	if _, goOn, err := c.OrderChief(ctx, "b", run.RunID, ids); err != nil || goOn {
		t.Errorf("another runner: %t, %v", goOn, err)
	}
	_, _, err = c.StopChief(ctx, run.ID)
	check(err)
	for day := range store.ChiefDays + 1 {
		if all, err := c.ChiefOrders(ctx, 10); err != nil || len(all) != 1 {
			t.Fatalf("day %d: %+v, %v", day, all, err)
		}
		_, err := c.ChiefDay(ctx)
		check(err)
	}
	if all, err := c.ChiefOrders(ctx, 10); err != nil || len(all) != 0 {
		t.Errorf("%+v, %v", all, err)
	}
	if open, err := c.OpenDeliveries(ctx); err != nil || len(open) != 2 || open[0].ID != ids[0] {
		t.Errorf("%+v, %v", open, err)
	}
}
