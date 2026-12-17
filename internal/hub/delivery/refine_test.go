package delivery_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// put makes or changes an open issue at GitHub, and refine is a tap on "Refine" beside its text of now.
func (o *opener) put(i delivery.OpenIssue) {
	if o.gh.all == nil {
		o.gh.all = map[string]delivery.OpenIssue{}
	}
	i.Number = 7
	o.gh.all["acme/web#7"] = i
}

func (o *opener) refine() string {
	o.t.Helper()
	repo, shown, err := o.desk.Issue(ctx, "web", 7)
	o.ok(err)
	id, err := o.desk.Refine(ctx, delivery.Start{Project: "web", Number: 7, Digest: shown.Digest(repo), Browser: "phone", ChangeID: o.id()})
	o.ok(err)
	return id
}

// says lets the agent end its round, with questions or a draft.
func (o *opener) says(r runner.StepResult) {
	o.t.Helper()
	r.Kind = runner.StepKindRefine
	o.agents = func(int, runner.Step) *runner.TaskDone { return returns(r) }
	if !o.work() {
		o.t.Fatal("no agent had work")
	}
}

func (o *opener) drafts(title, body string) { o.says(runner.StepResult{Title: &title, Body: &body}) }

func (o *opener) state(id string) api.RefinementState {
	o.t.Helper()
	r, err := o.db.Refinement(ctx, id)
	o.ok(err)
	state, _ := delivery.RoundState(r.Rounds[len(r.Rounds)-1])
	return state
}

func (o *opener) update(id, title, text string, start bool) delivery.Update {
	return delivery.Update{ID: id, Title: title, Text: text, Start: start, Browser: "phone", ChangeID: o.id()}
}

// An agent asks, the owner answers, it drafts, and the owner's tap changes the issue and starts exactly that.
func TestTheOwnerRefinesAnIssue(t *testing.T) {
	o := newOpener(t)
	o.put(delivery.OpenIssue{Title: "Menu", Body: "It stays open.", By: strings.ToUpper(owner)})
	id := o.refine()
	if again := o.refine(); again != id {
		t.Errorf("the same text is refined twice: %s and %s", id, again)
	}
	if err := o.desk.Answer(ctx, id, 1, "Too early.", o.id()); !errors.Is(err, store.ErrRefinementMoved) {
		t.Errorf("an answer while it works: %v", err)
	}
	o.says(runner.StepResult{Blocked: new("On a tap, or on Escape too?")})
	if got := o.state(id); got != api.RefinementStateAsks {
		t.Errorf("%s", got)
	}
	step := o.asked[0]
	if step.Kind != runner.StepKindRefine || string(step.DeliveryID) != id || step.Base != "trunk" || step.model != "steward" || !strings.Contains(step.prompt, "# Issue 7: Menu\n\nBy "+strings.ToUpper(owner)+".\n\nIt stays open.") ||
		strings.Contains(step.prompt, "stay below your text") {
		t.Errorf("%+v", step)
	}
	if err := o.desk.Answer(ctx, id, 1, " \n", o.id()); !errors.Is(err, delivery.ErrNoAnswer) {
		t.Errorf("no answer: %v", err)
	}
	change := o.id()
	o.ok(o.desk.Answer(ctx, id, 1, "Both.", change))
	o.ok(o.desk.Answer(ctx, id, 1, "Both.", change))
	if err := o.desk.Answer(ctx, id, 1, "Only a tap.", o.id()); !errors.Is(err, store.ErrRefinementMoved) {
		t.Errorf("another page answers the same question: %v", err)
	}
	o.drafts("Close the menu", "On a tap and on Escape.")
	if got := o.asked[1].prompt; len(o.asked) != 2 || !strings.Contains(got, "# You asked\n\nOn a tap, or on Escape too?\n\n# The owner says\n\nBoth.\n") {
		t.Errorf("%s", got)
	}
	if got := o.gh.all["acme/web#7"]; got.Title != "Menu" || o.gh.edits != 0 || len(o.open()) != 0 {
		t.Errorf("something changed before the tap: %+v", got)
	}
	u := o.update(id, " Close the menu ", "    On a tap and on Escape.\nNot by itself.\n", true)
	o.ok(o.desk.Update(ctx, u))
	o.ok(o.desk.Update(ctx, u))
	got := o.gh.all["acme/web#7"]
	if got.Title != "Close the menu" || got.Body != "    On a tap and on Escape.\nNot by itself." || o.gh.edits != 1 {
		t.Errorf("%+v after %d changes", got, o.gh.edits)
	}
	ids, err := o.db.DeliveriesToMove(ctx)
	o.ok(err)
	if len(ids) != 1 {
		t.Fatalf("%d deliveries", len(ids))
	}
	if a := o.get(ids[0]).Approval; a.Title != got.Title || a.Body != got.Body || a.By != owner || a.Issue != 7 {
		t.Errorf("%+v", a)
	}
	if err := o.desk.Update(ctx, o.update(id, "Again", "", false)); !errors.Is(err, store.ErrRefinementMoved) {
		t.Errorf("an update after the end: %v", err)
	}
}

// The words of somebody else stay below the new text, once, however often it is refined. Nobody else's are there.
func TestTheWordsOfSomebodyElseStay(t *testing.T) {
	const kept = "\n\n---\n\nWritten by bob before this was refined:\n\n> Menu **broken**\n>\n>     code"
	o := newOpener(t)
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Menu **broken**\r\n\r\n    code\r\n", By: "bob"})
	for _, text := range []string{"First.", "Second."} {
		id := o.refine()
		o.drafts("Close the menu", text)
		if got := o.asked[len(o.asked)-1].prompt; !strings.Contains(got, "Do not repeat or quote them") {
			t.Errorf("the agent does not hear that the words stay: %s", got)
		}
		o.ok(o.desk.Update(ctx, o.update(id, "Close the menu", text, false)))
		if got := o.gh.all["acme/web#7"].Body; got != text+kept {
			t.Errorf("%q", got)
		}
		if len(o.open()) != 0 {
			t.Error("it started")
		}
	}
	// Somebody changes the text above them, which makes it nobody's words.
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Third.\r\n" + strings.ReplaceAll(kept, "\n", "\r\n"), By: "bob"})
	if r, err := o.db.Refinement(ctx, o.refine()); err != nil || r.Keeps != kept {
		t.Errorf("%q, %v", r.Keeps, err)
	}
	// Somebody changes them, so nobody knows whose each word is.
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Second." + kept + " or not", By: "bob"})
	if r, err := o.db.Refinement(ctx, o.refine()); err != nil || !strings.HasPrefix(r.Keeps, "\n\n---\n\nThe text before this was refined again:\n\n> Second.\n>\n> ---\n") || strings.Count(r.Keeps, "Written by") != 1 {
		t.Errorf("%q, %v", r.Keeps, err)
	}
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Never mind.", By: "bob"})
	for _, i := range []struct {
		issue delivery.OpenIssue
		keeps bool
	}{{o.gh.all["acme/web#7"], true}, {delivery.OpenIssue{Title: "a", Body: "b", By: owner}, false}, {delivery.OpenIssue{Title: "a", Body: "c", By: "robot[bot]", Ours: true}, false},
		{delivery.OpenIssue{Title: "a", Body: " \n", By: "bob"}, false}} {
		o.put(i.issue)
		r, err := o.db.Refinement(ctx, o.refine())
		o.ok(err)
		if (r.Keeps != "") != i.keeps || strings.Contains(r.Keeps, "code") {
			t.Errorf("%+v keeps %q", i.issue, r.Keeps)
		}
	}
}

// The words of who has changed the text stay too, and nobody gets the words of somebody else as theirs.
func TestWhoHasChangedTheText(t *testing.T) {
	const robot = "robot[bot]"
	for _, c := range []struct {
		by, editedBy string
		ours         bool
		title        string
	}{
		{owner, "", false, ""}, {owner, strings.ToUpper(owner), false, ""}, {robot, robot, true, ""}, {robot, owner, true, ""},
		{"bob", "", false, "Written by bob before this was refined:"}, {"bob", "Bob", false, "Written by bob before this was refined:"},
		{"bob", owner, false, "The text before this was refined:"}, {owner, "bob", false, "The text before this was refined:"}, {robot, "bob", true, "The text before this was refined:"},
	} {
		o := newOpener(t)
		o.put(delivery.OpenIssue{Title: "Menu", Body: "Old.", By: c.by, EditedBy: c.editedBy, Ours: c.ours})
		want := ""
		if c.title != "" {
			want = "\n\n---\n\n" + c.title + "\n\n> Old."
		}
		if r, err := o.db.Refinement(ctx, o.refine()); err != nil || r.Keeps != want {
			t.Errorf("by %s, changed by %q: %q, %v", c.by, c.editedBy, r.Keeps, err)
		}
	}
}

// Nobody else's change is overwritten, and a lost answer of GitHub changes nothing twice.
func TestAnUpdateThatGetsLost(t *testing.T) {
	const mark = "\n\n<!-- constellation 01JF8Z5Y0Q4M3V7K2N6P9R1T3W -->"
	for name, c := range map[string]struct {
		edit  func(o *opener, edit func()) error
		after func(o *opener) // before the same request comes again
		first error
		again error
		body  string
		edits int
	}{
		"lost after it was made":               {func(_ *opener, edit func()) error { edit(); return errLost }, nil, delivery.ErrUnsure, nil, "New." + mark, 1},
		"lost before it was made":              {func(*opener, func()) error { return errLost }, nil, delivery.ErrUnsure, nil, "New." + mark, 2},
		"refused":                              {func(*opener, func()) error { return &delivery.Hindrance{Why: "no"} }, nil, &delivery.Hindrance{}, nil, "New." + mark, 2},
		"the Hub starts again":                 {func(_ *opener, edit func()) error { edit(); return errLost }, func(o *opener) { o.desk = &delivery.Desk{Engine: o.engine, GitHub: o.gh} }, delivery.ErrUnsure, nil, "New." + mark, 1},
		"somebody is faster":                   {func(*opener, func()) error { return errLost }, func(o *opener) { o.put(delivery.OpenIssue{Title: "Menu", Body: "Theirs.", By: owner}) }, delivery.ErrUnsure, delivery.ErrUpdateLost, "Theirs.", 1},
		"closed before it comes again":         {func(_ *opener, edit func()) error { edit(); return errLost }, func(o *opener) { delete(o.gh.all, "acme/web#7") }, delivery.ErrUnsure, delivery.ErrUpdateLost, "", 1},
		"refused, and then somebody is faster": {func(*opener, func()) error { return &delivery.Hindrance{Why: "no"} }, func(o *opener) { o.put(delivery.OpenIssue{Title: "Menu", Body: "Theirs.", By: owner}) }, &delivery.Hindrance{}, delivery.ErrIssueMoved, "Theirs.", 1},
		"GitHub goes away, and the Hub starts again": {func(_ *opener, edit func()) error { edit(); return errLost }, func(o *opener) {
			o.gh.down["acme/web"] = true
			o.desk = &delivery.Desk{Engine: o.engine, GitHub: o.gh}
		}, delivery.ErrUnsure, delivery.ErrUnsure, "New." + mark, 1},
		"GitHub goes away after that": {func(_ *opener, edit func()) error { edit(); return errLost }, func(o *opener) { o.gh.down["acme/web"] = true }, delivery.ErrUnsure, delivery.ErrUnsure, "New." + mark, 1},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOpener(t)
			o.put(delivery.OpenIssue{Title: "Menu", Body: "Old." + mark, By: owner})
			id := o.refine()
			o.drafts("Menu", "New.")
			o.gh.edit = func(edit func()) error { return c.edit(o, edit) }
			u := o.update(id, "Menu", "New.", true)
			h := new(delivery.Hindrance)
			if err := o.desk.Update(ctx, u); !errors.Is(err, c.first) && (!errors.As(c.first, &h) || !errors.As(err, &h)) {
				t.Errorf("first: %v", err)
			}
			if len(o.open()) != 0 {
				t.Error("it started before the issue had the text")
			}
			if c.after != nil {
				c.after(o)
			}
			if err := o.desk.Update(ctx, u); !errors.Is(err, c.again) {
				t.Errorf("again: %v", err)
			}
			if got := o.gh.all["acme/web#7"].Body; got != c.body || o.gh.edits != c.edits {
				t.Errorf("%q after %d changes", got, o.gh.edits)
			}
			if got := len(o.open()); (got == 1) != (c.again == nil) {
				t.Errorf("%d deliveries", got)
			}
		})
	}
}

// Spaces at the beginning make code of a line, so a text without them is another one.
func TestAnUpdateThatChangesOnlySpaces(t *testing.T) {
	o := newOpener(t)
	o.put(delivery.OpenIssue{Title: "Menu", Body: "    Hello", By: owner})
	id := o.refine()
	o.drafts("Menu", "Hello")
	o.ok(o.desk.Update(ctx, o.update(id, "Menu", "Hello", true)))
	if got := o.gh.all["acme/web#7"].Body; got != "Hello" || o.gh.edits != 1 {
		t.Errorf("%q after %d changes", got, o.gh.edits)
	}
}

// An agent that works on the issue has its text of now, so that stays, whoever has started it.
func TestAnIssueWithADeliveryIsNotRefined(t *testing.T) {
	o := newOpener(t)
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Old.", By: owner})
	id := o.refine()
	o.drafts("Menu", "New.")
	repo, shown, err := o.desk.Issue(ctx, "web", 7)
	o.ok(err)
	start := delivery.Start{Project: "web", Number: 7, Digest: shown.Digest(repo), Browser: "laptop", ChangeID: o.id()}
	d, err := o.desk.Start(ctx, start)
	o.ok(err)
	for _, starts := range []bool{true, false} {
		if err := o.desk.Update(ctx, o.update(id, "Menu", "New.", starts)); !errors.Is(err, delivery.ErrDelivered) || o.gh.edits != 0 {
			t.Errorf("start %t: %v after %d changes", starts, err, o.gh.edits)
		}
	}
	start.ChangeID = o.id()
	if _, err := o.desk.Refine(ctx, start); !errors.Is(err, delivery.ErrDelivered) {
		t.Errorf("it is refined: %v", err)
	}
	if got := o.get(d.ID).Approval; got.Body != "Old." {
		t.Errorf("%+v", got)
	}
}

// A label starts it with the words from before while GitHub gets the new ones.
func TestAStartInTheMomentOfAnUpdate(t *testing.T) {
	o := newOpener(t)
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Old.", By: owner})
	id := o.refine()
	o.drafts("Menu", "New.")
	o.gh.edit = func(edit func()) error {
		edit()
		_, _, err := o.engine.Admit(ctx, store.Approval{Key: "label", By: owner, Project: "web", Repo: "acme/web", Issue: 7, Title: "Menu", Body: "Old."})
		return err
	}
	if err := o.desk.Update(ctx, o.update(id, "Menu", "New.", true)); !errors.Is(err, delivery.ErrOnlyUpdated) {
		t.Errorf("%v", err)
	}
	if got := o.state(id); len(o.open()) != 1 || got != api.RefinementStateDraft {
		t.Errorf("%d deliveries, %s", len(o.open()), got)
	}
}

// Who stops it while GitHub is asked waits for that, and a stopped one changes nothing.
func TestTheEndOfARefinementWaitsForItsUpdate(t *testing.T) {
	o := newOpener(t)
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Old.", By: owner})
	id := o.refine()
	o.drafts("Menu", "New.")
	ended := make(chan error, 1)
	o.gh.edit = func(edit func()) error {
		go func() { ended <- o.desk.End(ctx, id, o.id()) }()
		select {
		case err := <-ended:
			t.Errorf("it ended in the middle: %v", err)
			ended <- err
		case <-time.After(100 * time.Millisecond): // a slow machine can only miss the mistake, and never report one
		}
		edit()
		return nil
	}
	o.ok(o.desk.Update(ctx, o.update(id, "Menu", "New.", false)))
	o.ok(<-ended)
	if r, err := o.db.Refinement(ctx, id); err != nil || !r.Updated {
		t.Errorf("%+v, %v", r, err)
	}
}

// GitHub's answer to an update is lost, and then the owner refines the issue again: what the Hub wrote there is
// nobody's words to keep.
func TestRefiningAgainAfterALostUpdate(t *testing.T) {
	o := newOpener(t)
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Old.", By: owner})
	id := o.refine()
	o.drafts("Menu", "New.")
	o.gh.edit = func(edit func()) error { edit(); return errLost }
	if err := o.desk.Update(ctx, o.update(id, "Menu", "New.", false)); !errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("%v", err)
	}
	o.put(delivery.OpenIssue{Title: "Menu", Body: "New.", By: owner, EditedBy: "robot[bot]"})
	if r, err := o.db.Refinement(ctx, o.refine()); err != nil || r.Keeps != "" || r.ID == id {
		t.Errorf("%+v, %v", r, err)
	}
}

// GitHub's answer to an update is lost, and then somebody stops the refinement in another browser: the Hub says
// what the issue has, or that nobody knows, and not that it was left alone.
func TestTheEndAfterALostUpdate(t *testing.T) {
	for _, c := range []struct {
		made  bool
		after func(o *opener)
		known bool
	}{
		{true, nil, true},
		{false, nil, true},
		{true, func(o *opener) { delete(o.gh.all, "acme/web#7") }, false}, // closed
		{true, func(o *opener) { o.put(delivery.OpenIssue{Title: "Menu", Body: "Theirs.", By: owner}) }, false},
		{true, func(o *opener) {
			o.save(project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/new.git", Branch: "trunk"})
			o.gh.all["acme/new#7"] = delivery.OpenIssue{Number: 7, Title: "Menu", Body: "Old.", By: owner}
		}, false},
	} {
		made := c.made
		o := newOpener(t)
		o.put(delivery.OpenIssue{Title: "Menu", Body: "Old.", By: owner})
		id := o.refine()
		o.drafts("Menu", "New.")
		o.gh.edit = func(edit func()) error {
			if made {
				edit()
			}
			return errLost
		}
		if err := o.desk.Update(ctx, o.update(id, "Menu", "New.", true)); !errors.Is(err, delivery.ErrUnsure) {
			t.Errorf("made %t: %v", made, err)
		}
		o.desk = &delivery.Desk{Engine: o.engine, GitHub: o.gh} // the Hub starts again
		o.gh.down["acme/web"] = true
		change := o.id()
		if err := o.desk.End(ctx, id, change); !errors.Is(err, delivery.ErrUnsure) {
			t.Errorf("made %t, without GitHub: %v", made, err)
		}
		if r, err := o.db.Refinement(ctx, id); err != nil || !r.Open {
			t.Errorf("made %t: it ended without a look at GitHub: %v", made, err)
		}
		delete(o.gh.down, "acme/web")
		if c.after != nil {
			c.after(o)
		}
		o.ok(o.desk.End(ctx, id, change))
		if r, err := o.db.Refinement(ctx, id); err != nil || r.Open || r.Updated != (made && c.known) || (r.NewBody == "New.") != (made || !c.known) {
			t.Errorf("made %t, known %t: %+v, %v", made, c.known, r, err)
		}
	}
}

// GitHub has the new text and the Hub cannot store that: the page has to ask again, with and without a start.
func TestAnUpdateThatCannotBeStored(t *testing.T) {
	for _, start := range []bool{false, true} {
		o := newOpener(t)
		o.put(delivery.OpenIssue{Title: "Menu", Body: "Old.", By: owner})
		id := o.refine()
		o.drafts("Menu", "New.")
		raw, err := sql.Open("sqlite", o.path)
		o.ok(err)
		_, err = raw.ExecContext(ctx, "CREATE TRIGGER no BEFORE UPDATE ON refinements WHEN NEW.state <> 'open' BEGIN SELECT RAISE(ABORT, 'no'); END")
		o.ok(err)
		u := o.update(id, "Menu", "New.", start)
		if err := o.desk.Update(ctx, u); !errors.Is(err, delivery.ErrUnsure) || o.gh.edits != 1 {
			t.Errorf("start %t: %v after %d changes", start, err, o.gh.edits)
		}
		_, err = raw.ExecContext(ctx, "DROP TRIGGER no")
		o.ok(errors.Join(err, raw.Close()))
		o.ok(o.desk.Update(ctx, u))
		if got := len(o.open()); o.gh.edits != 1 || (got == 1) != start {
			t.Errorf("start %t: %d changes and %d deliveries", start, o.gh.edits, got)
		}
	}
}

// What the owner did not read is not refined or changed, also when the project has another repository.
func TestAnIssueThatIsAnotherOneNow(t *testing.T) {
	o := newOpener(t)
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Old.", By: owner})
	if _, err := o.desk.Refine(ctx, delivery.Start{Project: "web", Number: 7, Digest: "old", Browser: "phone", ChangeID: o.id()}); !errors.Is(err, delivery.ErrIssueChanged) {
		t.Errorf("%v", err)
	}
	first := o.refine()
	o.drafts("Menu", "New.")
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Another.", By: owner})
	if err := o.desk.Update(ctx, o.update(first, "Menu", "New.", false)); !errors.Is(err, delivery.ErrIssueMoved) || o.gh.edits != 0 {
		t.Errorf("%v after %d changes", err, o.gh.edits)
	}
	second := o.refine() // which ends the first one
	if r, err := o.db.Refinement(ctx, first); err != nil || r.Open || r.Updated {
		t.Errorf("%+v, %v", r, err)
	}
	o.save(project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/new.git", Branch: "trunk"})
	o.gh.all["acme/new#7"] = o.gh.all["acme/web#7"]
	if err := o.desk.Update(ctx, o.update(second, "Menu", "New.", true)); !errors.Is(err, delivery.ErrIssueMoved) || o.gh.edits != 0 || len(o.open()) != 0 {
		t.Errorf("%v after %d changes", err, o.gh.edits)
	}
	for _, u := range []struct {
		title, text string
		want        error
	}{{" ", "a", delivery.ErrNoTitle}, {"a", strings.Repeat("a", 65_001), delivery.ErrTooLong}} {
		if err := o.desk.Update(ctx, o.update(second, u.title, u.text, false)); !errors.Is(err, u.want) {
			t.Errorf("%v, want %v", err, u.want)
		}
	}
	// The end stops its agent too.
	change := o.id()
	o.ok(o.desk.End(ctx, second, change))
	o.ok(o.desk.End(ctx, second, change))
	if tasks, err := o.db.OpenTasks(ctx); err != nil || len(tasks) != 0 {
		t.Errorf("%d tasks, %v", len(tasks), err)
	}
	if err := o.desk.End(ctx, "none", o.id()); !errors.Is(err, store.ErrNoRefinement) {
		t.Errorf("%v", err)
	}
}

// A round that failed can run again without words, with the next model. Its questions and drafts stay.
func TestARefinementThatFails(t *testing.T) {
	o := newOpener(t)
	o.models[runner.StepKindPlan] = []delivery.Model{model("one", "steward"), model("two", "other")}
	o.boot()
	o.desk = &delivery.Desk{Engine: o.engine, GitHub: o.gh}
	o.put(delivery.OpenIssue{Title: "Menu", Body: "Old.", By: owner})
	id := o.refine()
	o.drafts("Menu", "The draft.")
	o.ok(o.desk.Answer(ctx, id, 1, "Shorter.", o.id()))
	o.agents = func(int, runner.Step) *runner.TaskDone {
		return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Artifacts: []string{}, Summary: "the model is away"}
	}
	o.work()
	if got := o.state(id); got != api.RefinementStateFailed {
		t.Errorf("%s", got)
	}
	o.ok(o.desk.Answer(ctx, id, 2, "", o.id()))
	o.drafts("Menu", "Draft.")
	last := o.asked[2]
	if last.model != "other" || strings.Count(last.prompt, "# The owner says\n\nShorter.") != 1 || !strings.Contains(last.prompt, "# Your draft\n\nMenu\n\nThe draft.") {
		t.Errorf("%+v", last)
	}
}

// The owner waits for it, so it comes before the steps of deliveries that nobody has begun.
func TestARefinementComesFirst(t *testing.T) {
	o := newOpener(t)
	d := o.admit()
	o.pass()
	other := delivery.OpenIssue{Number: 8, Title: "Menu", Body: "Old.", By: owner}
	o.gh.all = map[string]delivery.OpenIssue{"acme/web#8": other}
	id, err := o.desk.Refine(ctx, delivery.Start{Project: "web", Number: 8, Digest: other.Digest("acme/web"), Browser: "phone", ChangeID: o.id()})
	o.ok(err)
	tasks, err := o.db.OpenTasks(ctx)
	o.ok(err)
	if len(tasks) != 2 || string(tasks[0].Spec.Step.DeliveryID) != id || string(tasks[1].Spec.Step.DeliveryID) != d {
		t.Errorf("%+v", tasks)
	}
}
