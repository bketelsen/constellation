package delivery_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

const (
	plan   = runner.StepKindPlan
	code   = runner.StepKindCode
	review = runner.StepKindReview
	accept = runner.StepKindAccept

	coding     = events.DeliveryStateStateCoding
	planning   = events.DeliveryStateStatePlanning
	checking   = events.DeliveryStateStateChecking
	verifying  = events.DeliveryStateStateVerifying
	ready      = events.DeliveryStateStateReady
	needsOwner = events.DeliveryStateStateNeedsOwner
	merged     = events.DeliveryStateStateMerged
	closed     = events.DeliveryStateStateClosed
	cancelled  = events.DeliveryStateStateCancelled
)

func TestIssueToReadyPull(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	d := w.run(id, ready)
	w.wantKinds(code, review)
	if w.asked[0].model != "coder" || w.asked[1].model != "reviewer" {
		t.Errorf("coded by %s, reviewed by %s: the reviewer must be of another vendor", w.asked[0].model, w.asked[1].model)
	}
	if !strings.Contains(w.asked[0].prompt, "The page is slow") || !strings.Contains(w.asked[0].prompt, "Make it fast.") {
		t.Errorf("the coder does not see the issue:\n%s", w.asked[0].prompt)
	}
	p := w.gh.pulls[0]
	if len(w.gh.pulls) != 1 || !p.Ready || p.Title != "fix: cache the page" || p.Body != "It is fast now.\n\nFixes #7\n\nRisk level: `level:L3`\n" || d.Pull != p.Number {
		t.Errorf("pull requests %+v, delivery at %d", p, d.Pull)
	}

	entries, err := w.db.EventsAfter(ctx, 0, []string{store.DeliveryStream(id)}, 100)
	w.ok(err)
	var states []events.DeliveryStateState
	for _, e := range entries {
		var s events.DeliveryState
		w.ok(json.Unmarshal(e.Event.Data, &s))
		states = append(states, s.State)
	}
	if want := []events.DeliveryStateState{"admitted", coding, checking, verifying, verifying, verifying, verifying, ready}; !slices.Equal(states, want) {
		t.Errorf("events show %v, want %v", states, want)
	}

	p.State = delivery.PullMerged
	if d := w.run(id, merged); d.WaitsFor != events.DeliveryStateWaitsForNothing {
		t.Errorf("a merged delivery waits for %s", d.WaitsFor)
	}
}

// hard is a delivery that goes through every state: planned, sent back by the
// checks, by the reviewer together with CI, and by the steward.
func hard(t *testing.T) (*world, string) {
	w := newWorld(t)
	w.limits.Rounds = 4
	w.boot()
	w.level = "L2"
	w.wrong["0000000000000000000000000000000000000001"] = runner.Findings{{Title: "the title is wrong"}}
	w.gh.ci["0000000000000000000000000000000000000002"] = delivery.CI{Failed: runner.Findings{{Title: "a test fails"}}}
	said := map[string]bool{}
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Head != nil && !said[string(*s.Head)] {
			switch {
			case s.Kind == review && strings.HasSuffix(string(*s.Head), "2"):
				said[string(*s.Head)] = true
				return finds(s, "an error is dropped")
			case s.Kind == accept && strings.HasSuffix(string(*s.Head), "3"):
				said[string(*s.Head)] = true
				return finds(s, "half of the issue is missing")
			}
		}
		done := w.good(n, s)
		if s.Kind == code {
			done.Result.Title, done.Result.Body = new(fmt.Sprintf("fix: cache the page, round %d", w.sha)), new(fmt.Sprintf("Round %d.", w.sha))
		}
		return done
	}
	a := approval("label 1")
	a.Level = "L2"
	d, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	return w, d.ID
}

var hardKinds = []runner.StepKind{plan, code, code, review, code, review, accept, code, review, accept}

func TestEveryKindOfFindingGoesBackToTheCoder(t *testing.T) {
	w, id := hard(t)
	d := w.run(id, ready)
	w.wantKinds(hardKinds...)
	for i, want := range map[int][]string{1: {"Cache it."}, 2: {"the title is wrong"}, 4: {"an error is dropped", "a test fails"}, 7: {"half of the issue is missing"}} {
		for _, text := range want {
			if !strings.Contains(w.asked[i].prompt, text) {
				t.Errorf("task %d does not see %q", i, text)
			}
		}
	}
	// What the checks ask for once, they must be able to find in here.
	if want := []string{"", "the title is wrong", "the title is wrong", "the title is wrong"}; !slices.Equal(w.before, want) {
		t.Errorf("the checks know of %q, want %q", w.before, want)
	}
	if strings.Contains(w.asked[7].prompt, "a test fails") {
		t.Error("a settled finding comes back")
	}
	if p := w.gh.pulls[0]; p.Title != "fix: cache the page, round 4" || p.Body != "Round 4.\n\nFixes #7\n\nRisk level: `level:L2`\n" {
		t.Errorf("the pull request has the title %q and the text %q of an old round", p.Title, p.Body)
	}
	if d.Round != 4 || !slices.Equal(w.gh.labelled, []string{d.Head}) {
		t.Errorf("round %d, labelled %v, at %s", d.Round, w.gh.labelled, d.Head)
	}
}

// gated gives the project gates, and lets each coder say how they ended.
func (w *world) gated(gates []project.Gate, ended func(n int) []runner.GateResult) {
	w.t.Helper()
	p, err := w.db.Project(ctx, "web", 0)
	w.ok(err)
	p.Spec.Gates = gates
	w.save(p.Spec)
	n := 0
	w.agents = func(i int, s runner.Step) *runner.TaskDone {
		done := w.good(i, s)
		if s.Kind == code {
			n++
			done.Result.Gates = ended(n)
		}
		return done
	}
}

// What a gate of the project says goes to the coder together with what the checks find, and
// no pull request opens before.
func TestAGateFails(t *testing.T) {
	w := newWorld(t)
	gates := []project.Gate{{Name: new("verify"), Run: new("make verify")}, {Name: new("docs"), Run: new("make docs"), Required: new(false)}}
	w.gated(gates, func(n int) []runner.GateResult {
		return []runner.GateResult{{Name: "verify", Passed: n > 1, Output: new("a test is red")}, {Name: "docs", Output: new("a link is dead")}}
	})
	w.wrong["0000000000000000000000000000000000000001"] = runner.Findings{{Title: "the title is wrong"}}
	coder := w.agents
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n == 2 && len(w.gh.pulls) != 0 {
			t.Error("a pull request opens before the gate passes")
		}
		return coder(n, s)
	}
	id := w.admit()
	w.run(id, ready)
	w.wantKinds(code, code, review)
	for _, text := range []string{"The gate verify fails", "a test is red", "the title is wrong"} {
		if !strings.Contains(w.asked[1].prompt, text) {
			t.Errorf("the coder does not see %q", text)
		}
	}
	if strings.Contains(w.asked[1].prompt, "a link is dead") {
		t.Error("a gate that is only a hint sends the change back")
	}
	results, err := w.db.DeliveryResults(ctx, id)
	w.ok(err)
	if r := results[len(results)-4]; r.Kind != "code" || !r.Pass || len(r.Findings) != 1 || r.Findings[0].Detail != "a link is dead" {
		t.Errorf("the hint is not kept: %+v", r)
	}
}

// A gate that fails again on the same commit tells the owner what the coder says about it,
// however often the coder finds other words. A gate that passes there the next time lets the
// delivery go on, also with the same words.
func TestAGateThatNoCommitCanSettle(t *testing.T) {
	w := newWorld(t)
	w.gated([]project.Gate{{Name: new("verify"), Run: new("make verify")}}, func(int) []runner.GateResult {
		return []runner.GateResult{{Name: "verify", Output: new("no network")}}
	})
	coder := w.agents
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n == 2 {
			return returns(runner.StepResult{Kind: code, Head: s.Head, Title: new("fix: cache the page"), Body: new("It needs a network, which is not there."),
				Gates: []runner.GateResult{{Name: "verify", Output: new("no network")}}})
		}
		return coder(n, s)
	}
	id := w.admit()
	if d := w.run(id, needsOwner); !strings.Contains(d.Reason, "no new commit: It needs a network") {
		t.Errorf("reason: %s", d.Reason)
	}
	w.wantKinds(code, code)
	if results, err := w.db.DeliveryResults(ctx, id); err != nil || results[len(results)-1].Kind != "code" || results[len(results)-1].Pass {
		t.Errorf("the second failure is not kept: %+v, %v", results, err)
	}
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Kind == code {
			return returns(runner.StepResult{Kind: code, Head: s.Head, Title: new("fix: cache the page"), Body: new("It is fast now."), Gates: []runner.GateResult{{Name: "verify", Passed: true}}})
		}
		return coder(n, s)
	}
	_, err := w.engine.Retry(ctx, id, "There is one now.", "")
	w.ok(err)
	w.run(id, ready)
	w.wantKinds(code, code, code, review)
}

// A commit that passed its gates once does not keep that when they fail later, also when
// another commit was there in between.
func TestAGateThatFailsLater(t *testing.T) {
	w := newWorld(t)
	w.gated([]project.Gate{{Name: new("verify"), Run: new("make verify")}}, func(int) []runner.GateResult {
		return []runner.GateResult{{Name: "verify", Passed: true}}
	})
	coder := w.agents
	id := w.admit()
	first := w.run(id, ready).Head
	w.agents = func(_ int, s runner.Step) *runner.TaskDone {
		return returns(runner.StepResult{Kind: code, Head: s.Head, Title: new("fix: x"), Body: new("x"), Gates: []runner.GateResult{{Name: "verify", Output: new("red")}}})
	}
	_, err := w.engine.Retry(ctx, id, "Look again.", "")
	w.ok(err)
	w.run(id, needsOwner)
	w.agents = coder
	_, err = w.engine.Retry(ctx, id, "And now?", "")
	w.ok(err)
	if d := w.run(id, ready); d.Head == first {
		t.Fatal("there is no new commit")
	}
	w.gh.push(w.gh.branches[0], first)
	w.agents = func(int, runner.Step) *runner.TaskDone { return nil }
	for range 3 {
		w.clock.Advance(time.Minute)
		w.pass()
	}
	d := w.get(id)
	if d.State != coding || d.Head != first || len(d.Findings) != 1 || d.Findings[0].Title != "The gate verify fails" {
		t.Errorf("%s at %s with %v", d.State, d.Head, d.Findings)
	}

	// The gate passes there again, and the coder has a new text. The old review of the commit
	// has not read that.
	asked := len(w.asked)
	w.agents = func(_ int, s runner.Step) *runner.TaskDone {
		if s.Kind == review {
			return returns(runner.StepResult{Kind: review, Head: s.Head, Verdict: new(runner.StepResultVerdictPass)})
		}
		return returns(runner.StepResult{Kind: code, Head: s.Head, Title: new("fix: another claim"), Body: new("y"), Gates: []runner.GateResult{{Name: "verify", Passed: true}}})
	}
	w.run(id, ready)
	if n := len(w.asked); n != asked+2 || w.asked[n-1].Kind != review || w.gh.pulls[0].Title != "fix: another claim" {
		t.Errorf("%d more tasks, the last one is %s, and the title is %q", n-asked, w.asked[n-1].Kind, w.gh.pulls[0].Title)
	}
}

// A vendor that only writes a new text for a commit does not make the one that wrote the
// commit its reviewer.
func TestANewTextKeepsTheAuthorOfTheCommit(t *testing.T) {
	w := newWorld(t)
	w.models[code] = []delivery.Model{model("one", "coder")}
	w.models[review] = []delivery.Model{model("two", "second"), model("one", "first"), model("three", "third")}
	w.boot()
	w.gated([]project.Gate{{Name: new("verify"), Run: new("make verify")}}, func(int) []runner.GateResult {
		return []runner.GateResult{{Name: "verify", Passed: true}}
	})
	same := func(passed bool) func(int, runner.Step) *runner.TaskDone {
		return func(n int, s runner.Step) *runner.TaskDone {
			if s.Kind == review {
				return w.good(n, s)
			}
			return returns(runner.StepResult{Kind: code, Head: s.Head, Title: new("fix: a new text"), Body: new("y"), Gates: []runner.GateResult{{Name: "verify", Passed: passed, Output: new("red")}}})
		}
	}
	coder := w.agents
	id := w.admit()
	first := w.run(id, ready).Head
	w.agents = same(false)
	_, err := w.engine.Retry(ctx, id, "Look again.", "")
	w.ok(err)
	w.run(id, needsOwner)
	w.agents = coder
	_, err = w.engine.Retry(ctx, id, "And now?", "")
	w.ok(err)
	w.run(id, ready)
	w.models[code] = []delivery.Model{model("two", "other coder")}
	w.boot()
	w.gh.push(w.gh.branches[0], first)
	w.agents = same(true)
	for range 3 {
		w.clock.Advance(time.Minute)
		w.pass()
	}
	w.run(id, ready)
	if n := len(w.asked); w.asked[n-2].model != "other coder" || w.asked[n-1].model != "third" {
		t.Errorf("the text is by %s, and %s reviews it", w.asked[n-2].model, w.asked[n-1].model)
	}
}

// A coder that made no new commit is no author of the next one, so it can review that.
func TestACoderWithoutACommitIsNoAuthor(t *testing.T) {
	w := newWorld(t)
	w.models[code] = []delivery.Model{model("one", "coder"), model("two", "other coder")}
	w.models[review] = []delivery.Model{model("two", "second"), model("one", "first")}
	w.boot()
	id := w.admit()
	w.run(id, ready)
	w.agents = func(_ int, s runner.Step) *runner.TaskDone {
		return returns(runner.StepResult{Kind: code, Head: s.Head, Title: new("fix: x"), Body: new("Nothing to do.")})
	}
	_, err := w.engine.Retry(ctx, id, "Look again.", "")
	w.ok(err)
	w.run(id, needsOwner)
	w.agents = w.good
	w.models[code] = w.models[code][1:]
	w.boot()
	_, err = w.engine.Retry(ctx, id, "Do it.", "")
	w.ok(err)
	w.run(id, ready)
	if n := len(w.asked); w.asked[n-2].model != "other coder" || w.asked[n-1].model != "first" {
		t.Errorf("coded by %s, reviewed by %s", w.asked[n-2].model, w.asked[n-1].model)
	}
}

// A gate that failed counts also when the step then ends without a usable result.
func TestAGateFailsBeforeTheStepDoes(t *testing.T) {
	w := newWorld(t)
	w.gated([]project.Gate{{Name: new("verify"), Run: new("a")}, {Name: new("lint"), Run: new("b")}}, func(int) []runner.GateResult {
		return []runner.GateResult{{Name: "verify", Passed: true}, {Name: "lint", Passed: true}}
	})
	id := w.admit()
	first := w.run(id, ready).Head
	w.agents = func(_ int, s runner.Step) *runner.TaskDone {
		return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Summary: "processes may still run", Artifacts: []string{},
			Result: &runner.StepResult{Kind: code, Head: s.Head, Gates: []runner.GateResult{{Name: "verify", Output: new("red")}}}}
	}
	_, err := w.engine.Retry(ctx, id, "Look again.", "")
	w.ok(err)
	d := w.run(id, needsOwner)
	results, err := w.db.DeliveryResults(ctx, id)
	w.ok(err)
	if last := results[len(results)-1]; last.Kind != "code" || last.Pass || last.Head != first || len(last.Findings) != 1 {
		t.Errorf("the failure is lost: %+v", last)
	}
	if len(d.Trying) != 0 {
		t.Errorf("%v count as authors and have pushed nothing", d.Trying)
	}
}

// What the gates say about an old commit is stored each time, also when they pass.
func TestAGateThatPassesLater(t *testing.T) {
	w := newWorld(t)
	w.gated([]project.Gate{{Name: new("verify"), Run: new("make verify")}}, func(int) []runner.GateResult {
		return []runner.GateResult{{Name: "verify", Passed: true}}
	})
	id := w.admit()
	w.run(id, ready)
	for _, passed := range []bool{false, true} {
		w.agents = func(_ int, s runner.Step) *runner.TaskDone {
			return returns(runner.StepResult{Kind: code, Head: s.Head, Title: new("fix: x"), Body: new("x"), Gates: []runner.GateResult{{Name: "verify", Passed: passed}}})
		}
		_, err := w.engine.Retry(ctx, id, "Look again.", "")
		w.ok(err)
		w.run(id, needsOwner)
		results, err := w.db.DeliveryResults(ctx, id)
		w.ok(err)
		if last := results[len(results)-1]; last.Kind != "code" || last.Pass != passed {
			t.Errorf("the newest result is %+v, want %t", last, passed)
		}
	}
}

// A commit that was never checked has its text too. The pull request has the text in the form
// that the reviewer reads.
func TestTheTextOfACommitWithoutChecks(t *testing.T) {
	w := newWorld(t)
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		done := w.good(n, s)
		if s.Kind == code {
			w.gh.down = n == 1
			done.Result.Title, done.Result.Body = new(fmt.Sprintf("fix: number %d", n)), new(fmt.Sprintf("    key = %d\n", n))
		}
		return done
	}
	id := w.admit()
	first := w.run(id, needsOwner).Head
	w.gh.down = false
	_, err := w.engine.Retry(ctx, id, "Once more, please.", "")
	w.ok(err)
	if d := w.run(id, ready); d.Head == first || w.gh.pulls[0].Title != "fix: number 2" {
		t.Fatalf("%s at %s", w.gh.pulls[0].Title, d.Head)
	}
	w.gh.push(w.gh.branches[0], first)
	for range 3 {
		w.clock.Advance(time.Minute)
		w.pass()
	}
	w.run(id, ready)
	w.wantKinds(code, code, review, review)
	const text = "fix: number 1\n\nkey = 1\n"
	if p := w.gh.pulls[0]; !strings.HasPrefix(p.Title+"\n\n"+p.Body, text) || !strings.Contains(w.asked[3].prompt, "\n\n"+text) {
		t.Errorf("the pull request has %q and %q, and the reviewer reads %s", p.Title, p.Body, w.asked[3].prompt)
	}
}

// Who sets the branch back to a commit gets the title and the text that its review has read.
// A commit of the owner has none of its own, and no gate has run on it.
func TestTheTextGoesBackToo(t *testing.T) {
	w := newWorld(t)
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		done := w.good(n, s)
		if s.Kind == code {
			done.Result.Title, done.Result.Body = new(fmt.Sprintf("fix: number %d", n)), new(fmt.Sprintf("Text %d.", n))
		}
		return done
	}
	const unseen = "no gate of the project has run on it"
	id := w.admit()
	first := w.run(id, ready).Head
	if strings.Contains(w.gh.pulls[0].Body, unseen) {
		t.Errorf("the commit of a coder has the text %q", w.gh.pulls[0].Body)
	}
	own := w.push(w.gh.branches[0])
	w.clock.Advance(time.Minute)
	w.run(id, verifying)
	if w.run(id, ready); !strings.Contains(w.gh.pulls[0].Body, unseen) || w.gh.pulls[0].Title != "fix: number 1" {
		t.Errorf("the commit of the owner has the title %q and the text %q", w.gh.pulls[0].Title, w.gh.pulls[0].Body)
	}
	_, err := w.engine.Retry(ctx, id, "More.", "")
	w.ok(err)
	w.run(id, ready)
	if w.gh.pulls[0].Title != "fix: number 4" {
		t.Fatalf("title %q", w.gh.pulls[0].Title)
	}
	second := w.get(id).Head
	for i, back := range []string{own, first, second, first, own} {
		title, text := "fix: number 1", "Text 1."
		if back == second {
			title, text = "fix: number 4", "Text 4."
		}
		w.gh.push(w.gh.branches[0], back)
		for range 3 {
			w.clock.Advance(time.Minute)
			w.pass()
		}
		if d := w.run(id, ready); d.Head != back || w.gh.pulls[0].Title != title || !strings.HasPrefix(w.gh.pulls[0].Body, text) {
			t.Errorf("%d: back at %s the title is %q and the text %q", i, d.Head, w.gh.pulls[0].Title, w.gh.pulls[0].Body)
		}
	}
	w.wantKinds(code, review, review, code, review) // each has read what is there now
}

// A runner that does not know the gates of a project must not look like one that passed them.
func TestAGateThatDidNotRun(t *testing.T) {
	for name, said := range map[string][]runner.GateResult{
		"nothing":       nil,
		"another one":   {{Name: "docs", Passed: true}},
		"only a few":    {{Name: "verify", Passed: true}},
		"another order": {{Name: "lint", Passed: true}, {Name: "verify", Passed: true}},
	} {
		w := newWorld(t)
		w.gated([]project.Gate{{Name: new("verify"), Run: new("a")}, {Name: new("lint"), Run: new("b")}}, func(int) []runner.GateResult { return said })
		if d := w.run(w.admit(), needsOwner); !strings.Contains(d.Reason, "does not say how the gate") {
			t.Errorf("%s: %s", name, d.Reason)
		}
	}
	w := newWorld(t) // the project has lost a gate since the offer, or a runner makes one up
	w.gated(nil, func(int) []runner.GateResult { return []runner.GateResult{{Name: "verify", Output: new("red")}} })
	w.run(w.admit(), ready)
}

// What the checks say about the title or the text needs no new commit.
func TestOnlyTheTextIsWrong(t *testing.T) {
	const first = "0000000000000000000000000000000000000001"
	again := func(title, body string) func(*world) func(int, runner.Step) *runner.TaskDone {
		return func(w *world) func(int, runner.Step) *runner.TaskDone {
			return func(n int, s runner.Step) *runner.TaskDone {
				if s.Kind == code && s.Head != nil {
					delete(w.wrong, first)
					return returns(runner.StepResult{Kind: s.Kind, Head: s.Head, Title: new(title), Body: new(body)})
				}
				return w.good(n, s)
			}
		}
	}
	w := newWorld(t)
	w.wrong[first] = runner.Findings{{Title: "the title is wrong"}}
	w.agents = again("fix: a better title", "It is fast now.")(w)
	w.run(w.admit(), ready)
	if !strings.Contains(w.asked[1].prompt, "fix: cache the page\n\nIt is fast now.") {
		t.Error("the coder has to write a new text without the old one")
	}
	w.wantKinds(code, code, review)
	if p := w.gh.pulls[0]; p.Title != "fix: a better title" {
		t.Errorf("title %q", p.Title)
	}

	w = newWorld(t)
	w.wrong[first] = runner.Findings{{Title: "it is too large"}}
	w.agents = again("fix: cache the page", "It is fast now.")(w)
	if d := w.run(w.admit(), needsOwner); !strings.Contains(d.Reason, "no new commit") {
		t.Errorf("the same text again: %s", d.Reason)
	}

	// Rounds are limited here too.
	w = newWorld(t)
	w.wrong[first] = runner.Findings{{Title: "the title is wrong"}}
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Head != nil {
			return returns(runner.StepResult{Kind: s.Kind, Head: s.Head, Title: new(fmt.Sprint("title ", n)), Body: new("x")})
		}
		return w.good(n, s)
	}
	if d := w.run(w.admit(), needsOwner); !strings.Contains(d.Reason, "after 3 coding rounds: the title is wrong") {
		t.Errorf("titles without end: %s", d.Reason)
	}
}

// A reviewer knows what the change goes to, what makes it risky, and what the last one asked
// for, so a new round does not start from nothing.
func TestWhatAReviewerKnows(t *testing.T) {
	w, id := hard(t)
	w.strict = runner.Findings{{Title: "auth.go", Detail: "L2, auth: who may read"}}
	w.run(id, ready)
	first, second, steward, last := w.asked[3].prompt, w.asked[5].prompt, w.asked[6].prompt, w.asked[8].prompt
	for name, tc := range map[string]struct {
		prompt     string
		has, lacks []string
	}{
		"the first review":  {first, []string{"git diff origin/trunk...HEAD", "Cache it.", "Round 2.", "fix: cache the page, round 2", "auth.go: L2, auth: who may read", "is L2"}, []string{"an error is dropped", "last review"}},
		"the second review": {second, []string{"What the last review asked for", "an error is dropped", "detail of an error is dropped"}, []string{"a test fails"}},
		"the steward":       {steward, []string{"Cache it.", "auth.go"}, []string{"Settle each"}},
		"the third review":  {last, []string{"half of the issue is missing"}, []string{"an error is dropped"}},
	} {
		for _, text := range tc.has {
			if !strings.Contains(tc.prompt, text) {
				t.Errorf("%s does not see %q", name, text)
			}
		}
		for _, text := range tc.lacks {
			if strings.Contains(tc.prompt, text) {
				t.Errorf("%s sees %q", name, text)
			}
		}
	}
	if body := w.gh.pulls[0].Body; !strings.HasSuffix(body, "Fixes #7\n\nRisk level: `level:L2`\n\n- `auth.go`: L2, auth: who may read\n") {
		t.Errorf("the pull request does not say what is risky: %q", body)
	}
}

// The steward's two steps get the notebook, as it is then. The others do not, and nobody does when the repository is of the other kind.
func TestTheNotebookOfTheSteward(t *testing.T) {
	w := newWorld(t)
	w.level = "L2"
	w.ok(w.db.SaveSteward(ctx, store.Steward{Name: "apps", Projects: []string{"web"}}, "chief", store.Change{}))
	w.ok(w.db.SaveNotebook(ctx, "apps", "Ask before a new package.", 0, "phone", store.Change{}))
	has := func(n int) bool { return strings.Contains(w.asked[n].prompt, "Ask before a new package.") }
	w.gh.down = true
	a := approval("label 1")
	a.Level = "L2"
	d, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	id := d.ID
	w.pass()
	if len(w.kinds()) != 0 || w.get(id).State != events.DeliveryStateStateAdmitted {
		t.Fatalf("while GitHub does not say whether the repository is public, the steps are %v, and the delivery is %s: %s", w.kinds(), w.get(id).State, w.get(id).Reason)
	}
	w.gh.down = false
	w.run(id, ready)
	w.wantKinds(plan, code, review, accept)
	for n, want := range []bool{true, false, false, true} {
		if has(n) != want {
			t.Errorf("step %d has the notebook: %t, want %t", n, has(n), want)
		}
	}
	w.gh.private = true
	_, err = w.engine.Retry(ctx, id, "Once more.", "")
	w.ok(err)
	w.run(id, ready)
	w.wantKinds(plan, code, review, accept, code, review, accept)
	if has(6) {
		t.Error("a private repository has the notebook of a steward for public ones")
	}
}

// What a review that passed the change only remarked on is nothing to settle.
func TestAPassLeavesNothingToSettle(t *testing.T) {
	w := newWorld(t)
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		done := w.good(n, s)
		if s.Kind == review {
			done.Result.Findings = runner.Findings{{Title: "only a remark"}}
		}
		return done
	}
	id := w.admit()
	w.run(id, ready)
	_, err := w.engine.Retry(ctx, id, "Once more.", "")
	w.ok(err)
	w.run(id, ready)
	w.wantKinds(code, review, code, review)
	if strings.Contains(w.asked[3].prompt, "only a remark") {
		t.Error("the next reviewer has to look at a remark")
	}
}

// Who tries a step again learns why the last attempt was of no use.
func TestTheNextCoderKnowsWhatWentWrong(t *testing.T) {
	w := newWorld(t)
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n == 1 {
			return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Summary: "new files are in no commit: .mcp.json", Artifacts: []string{}}
		}
		return w.good(n, s)
	}
	w.run(w.admit(), ready)
	w.wantKinds(code, code, review)
	if strings.Contains(w.asked[1].prompt, "until now") {
		t.Error("there is no text yet")
	}
	if !strings.Contains(w.asked[1].prompt, "new files are in no commit: .mcp.json") || strings.Contains(w.asked[2].prompt, "The last attempt") {
		t.Errorf("the second coder reads %s", w.asked[1].prompt)
	}
}

// A repository can ask for the number of the pull request in a file, and the agents have no
// access to GitHub. They must not take the number of the issue for it.
func TestAgentsKnowTheNumberOfThePullRequest(t *testing.T) {
	w, id := hard(t)
	d := w.run(id, ready)
	says := fmt.Sprintf("The pull request of this branch has the number %d.", d.Pull)
	opened := false
	for i, a := range w.asked {
		opened = opened || a.Kind == review
		if strings.Contains(a.prompt, says) != opened || strings.Contains(a.prompt, "has the number") != opened {
			t.Errorf("step %d (%s) knows the number: %t, want %t", i+1, a.Kind, !opened, opened)
		}
	}
	if d.Pull == 0 || d.Pull == d.Approval.Issue || !opened {
		t.Errorf("pull request %d for issue %d", d.Pull, d.Approval.Issue)
	}
}

// A commit that a reviewer has read is not read as if nobody had, so that a later round does not
// start on something small that was there from the first one. The next reviewer knows which commit
// that was, and whether it passed.
func TestAReviewerKnowsWhatWasRead(t *testing.T) {
	w, id := hard(t)
	w.run(id, ready)
	var last string // the commit of the last review
	ok := false     // and whether it passed
	told := map[bool]int{}
	for i, a := range w.asked {
		const title = "# What a reviewer has read before"
		says := "A reviewer has read the commit " + last + "."
		if ok {
			says = "A reviewer has passed the commit " + last + "."
		}
		if want := a.Kind == review && last != ""; strings.Contains(a.prompt, title) != want || want && (!strings.Contains(a.prompt, says) || !strings.Contains(a.prompt, "`git diff "+last+" HEAD`")) {
			t.Errorf("step %d (%s) after a review of %s, passed %t: %s", i+1, a.Kind, last, ok, a.prompt)
		} else if want {
			told[ok]++
		}
		if a.Kind == review {
			last, ok = string(*a.Head), i+1 < len(w.asked) && w.asked[i+1].Kind == accept
		}
	}
	if told[true] != 1 || told[false] != 1 {
		t.Errorf("reviewers that know of a commit, by whether it passed: %v", told)
	}
}

// A repository can ask for more than the fix after a blocking finding. The coder hears it until
// the end, also when a later round is only about a gate, and not before a review.
func TestACoderKnowsThatAReviewBlocked(t *testing.T) {
	w := newWorld(t)
	w.limits.Rounds = 4
	w.boot()
	w.wrong["0000000000000000000000000000000000000001"] = runner.Findings{{Title: "the title is wrong"}}
	w.wrong["0000000000000000000000000000000000000003"] = runner.Findings{{Title: "a gate fails"}}
	first := true
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Kind == review && first {
			first = false
			return finds(s, "an error is dropped")
		}
		return w.good(n, s)
	}
	w.run(w.admit(), ready)
	w.wantKinds(code, code, review, code, code, review)
	for i, want := range []bool{false, false, false, true, true, false} {
		if got := strings.Contains(w.asked[i].prompt, "# What the repository asks for after a blocking finding") && strings.Contains(w.asked[i].prompt, "- review, at 0000000000000000000000000000000000000002: an error is dropped\n"); got != want {
			t.Errorf("step %d: %t, want %t", i+1, got, want)
		}
	}

	// Only the steward sends this one back.
	w, id := hard(t)
	w.run(id, ready)
	if p := w.asked[7].prompt; w.asked[7].Kind != code || !strings.Contains(p, "- accept, at 0000000000000000000000000000000000000003: half of the issue is missing\n") {
		t.Errorf("after the steward's check, the coder reads %s", p)
	}

	// The owner sends back what the reviewer has passed.
	w = newWorld(t)
	id = w.admit()
	w.run(id, ready)
	_, err := w.engine.Retry(ctx, id, "Less.", "")
	w.ok(err)
	w.run(id, ready)
	w.wantKinds(code, review, code, review)
	if strings.Contains(w.asked[2].prompt, "after a blocking finding") {
		t.Error("no review has blocked")
	}
}

// The steward can pass a change and still name small things. They send nothing back, and the
// owner can read them.
func TestAPassWithNotes(t *testing.T) {
	w := newWorld(t)
	w.level = "L2"
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		done := w.good(n, s)
		if s.Kind == accept {
			done.Result.Findings = runner.Findings{{Title: "a long line in the docs"}}
		}
		return done
	}
	id := w.admit()
	d := w.run(id, ready)
	w.wantKinds(code, review, accept)
	results, err := w.db.DeliveryResults(ctx, id)
	w.ok(err)
	if d.Round != 1 || !slices.ContainsFunc(results, func(r store.DeliveryResult) bool {
		return r.Kind == string(accept) && r.Pass && len(r.Findings) == 1
	}) {
		t.Errorf("round %d, %+v", d.Round, results)
	}
}

// CI passes a commit after its reviewer has sent it back. That is no pass of a review.
func TestCIIsNoReview(t *testing.T) {
	w := newWorld(t)
	first := true
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Kind == review && first {
			first = false
			return finds(s, "an error is dropped")
		}
		return w.good(n, s)
	}
	w.run(w.admit(), ready)
	w.wantKinds(code, review, code, review)
	if strings.Contains(w.asked[3].prompt, "has passed") {
		t.Errorf("the second reviewer reads %s", w.asked[3].prompt)
	}
}

// The Hub dies at each moment at which it acts: before and after each change at
// GitHub, and after each task that it makes. The end is always the same.
func TestKilledAtAnyMoment(t *testing.T) {
	w, id := hard(t)
	w.run(id, ready)
	points := w.points
	if points < 14 {
		t.Fatalf("only %d moments to die at", points)
	}
	for at := 1; at <= points; at++ {
		w, id := hard(t)
		w.killAt = at
		d := w.run(id, ready)
		w.wantKinds(hardKinds...)
		if len(w.gh.pulls) != 1 || !w.gh.pulls[0].Ready || !slices.Equal(w.gh.labelled, []string{d.Head}) || d.Round != 4 || w.gh.pulls[0].Title != "fix: cache the page, round 4" || w.gh.pulls[0].Body != "Round 4.\n\nFixes #7\n\nRisk level: `level:L2`\n" {
			t.Errorf("killed at %d: %d pull requests, labelled %v, round %d", at, len(w.gh.pulls), w.gh.labelled, d.Round)
		}
		if w.points < at {
			t.Errorf("moment %d never came", at)
		}
	}
}

// The runner dies once in each step. The task runs again, and the delivery does
// not notice.
func TestRunnerDiesInEachStep(t *testing.T) {
	for at := 1; at <= len(hardKinds); at++ {
		w, id := hard(t)
		answer, died := w.agents, false
		w.agents = func(n int, s runner.Step) *runner.TaskDone {
			if n == at && !died {
				died = true
				tasks, err := w.db.OpenTasks(ctx)
				w.ok(err)
				w.take(tasks[0])
				w.clock.Advance(lease)
				if lost, err := w.db.Expire(ctx, 3); err != nil || len(lost) != 1 {
					t.Fatalf("lost %v: %v", lost, err)
				}
				return nil
			}
			return answer(n, s)
		}
		w.run(id, ready)
		w.wantKinds(hardKinds...)
		if !died || len(w.gh.pulls) != 1 {
			t.Errorf("step %d: died %t, %d pull requests", at, died, len(w.gh.pulls))
		}
	}
}

func TestOnlyTheOwnerStartsADelivery(t *testing.T) {
	w := newWorld(t)
	for _, by := range []string{"", "somebody", "the-owner-2"} {
		a := approval("label 1")
		a.By = by
		if _, created, err := w.engine.Admit(ctx, a); created || !errors.Is(err, delivery.ErrNotOwner) {
			t.Errorf("%q: created %t, %v", by, created, err)
		}
	}
	if open, err := w.db.OpenDeliveries(ctx); err != nil || len(open) != 0 {
		t.Fatalf("open: %v, %v", open, err)
	}

	id := w.admit()
	same := func(key string) {
		t.Helper()
		if d, created, err := w.engine.Admit(ctx, approval(key)); err != nil || created || d.ID != id {
			t.Errorf("%s: %s, created %t, %v", key, d.ID, created, err)
		}
	}
	same("label 1")
	same("label 2") // set again while the delivery is open
	_, err := w.engine.Cancel(ctx, id, "")
	w.ok(err)
	same("label 1")
	same("label 2") // and seen again after its end
	if d, created, err := w.engine.Admit(ctx, approval("label 3")); err != nil || !created || d.ID == id {
		t.Errorf("a new label after the end: created %t, %v", created, err)
	}
}

func TestCoderAndReviewerOfOneVendorAreRefused(t *testing.T) {
	w := newWorld(t)
	c := w.config()
	c.Models = map[runner.StepKind][]delivery.Model{plan: {model("one", "a")}, accept: {model("one", "a")},
		code: {model("one", "a"), model("two", "b")}, review: {model("One", "c"), model("two", "d")}}
	if _, err := delivery.New(c); err != nil {
		t.Errorf("each coder has a reviewer, but: %v", err)
	}
	c.Models[review] = c.Models[review][:1]
	if _, err := delivery.New(c); err == nil {
		t.Error("the only reviewer is of the first coder's vendor")
	}

	// The models change while the delivery is under way.
	id := w.admit()
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Kind == code {
			w.models = c.Models
			w.models[code], w.models[review] = []delivery.Model{model("two", "b")}, []delivery.Model{model("one", "c")}
		}
		return w.good(n, s)
	}
	w.pass()
	w.work()
	w.ok(w.db.Close())
	w.boot()
	if d := w.run(id, needsOwner); !strings.Contains(d.Reason, "another vendor") {
		t.Errorf("reason: %s", d.Reason)
	}
	w.wantKinds(code)
}

// Whatever goes wrong, the delivery ends up with the owner, with the reason, and
// goes on from there after a retry.
func TestTroubleGoesToTheOwner(t *testing.T) {
	only := func(kind runner.StepKind, f func(s runner.Step) *runner.TaskDone) func(*world) {
		return func(w *world) {
			w.agents = func(n int, s runner.Step) *runner.TaskDone {
				if s.Kind == kind {
					return f(s)
				}
				return w.good(n, s)
			}
		}
	}
	result := func(kind runner.StepKind, change func(*runner.StepResult)) func(*world) {
		return func(w *world) {
			only(kind, func(s runner.Step) *runner.TaskDone {
				done := w.good(0, s)
				change(done.Result)
				return done
			})(w)
		}
	}
	for name, tc := range map[string]struct {
		level  string
		break_ func(*world)
		reason string
		resume events.DeliveryStateState
		tasks  int
	}{
		"no runner takes the task": {"L3", only(code, func(runner.Step) *runner.TaskDone { return nil }), "this took too long: the coder", coding, 0},
		"the task fails": {"L3", only(code, func(runner.Step) *runner.TaskDone {
			return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Summary: "out of memory", Artifacts: []string{}}
		}), "code failed 2 times, the last time with: out of memory", coding, 2},
		"no result": {"L3", only(code, func(runner.Step) *runner.TaskDone {
			return &runner.TaskDone{Status: runner.TaskDoneStatusDone, Artifacts: []string{}}
		}), "returned no result", coding, 2},
		"a result of another step":    {"L3", result(code, func(r *runner.StepResult) { r.Kind = plan }), "a result for plan", coding, 2},
		"code without a commit":       {"L3", result(code, func(r *runner.StepResult) { r.Head = nil }), "lacks the commit", coding, 2},
		"a plan without a plan":       {"L1", result(plan, func(r *runner.StepResult) { r.Plan = nil }), "has no plan", planning, 2},
		"a review without a verdict":  {"L3", result(review, func(r *runner.StepResult) { r.Verdict = nil }), "lacks the commit or the verdict", verifying, 3},
		"a review of another commit":  {"L3", result(review, func(r *runner.StepResult) { r.Head = new(runner.Commit(strings.Repeat("f", 40))) }), "another commit", verifying, 3},
		"changes without a finding":   {"L3", result(review, func(r *runner.StepResult) { r.Verdict = new(runner.StepResultVerdictChanges) }), "names none", verifying, 3},
		"a steward without a verdict": {"L2", result(accept, func(r *runner.StepResult) { r.Verdict = nil }), "accept failed 2 times", verifying, 5},
		"the label cannot be set":     {"L3", func(w *world) { w.gh.refuses = true }, "this took too long: the label for the owner: no label for", verifying, 2},
		"the review is cancelled": {"L3", func(w *world) {
			w.agents = func(n int, s runner.Step) *runner.TaskDone {
				if s.Kind == review { // the runner does not know it yet, and passes the change
					w.cancelled = true
				}
				return w.good(n, s)
			}
		}, "the task was cancelled", verifying, 2},
		"the coder asks":   {"L3", result(code, func(r *runner.StepResult) { r.Blocked = new("Which cache?") }), "Which cache?", coding, 1},
		"the steward asks": {"L1", result(plan, func(r *runner.StepResult) { r.Blocked = new("Which page?") }), "Which page?", planning, 1},
		"the reviewer never agrees": {"L3", only(review, func(s runner.Step) *runner.TaskDone { return finds(s, "I do not like it") }),
			"still open after 3 coding rounds: I do not like it", coding, 6},
		"CI never ends": {"L3", only(code, nil), "this took too long: CI", verifying, 2},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.level = tc.level
			if name == "CI never ends" {
				w.gh.ci["0000000000000000000000000000000000000001"] = delivery.CI{Pending: true}
			} else {
				tc.break_(w)
			}
			a := approval("label 1")
			a.Level = tc.level
			d, _, err := w.engine.Admit(ctx, a)
			w.ok(err)
			d = w.run(d.ID, needsOwner)
			if !strings.Contains(d.Reason, tc.reason) || d.Resume != tc.resume || len(w.asked) != tc.tasks || d.WaitsFor != events.DeliveryStateWaitsForOwner {
				t.Errorf("%d tasks, resumes at %s, reason: %s", len(w.asked), d.Resume, d.Reason)
			}
			if took := w.clock.Now().Sub(d.CreatedAt); name == "the label cannot be set" && took > 20*time.Minute {
				t.Errorf("the owner hears of it after %s", took)
			}
			if open, err := w.db.OpenTasks(ctx); err != nil || len(open) != 0 {
				t.Errorf("tasks go on: %v, %v", open, err)
			}
			w.clock.Advance(30 * 24 * time.Hour)
			w.pass()
			if again := w.get(d.ID); again.Rev != d.Rev {
				t.Errorf("it moved on its own to %s: %s", again.State, again.Reason)
			}

			w.agents, w.gh.refuses, w.cancelled = w.good, false, false
			clear(w.gh.ci)
			if _, err := w.engine.Retry(ctx, d.ID, "", ""); err != nil {
				t.Fatal(err)
			}
			if d = w.run(d.ID, ready); len(w.gh.pulls) != 1 {
				t.Errorf("%d pull requests", len(w.gh.pulls))
			}
		})
	}
}

// GitHub can be down at any time. That holds up the delivery only for a while.
func TestGitHubIsDown(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.pass()
	w.work()
	w.gh.down = true
	d := w.run(id, needsOwner)
	if d.Resume != checking || !strings.Contains(d.Reason, "GitHub is down") {
		t.Errorf("resumes at %s, reason: %s", d.Resume, d.Reason)
	}
	_, err := w.engine.Retry(ctx, id, "", "")
	w.ok(err)
	w.clock.Advance(w.pass().Sub(w.clock.Now()))
	w.gh.down = false
	w.run(id, ready)
	w.wantKinds(code, review)
}

// What a delivery waited for counts also when it came while the Hub was down for
// longer than the limit.
func TestWhatCameWhileTheHubWasDownCounts(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.pass()
	w.work()
	w.ok(w.db.Close())
	w.clock.Advance(7 * 24 * time.Hour)
	w.boot()
	if w.pass(); w.get(id).State != verifying {
		t.Errorf("state %s", w.get(id).State)
	}
}

// A commit that the owner pushes starts the checks again, and no result of the old
// commit counts for it.
func TestAPushVoidsTheResults(t *testing.T) {
	for _, state := range []events.DeliveryStateState{verifying, ready, needsOwner} {
		t.Run(string(state), func(t *testing.T) {
			w := newWorld(t)
			id := w.admit()
			hold := state != ready
			w.agents = func(n int, s runner.Step) *runner.TaskDone {
				if hold && s.Kind == review {
					return nil
				}
				return w.good(n, s)
			}
			if state == verifying {
				for range 3 {
					w.pass()
					w.work()
				}
			} else {
				w.run(id, state)
			}
			old := w.get(id)
			if old.State != state {
				t.Fatalf("state %s, want %s", old.State, state)
			}
			if state == ready {
				hold = true
			}
			sha := w.push(w.gh.branches[0])
			w.clock.Advance(time.Minute)
			w.pass()
			if d := w.get(id); d.State != verifying || d.Head != sha || d.WaitsFor != events.DeliveryStateWaitsForTask || d.TaskID == old.TaskID {
				t.Fatalf("%s at %s, waits for %s", d.State, d.Head, d.WaitsFor)
			}
			if w.gh.pulls[0].Ready {
				t.Error("the label stays on a commit that nobody has reviewed")
			}
			if tasks, err := w.db.OpenTasks(ctx); err != nil || len(tasks) != 1 || string(*tasks[0].Spec.Step.Head) != sha {
				t.Errorf("open tasks %v, %v: want only the review of the new commit", tasks, err)
			}
			hold = false
			if d := w.run(id, ready); d.Head != sha || w.gh.labelled[len(w.gh.labelled)-1] != sha {
				t.Errorf("ready at %s, labelled %s", d.Head, w.gh.labelled)
			}
		})
	}
}

// GitHub can show the commit before the newest push for a while. That is not a push.
func TestGitHubLagsBehind(t *testing.T) {
	w, id := hard(t)
	answer := w.agents
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Kind == code {
			defer func() { w.gh.lag = 3 }()
		}
		return answer(n, s)
	}
	w.run(id, ready)
	w.wantKinds(hardKinds...)
}

func TestTheOwnerDecidesAtGitHub(t *testing.T) {
	for state, end := range map[delivery.PullState]events.DeliveryStateState{delivery.PullMerged: merged, delivery.PullClosed: closed} {
		w := newWorld(t)
		id := w.admit()
		w.agents = func(n int, s runner.Step) *runner.TaskDone {
			if s.Kind == review {
				w.gh.pulls[0].State = state // while the review runs
				return nil
			}
			return w.good(n, s)
		}
		w.run(id, end)
		if tasks, err := w.db.OpenTasks(ctx); err != nil || len(tasks) != 0 {
			t.Errorf("%s: the review goes on: %v, %v", end, tasks, err)
		}
	}

	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	w.gh.pulls[0].Ready = false
	w.gh.pulls[0].Title = "fix: my title"
	w.clock.Advance(time.Hour)
	w.pass()
	if p := w.gh.pulls[0]; p.Ready || p.Title != "fix: my title" {
		t.Errorf("the Hub undoes what the owner did: %+v", p)
	}
}

func TestRetryAndCancel(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	if _, err := w.engine.Retry(ctx, id, "x", ""); !errors.Is(err, delivery.ErrNotWaiting) {
		t.Errorf("retry of a running delivery: %v", err)
	}
	w.run(id, ready)
	if _, err := w.engine.Retry(ctx, id, "", ""); !errors.Is(err, delivery.ErrNoNote) {
		t.Errorf("retry of a ready delivery without a note: %v", err)
	}
	_, err := w.engine.Retry(ctx, id, "Use less memory.", "")
	w.ok(err)
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		done := w.good(n, s)
		if s.Kind == code { // the same title, another text
			done.Result.Body = new("It uses less memory.")
		}
		return done
	}
	if w.pass(); w.gh.pulls[0].Ready {
		t.Error("the label stays while the coder works on it again")
	}
	if d := w.run(id, ready); d.Round != 1 || !w.gh.pulls[0].Ready || !strings.Contains(w.gh.pulls[0].Body, "less memory") {
		t.Errorf("round %d, %+v", d.Round, w.gh.pulls[0])
	}
	w.wantKinds(code, review, code, review)
	if !strings.Contains(w.asked[2].prompt, "Use less memory.") || w.asked[2].Head == nil {
		t.Errorf("the coder does not get the note or the old commit:\n%s", w.asked[2].prompt)
	}

	_, err = w.engine.Retry(ctx, id, "Less.", "")
	w.ok(err)
	d, err := w.engine.Cancel(ctx, id, "")
	w.ok(err)
	if tasks, err := w.db.OpenTasks(ctx); err != nil || len(tasks) != 0 || d.State != cancelled || w.gh.pulls[0].State != delivery.PullOpen {
		t.Errorf("%s with tasks %v, pull request %s, %v", d.State, tasks, w.gh.pulls[0].State, err)
	}
	if _, err := w.engine.Cancel(ctx, id, ""); !errors.Is(err, delivery.ErrEnded) {
		t.Errorf("second cancel: %v", err)
	}
	if _, err := w.engine.Cancel(ctx, "nothing", ""); !errors.Is(err, store.ErrNoDelivery) {
		t.Errorf("cancel of an unknown delivery: %v", err)
	}
}

// A page that lost the answer asks again with the same id, and then nothing happens twice.
func TestAChangeWithAnIDIsMadeOnce(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	newID := func(at time.Time) string { return ulid.MustNew(ulid.Timestamp(at), rand.Reader).String() }
	retry := newID(w.clock.Now())
	// One that could not be made is made when it is asked for again.
	if _, err := w.engine.Retry(ctx, id, "Less.", retry); !errors.Is(err, delivery.ErrNotWaiting) {
		t.Errorf("retry of a running delivery: %v", err)
	}
	w.run(id, ready)
	for range 2 {
		d, err := w.engine.Retry(ctx, id, "Less.", retry)
		w.ok(err)
		if d.State != events.DeliveryStateStateCoding {
			t.Errorf("after the retry: %s", d.State)
		}
	}
	w.run(id, ready)
	before, err := w.db.Delivery(ctx, id)
	w.ok(err)
	w.clock.Advance(23 * time.Hour)
	if after, err := w.engine.Retry(ctx, id, "Less.", retry); err != nil || after.Rev != before.Rev {
		t.Errorf("the same retry a day later: revision %d after %d, %v", after.Rev, before.Rev, err)
	}
	if n := strings.Count(fmt.Sprint(before.Findings), "From the owner"); n != 0 || len(w.asked) != 4 {
		t.Errorf("%d notes are open, %d tasks", n, len(w.asked))
	}
	// The Hub knows the id for longer than it takes a new one with that time.
	w.clock.Advance(24 * time.Hour)
	if after, err := w.engine.Retry(ctx, id, "Less.", retry); err != nil || after.Rev != before.Rev {
		t.Errorf("the same retry 2 days later: revision %d after %d, %v", after.Rev, before.Rev, err)
	}
	// An id stands for one thing.
	if _, err := w.engine.Retry(ctx, id, "More.", retry); !errors.Is(err, store.ErrOtherChange) {
		t.Errorf("another note with the same id: %v", err)
	}
	if _, err := w.engine.Cancel(ctx, id, retry); !errors.Is(err, store.ErrOtherChange) {
		t.Errorf("a cancel with the id of the retry: %v", err)
	}
	for _, off := range []time.Duration{-25 * time.Hour, 25 * time.Hour} {
		if _, err := w.engine.Cancel(ctx, id, newID(w.clock.Now().Add(off))); !errors.Is(err, store.ErrChangeTime) {
			t.Errorf("an id from %s: %v", off, err)
		}
	}
	// Also when another delivery used it after the engine had looked.
	used := before
	used.Reason = "x"
	if _, err := w.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: used, Change: store.Change{ID: retry, Request: "another"}}); !errors.Is(err, store.ErrOtherChange) {
		t.Errorf("a save with an id that is there: %v", err)
	}
	if now, err := w.db.Delivery(ctx, id); err != nil || now.Rev != before.Rev {
		t.Errorf("a refused save changed the delivery: revision %d after %d, %v", now.Rev, before.Rev, err)
	}
	// Who could not even look does not know what an earlier request did.
	gone, leave := context.WithCancel(ctx)
	leave()
	if _, err := w.engine.Retry(gone, id, "Less.", retry); !errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("a lookup that fails: %v", err)
	}
	if _, err := w.engine.Retry(gone, id, "Less.", ""); err == nil || errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("without an id nothing can be unsure: %v", err)
	}
	// Two of the same at the same time are one, and both hear that it is done.
	cancel, answers := newID(w.clock.Now()), make(chan error, 2)
	for range 2 {
		go func() {
			d, err := w.engine.Cancel(ctx, id, cancel)
			if err == nil && d.State != cancelled {
				err = fmt.Errorf("it is %s", d.State)
			}
			answers <- err
		}()
	}
	w.ok(errors.Join(<-answers, <-answers))
}

func TestTheOwnerChangesTheOrder(t *testing.T) {
	w := newWorld(t)
	first := w.admit()
	second, _, err := w.engine.Admit(ctx, store.Approval{Key: "other", By: owner, Project: "web", Repo: "acme/web", Issue: 99, Title: "Other"})
	w.ok(err)
	change := ulid.MustNew(ulid.Timestamp(w.clock.Now()), rand.Reader).String()
	order := func(want ...string) {
		t.Helper()
		if got, err := w.db.DeliveriesToMove(ctx); err != nil || !slices.Equal(got, want) {
			t.Errorf("the order is %q, want %q, %v", got, want, err)
		}
	}
	// Two of the same at the same time are one, and both hear that it is done.
	answers := make(chan error, 2)
	for range 2 {
		go func() { _, err := w.engine.First(ctx, second.ID, change); answers <- err }()
	}
	w.ok(errors.Join(<-answers, <-answers))
	order(second.ID, first)
	_, err = w.engine.First(ctx, first, "")
	w.ok(err)
	_, err = w.engine.First(ctx, second.ID, change)
	w.ok(err)
	order(first, second.ID)
	_, err = w.engine.Cancel(ctx, second.ID, "")
	w.ok(err)
	if _, err := w.engine.First(ctx, second.ID, ""); !errors.Is(err, delivery.ErrEnded) {
		t.Errorf("a delivery that has ended: %v", err)
	}
	if _, err := w.engine.First(ctx, "nothing", ""); !errors.Is(err, store.ErrNoDelivery) {
		t.Errorf("an unknown delivery: %v", err)
	}
}

func TestACoderThatChangesNothingAsksTheOwner(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		switch {
		case s.Kind == review:
			return finds(s, "wrong finding")
		case s.Head != nil:
			return returns(runner.StepResult{Kind: s.Kind, Head: s.Head, Title: new("fix: x"), Body: new("The finding is wrong.")})
		}
		return w.good(n, s)
	}
	if d := w.run(id, needsOwner); !strings.Contains(d.Reason, "no new commit: The finding is wrong.") {
		t.Errorf("reason: %s", d.Reason)
	}
	w.wantKinds(code, review, code) // another title settles nothing that a review has found
}

// A second try goes to the next model, and its reviewer still has another vendor.
func TestTheNextModelTriesAgain(t *testing.T) {
	w := newWorld(t)
	w.models[code] = append(w.models[code], model("two", "other coder"))
	w.boot()
	id := w.admit()
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n == 1 {
			return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Artifacts: []string{}}
		}
		return w.good(n, s)
	}
	w.run(id, ready)
	var models []string
	for _, a := range w.asked {
		models = append(models, a.model)
	}
	if want := []string{"coder", "other coder", "same"}; !slices.Equal(models, want) {
		t.Errorf("models %v, want %v", models, want)
	}
}

// limited is a task that ended at the limit of its model's plan.
func limited(length time.Duration) *runner.TaskDone {
	return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Summary: "the plan is used up", Artifacts: []string{}, LimitedForMs: new(int(length.Milliseconds()))}
}

// A plan that is used up is no failure of a step: the next model with a plan takes over, and
// both tries are still there.
func TestAUsedUpPlan(t *testing.T) {
	w := newWorld(t)
	w.models[code] = append(w.models[code], model("two", "other coder"))
	w.models[review] = []delivery.Model{model("one", "same"), model("three", "third")}
	w.boot()
	id := w.admit()
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		switch n {
		case 1:
			return limited(2 * time.Hour)
		case 2:
			return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Artifacts: []string{}}
		}
		return w.good(n, s)
	}
	w.run(id, ready)
	var models []string
	for _, a := range w.asked {
		models = append(models, a.model)
	}
	// Without the limit, the third task would be the last one that a step can have, and the
	// reviewer the first in the list.
	if want := []string{"coder", "other coder", "other coder", "third"}; !slices.Equal(models, want) {
		t.Errorf("models %v, want %v", models, want)
	}
}

// A coder pushes a commit, and then its plan is used up. The next one goes on from the
// commit, and the reviewer is of neither of their vendors.
func TestAUsedUpPlanAfterAPush(t *testing.T) {
	w := newWorld(t)
	w.models[code] = append(w.models[code], model("two", "other coder"))
	// The vendor of the first coder has a way around the limit, which no reviewer may take.
	around := model("one", "same")
	around.Provider = new("router")
	w.models[review] = []delivery.Model{around, model("two", "other"), model("three", "third")}
	w.boot()
	id := w.admit()
	var pushed string
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n == 1 {
			pushed = w.push(s.Branch)
			done := limited(time.Hour)
			done.Result = &runner.StepResult{Kind: s.Kind, Head: new(runner.Commit(pushed))}
			return done
		}
		return w.good(n, s)
	}
	w.run(id, ready)
	if len(w.asked) != 3 || w.asked[1].model != "other coder" || w.asked[1].Head == nil || string(*w.asked[1].Head) != pushed || w.asked[2].model != "third" {
		t.Errorf("after the commit %s, asked %+v", pushed, w.asked)
	}
}

// When every plan is used up, the task is for the one that comes back first. The step still
// ends at the time that its first task had.
func TestEveryPlanIsUsedUp(t *testing.T) {
	w := newWorld(t)
	w.models[code] = append(w.models[code], model("two", "other coder"))
	w.limits.Task = 4 * time.Hour
	w.boot()
	id := w.admit()
	start := w.clock.Now()
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		w.clock.Advance(10 * time.Minute)
		if n == 2 {
			return limited(time.Hour)
		}
		return limited(2 * time.Hour)
	}
	d := w.run(id, needsOwner)
	if took := w.clock.Now().Sub(start); !strings.Contains(d.Reason, "took too long") || took != 4*time.Hour {
		t.Errorf("after %s: %s", took, d.Reason)
	}
	var models []string
	for _, a := range w.asked {
		models = append(models, a.model)
	}
	if want := []string{"coder", "other coder", "other coder", "coder", "other coder"}; !slices.Equal(models, want) {
		t.Errorf("models %v, want %v", models, want)
	}
}

// Looking for a commit at GitHub takes nothing from the time of the step, and adds nothing.
func TestALimitWhileGitHubIsDown(t *testing.T) {
	w := newWorld(t)
	w.boot()
	id := w.admit()
	start := w.clock.Now()
	w.agents = func(int, runner.Step) *runner.TaskDone {
		w.clock.Advance(50 * time.Minute)
		w.gh.down = true
		return limited(time.Minute)
	}
	w.run(id, coding)
	w.work()
	w.pass()
	if d := w.get(id); d.Until.Equal(start.Add(time.Hour)) {
		t.Errorf("it does not look for a commit: %s", d.Reason)
	}
	w.clock.Advance(2 * time.Minute)
	w.gh.down = false
	w.pass()
	if d := w.get(id); !d.Until.Equal(start.Add(time.Hour)) {
		t.Errorf("the step has time until %s, and it began at %s", d.Until, start)
	}
}

// No task starts when the time of the step is over while GitHub is down.
func TestNoTaskAfterTheTimeOfAStep(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.agents = func(int, runner.Step) *runner.TaskDone {
		w.clock.Advance(59 * time.Minute)
		w.gh.down = true
		return limited(time.Minute)
	}
	w.run(id, coding)
	w.work()
	w.pass()
	w.clock.Advance(2 * time.Minute)
	w.gh.down = false
	w.pass()
	all, err := w.db.EventsAfter(ctx, 0, nil, 1000)
	w.ok(err)
	tasks := map[string]bool{}
	for _, e := range all {
		if strings.HasPrefix(e.Event.Stream, "task-state/") {
			tasks[e.Event.Stream] = true
		}
	}
	if d := w.get(id); d.State != needsOwner || !strings.Contains(d.Reason, "took too long") || len(tasks) != 1 {
		t.Errorf("%s: %s, after the tasks %v", d.State, d.Reason, tasks)
	}
}

// Each model of the list gets its turn, also when a limit has changed the order.
func TestAFailureAfterALimitGoesToTheNextModel(t *testing.T) {
	w := newWorld(t)
	w.models[code] = []delivery.Model{model("one", "a"), model("two", "b"), model("three", "c")}
	w.models[review] = []delivery.Model{model("four", "reviewer")}
	w.boot()
	id := w.admit()
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		switch n {
		case 1:
			return limited(6 * time.Hour)
		case 2:
			return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Artifacts: []string{}}
		}
		return w.good(n, s)
	}
	w.run(id, ready)
	if len(w.asked) != 4 || w.asked[1].model != "b" || w.asked[2].model != "c" {
		t.Errorf("asked %+v", w.asked)
	}
}

func TestAnIssueThatNoTaskCanCarry(t *testing.T) {
	w := newWorld(t)
	a := approval("label 1")
	a.Body = strings.Repeat("x", runnerproto.MaxMessageBytes)
	d, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	if d = w.run(d.ID, needsOwner); !strings.Contains(d.Reason, "too long") {
		t.Errorf("reason: %s", d.Reason)
	}
}

// Run takes up an approval, and the end of a task, without waiting for a timer.
func TestRunWakesUp(t *testing.T) {
	w := newWorld(t)
	stop, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- w.engine.Run(stop) }()
	until := func(id string, state events.DeliveryStateState) {
		t.Helper()
		late := time.After(10 * time.Second)
		for {
			changed := w.db.Changed()
			if w.get(id).State == state {
				return
			}
			select {
			case <-changed:
			case <-late:
				t.Fatalf("still %s", w.get(id).State)
			}
		}
	}
	id := w.admit()
	until(id, coding)
	w.work()
	until(id, verifying)
	cancel()
	w.ok(<-ended)
}

// The owner pushes a commit that the checks refuse. The label goes at once, not
// only when the coder is done with it.
func TestNoLabelOnACommitThatFailsTheChecks(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	sha := w.push(w.gh.branches[0])
	w.wrong[sha] = runner.Findings{{Title: "too large"}}
	w.agents = func(int, runner.Step) *runner.TaskDone { return nil }
	w.clock.Advance(time.Minute)
	if w.pass(); w.get(id).State != coding || w.gh.pulls[0].Ready {
		t.Errorf("state %s, pull request %+v", w.get(id).State, w.gh.pulls[0])
	}
}

// A push between the last look and the label gets no label.
func TestAPushDuringTheLabel(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	sha := ""
	w.gh.before = func(op string) {
		if op == "show" && sha == "" {
			sha = w.push(w.gh.branches[0])
		}
	}
	if d := w.run(id, ready); d.Head != sha || !slices.Equal(w.gh.labelled, []string{sha}) {
		t.Errorf("ready at %s, labelled %v, want only %s", d.Head, w.gh.labelled, sha)
	}
	w.wantKinds(code, review, review)
}

// Somebody sets the branch back to a commit that had findings. The findings count
// again.
func TestTheBranchGoesBack(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	first := ""
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Kind == review && first == "" {
			first = string(*s.Head)
			return finds(s, "an error is dropped")
		}
		return w.good(n, s)
	}
	w.run(id, ready)
	w.gh.push(w.gh.branches[0], first)
	w.agents = func(int, runner.Step) *runner.TaskDone { return nil }
	for range 3 {
		w.clock.Advance(time.Minute)
		if d := w.get(id); d.State != ready && d.State != verifying {
			t.Fatal("a short delay at GitHub counts as a push")
		}
		if w.pass(); w.gh.pulls[0].Ready {
			t.Error("the label is on a commit with findings")
		}
	}
	if d := w.get(id); d.State != coding || d.Head != first || len(d.Findings) != 1 || w.gh.pulls[0].Ready {
		t.Errorf("%s at %s with %v, pull request %+v", d.State, d.Head, d.Findings, w.gh.pulls[0])
	}

	// The same before GitHub has shown the newest commit.
	w = newWorld(t)
	id = w.admit()
	first = ""
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Kind == review && first == "" {
			first = string(*s.Head)
			return finds(s, "an error is dropped")
		}
		done := w.good(n, s)
		if s.Kind == code && n == 3 {
			w.gh.push(s.Branch, first)
		}
		return done
	}
	w.run(id, ready)
	w.wantKinds(code, review, code, code, review)
}

// A coder pushes a commit and then fails. The next one goes on from
// there, and neither of their vendors reviews the code.
func TestACommitThatNobodyReportedHasAnAuthor(t *testing.T) {
	w := newWorld(t)
	w.models[code] = append(w.models[code], model("two", "other coder"))
	w.models[review] = append(w.models[review], model("three", "third"))
	w.boot()
	id := w.admit()
	lost := ""
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n == 1 {
			lost = w.push(s.Branch)
			return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Summary: "no title", Artifacts: []string{}, Result: &runner.StepResult{Kind: s.Kind, Head: new(runner.Commit(lost))}}
		}
		return w.good(n, s)
	}
	w.run(id, ready)
	if got := string(*w.asked[1].Head); got != lost {
		t.Errorf("the second coder starts at %s, want %s", got, lost)
	}
	if w.asked[1].model != "other coder" || w.asked[2].model != "third" {
		t.Errorf("then coded by %s, reviewed by %s", w.asked[1].model, w.asked[2].model)
	}
}

// The commit of a task that the delivery gave up comes late.
func TestALateCommitHasAnAuthor(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	w.models[code] = []delivery.Model{model("two", "other coder")}
	w.boot()
	_, err := w.engine.Retry(ctx, id, "Less.", "")
	w.ok(err)
	w.agents = func(int, runner.Step) *runner.TaskDone { return nil }
	w.pass()
	open, err := w.db.OpenTasks(ctx)
	w.ok(err)
	if len(open) != 1 {
		t.Fatalf("%d open tasks", len(open))
	}
	w.take(open[0]) // a runner has it, and it does not end in time
	w.run(id, needsOwner)
	sha := w.push(w.gh.branches[0])
	w.clock.Advance(time.Minute)
	w.pass()
	if d := w.get(id); d.State != needsOwner || d.Head != sha || !strings.Contains(d.Reason, "took too long") {
		t.Errorf("a late commit moves it to %s at %s: %s", d.State, d.Head, d.Reason)
	}
	w.agents = w.good
	_, err = w.engine.Retry(ctx, id, "", "")
	w.ok(err)
	if d := w.run(id, needsOwner); !strings.Contains(d.Reason, "one and two") {
		t.Errorf("reason: %s", d.Reason)
	}
}

// Somebody cancels a coding task after its push. The commit alone does not start the
// delivery again.
func TestACancelledCoderStaysCancelled(t *testing.T) {
	for _, shown := range []bool{true, false} { // whether there is a pull request
		w := newWorld(t)
		id := w.admit()
		if shown {
			w.run(id, ready)
			_, err := w.engine.Retry(ctx, id, "Less.", "")
			w.ok(err)
		}
		w.cancelled = true
		w.run(id, needsOwner)
		w.cancelled = false
		for range 5 {
			w.clock.Advance(time.Minute)
			w.pass()
		}
		sha := fmt.Sprintf("%040x", w.sha)
		if d := w.get(id); d.State != needsOwner || d.Head != sha || d.Reason != "the task was cancelled" {
			t.Errorf("%s at %s, want %s: %s", d.State, d.Head, sha, d.Reason)
		}
		_, err := w.engine.Retry(ctx, id, "", "")
		w.ok(err)
		w.run(id, ready)
	}
}

// What the owner decides while the engine is at work waits until that is done, so a
// cancelled delivery does nothing at GitHub any more and knows its pull request.
func TestCancelDuringAStep(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	answer, waits := make(chan error, 1), make(chan bool, 1)
	w.engine.OnWait(func() { waits <- true })
	w.gh.before = func(op string) {
		if op != "open" {
			t.Errorf("%s after the cancel", op)
			return
		}
		go func() {
			_, err := w.engine.Cancel(ctx, id, "")
			answer <- err
		}()
		select { // only an engine that does not make it wait answers here
		case err := <-answer:
			answer <- err
			t.Error("the delivery is cancelled, and its pull request opens now")
		case <-waits:
		}
	}
	for range 3 {
		w.pass()
		w.work()
	}
	w.ok(<-answer)
	w.pass()
	if d := w.get(id); d.State != cancelled || d.Pull != w.gh.pulls[0].Number {
		t.Errorf("%s with pull request %d", d.State, d.Pull)
	}
}

// secondLook is a clock that calls a function at the second question after the limit:
// the engine has then looked at the task, and is about to give up.
type secondLook struct {
	*clock.Fake
	limit time.Time
	asked int
	f     func()
}

func (c *secondLook) Now() time.Time {
	now := c.Fake.Now()
	if !now.Before(c.limit) {
		if c.asked++; c.asked == 2 {
			c.f()
		}
	}
	return now
}

// A task ends at the moment at which the engine gives it up. Its result counts.
func TestATaskEndsAtItsLimit(t *testing.T) {
	w := newWorld(t)
	var finish func()
	ticks := &secondLook{Fake: w.clock, limit: w.clock.Now().Add(time.Hour), f: func() { finish() }}
	w.ticks = ticks
	w.ok(w.db.Close())
	w.boot()
	id := w.admit()
	w.pass()
	tasks, err := w.db.OpenTasks(ctx)
	w.ok(err)
	// It runs since before the limit: no task starts after it.
	done := w.agents(1, *tasks[0].Spec.Step)
	done.LeaseID = w.take(tasks[0]).LeaseID
	finish = func() { w.ok(w.db.Finish(ctx, w.runner, done)) }
	_, _, err = w.db.Heartbeat(ctx, w.runner, []events.Ulid{done.LeaseID}, w.clock.Now().Add(2*time.Hour))
	w.ok(err)
	w.clock.Advance(time.Hour)
	w.pass()
	if d := w.get(id); d.State != verifying || ticks.asked < 2 {
		t.Errorf("%s after %d questions: %s", d.State, ticks.asked, d.Reason)
	}
}

// A finding that the store could not read again is refused, and holds up only its own
// delivery.
func TestABadFindingStopsNothingElse(t *testing.T) {
	w := newWorld(t)
	bad := w.admit()
	w.wrong["0000000000000000000000000000000000000001"] = runner.Findings{{Title: ""}}
	w.pass()
	w.work()
	w.pass()
	a := approval("label 2")
	a.Issue = 8
	good, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	w.run(good.ID, ready)
	if d := w.run(bad, needsOwner); !strings.Contains(d.Reason, "title") {
		t.Errorf("reason: %s", d.Reason)
	}
}

func TestEvidenceOfATooLongPlanIsKept(t *testing.T) {
	w := newWorld(t)
	w.agents = func(_ int, s runner.Step) *runner.TaskDone {
		return returns(runner.StepResult{Kind: s.Kind, Plan: new(strings.Repeat("x", runnerproto.MaxMessageBytes))})
	}
	a := approval("label 1")
	a.Level = "L1"
	d, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	d = w.run(d.ID, needsOwner)
	if results, err := w.db.DeliveryResults(ctx, d.ID); err != nil || len(results) != 1 || results[0].Kind != "plan" {
		t.Errorf("%d results, %v; reason %s", len(results), err, d.Reason)
	}
}

// The issue was approved for one repository, so the work goes nowhere else.
func TestTheRepositoryStays(t *testing.T) {
	w := newWorld(t)
	a := approval("label 1")
	a.Repo = "acme/other"
	if _, _, err := w.engine.Admit(ctx, a); !errors.Is(err, store.ErrWrongRepo) {
		t.Errorf("an issue of another repository: %v", err)
	}
	id := w.admit()
	p, err := w.db.Project(ctx, "web", 0)
	w.ok(err)
	moved := p.Spec
	moved.Repo = "https://github.com/acme/other.git"
	if _, _, err := w.db.ApplyProject(ctx, moved, "test", "test"); !errors.Is(err, store.ErrRepoInUse) {
		t.Errorf("the repository changes under an open delivery: %v", err)
	}
	branch := p.Spec
	branch.Branch = "next"
	w.save(branch)
	_, err = w.engine.Cancel(ctx, id, "")
	w.ok(err)
	w.save(moved)
}

// A finished review counts while GitHub is down, also after its limit, and the other
// deliveries go on.
func TestAFinishedTaskWhileGitHubIsDown(t *testing.T) {
	w := newWorld(t)
	first := w.admit()
	for range 2 {
		w.pass()
		w.work()
	}
	w.gh.down = true
	w.clock.Advance(2 * time.Hour)
	a := approval("label 2")
	a.Issue = 8
	second, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	w.pass()
	if d := w.get(second.ID); d.State != coding {
		t.Errorf("the other delivery is %s", d.State)
	}
	if results, err := w.db.DeliveryResults(ctx, first); err != nil || len(results) != 3 || results[2].Kind != "review" {
		t.Errorf("results %v, %v: want code, checks and review", results, err)
	}
	// A failed coder asks GitHub for its commit, and that is down too.
	w.agents = func(int, runner.Step) *runner.TaskDone {
		return &runner.TaskDone{Status: runner.TaskDoneStatusDone, Artifacts: []string{}, Result: &runner.StepResult{Kind: code}}
	}
	w.lose = true
	from := w.clock.Now()
	if d := w.run(second.ID, needsOwner); !strings.Contains(d.Reason, "GitHub is down") || w.clock.Now().Sub(from) > 20*time.Minute {
		t.Errorf("after %s, reason: %s", w.clock.Now().Sub(from), d.Reason)
	}
}

// A runner is lost after its push, and GitHub does not show the commit before the
// next coder has failed too.
func TestALostCommitHasAnAuthor(t *testing.T) {
	for _, next := range []string{"two", "one"} { // of another vendor than the lost one, and of the same
		w := newWorld(t)
		w.models[code] = []delivery.Model{model("two", "other coder")}
		w.boot()
		id := w.admit()
		w.run(id, ready)
		w.models[code] = []delivery.Model{model("one", "coder"), model(next, "next coder")}
		w.boot()
		_, err := w.engine.Retry(ctx, id, "Less.", "")
		w.ok(err)
		w.agents = func(_ int, s runner.Step) *runner.TaskDone {
			if w.lose = !w.gh.hidden; w.lose {
				w.push(s.Branch)
				w.gh.hidden = true
			}
			return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Artifacts: []string{}}
		}
		w.run(id, needsOwner)
		w.wantKinds(code, review, code, code)
		w.gh.hidden, w.agents, w.lose = false, w.good, false
		w.clock.Advance(time.Minute)
		w.pass()
		if d := w.get(id); !slices.Contains(d.Coders, "one") || !slices.Contains(d.Coders, "two") {
			t.Errorf("the commit is by %v", d.Coders)
		}
	}
}

// The branch goes back to a commit whose review was interrupted, after another vendor
// has written the newest code.
func TestAnOldCommitKeepsItsAuthor(t *testing.T) {
	for _, more := range []bool{false, true} { // whether the owner adds a commit to it
		w := newWorld(t)
		w.models[review] = append(w.models[review], model("three", "third"))
		id := w.admit()
		old := ""
		w.agents = func(n int, s runner.Step) *runner.TaskDone {
			if s.Kind == review && old == "" {
				old = string(*s.Head)
				w.push(s.Branch) // by the owner, while the review runs
				return nil
			}
			if s.Kind == review && string(*s.Head) != old && n == 2 {
				w.models[code] = []delivery.Model{model("two", "other coder")}
				w.db.Close() //nolint:errcheck // opened again at once
				w.boot()
				return finds(s, "an error is dropped")
			}
			return w.good(n, s)
		}
		w.run(id, ready)
		if got := w.asked[2].model + ", " + w.asked[3].model; got != "other coder, same" {
			t.Fatalf("then worked %s", got)
		}
		w.gh.push(w.gh.branches[0], old)
		if more {
			old = w.push(w.gh.branches[0])
		}
		for range 4 {
			w.clock.Advance(time.Minute)
			w.pass()
		}
		w.run(id, ready)
		if last := w.asked[len(w.asked)-1]; last.Kind != review || string(*last.Head) != old || last.model != "third" {
			t.Errorf("last: %s of %s by %s, want a review of %s by who wrote nothing", last.Kind, *last.Head, last.model, old)
		}
	}
}

// A cancelled delivery leaves no label behind, whenever the cancel comes and although
// GitHub is down then.
func TestCancelTakesTheLabelAway(t *testing.T) {
	for _, retry := range []bool{false, true} {
		w := newWorld(t)
		id := w.admit()
		w.run(id, ready)
		if retry {
			_, err := w.engine.Retry(ctx, id, "Less.", "")
			w.ok(err)
		}
		w.gh.down = true
		_, err := w.engine.Cancel(ctx, id, "")
		w.ok(err)
		next := w.pass()
		w.ok(w.db.Close())
		w.boot()
		w.gh.down = false
		w.clock.Advance(next.Sub(w.clock.Now()))
		if w.pass(); w.gh.pulls[0].Ready || w.get(id).State != cancelled {
			t.Errorf("after a retry %t: %s, pull request %+v", retry, w.get(id).State, w.gh.pulls[0])
		}
		if next := w.pass(); !next.IsZero() {
			t.Error("the engine still looks at a delivery that is over")
		}
	}
}

// The owner closes the pull request of a cancelled or a ready delivery. The label goes
// too, because the pull request can be opened again.
func TestAClosedPullRequestLosesTheLabel(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		w := newWorld(t)
		id := w.admit()
		w.run(id, ready)
		if cancel {
			_, err := w.engine.Cancel(ctx, id, "")
			w.ok(err)
		}
		w.gh.pulls[0].State = delivery.PullClosed
		w.clock.Advance(time.Minute)
		w.pass()
		if next := w.pass(); w.gh.pulls[0].Ready || !next.IsZero() {
			t.Errorf("cancelled %t: pull request %+v, next look %s", cancel, w.gh.pulls[0], next)
		}
	}
}

// The label of a commit that is not ready any more cannot be taken away. The owner
// hears of it.
func TestALabelThatSticks(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	w.gh.sticks = true
	w.push(w.gh.branches[0])
	w.clock.Advance(time.Minute)
	if w.pass(); w.get(id).State != verifying {
		t.Errorf("still %s", w.get(id).State)
	}
	if d := w.run(id, needsOwner); !strings.Contains(d.Reason, "the label cannot be taken away") {
		t.Errorf("reason: %s", d.Reason)
	}
	w.gh.sticks = false
	w.run(id, ready)
}

// A slow check of one delivery does not hold up what the owner does with another.
func TestASlowDeliveryHoldsUpOnlyItself(t *testing.T) {
	w := newWorld(t)
	slow := w.admit()
	a := approval("label 2")
	a.Issue = 8
	other, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	checks, end := make(chan bool), make(chan bool)
	w.checks = func(context.Context, store.Delivery) {
		checks <- true
		<-end
	}
	w.pass()
	w.work()
	passed := make(chan error, 1)
	go func() {
		_, err := w.engine.Pass(ctx)
		passed <- err
	}()
	<-checks
	if _, err := w.engine.Cancel(ctx, other.ID, ""); err != nil {
		t.Errorf("cancel of another delivery: %v", err)
	}
	impatient, cancel := context.WithCancel(ctx)
	w.engine.OnWait(cancel)
	if _, err := w.engine.Cancel(impatient, slow, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("who does not want to wait any more gets %v", err)
	}
	close(end)
	w.ok(<-passed)
}

// The change goes to the branch that the project had at the approval. A pull request
// that somebody sends to another branch was not checked for that one.
func TestTheBaseStays(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	p, err := w.db.Project(ctx, "web", 0)
	w.ok(err)
	p.Spec.Branch = "next"
	w.save(p.Spec)
	w.run(id, ready) // the fake GitHub has only trunk
	if w.asked[0].Base != "trunk" {
		t.Errorf("the coder starts from %s", w.asked[0].Base)
	}
	w.gh.pulls[0].Base = "next"
	w.clock.Advance(time.Minute)
	w.pass()
	if d := w.get(id); d.State != needsOwner || !strings.Contains(d.Reason, "goes to next") || w.gh.pulls[0].Ready {
		t.Errorf("%s: %s, pull request %+v", d.State, d.Reason, w.gh.pulls[0])
	}
	w.gh.pulls[0].Base = "trunk"
	_, err = w.engine.Retry(ctx, id, "", "")
	w.ok(err)
	w.run(id, ready)
	w.wantKinds(code, review)
}

func TestNoLevelIsNoPass(t *testing.T) {
	w := newWorld(t)
	w.level = ""
	id := w.admit()
	if d := w.run(id, needsOwner); d.Resume != checking || !strings.Contains(d.Reason, "risk level") {
		t.Errorf("resumes at %s, reason: %s", d.Resume, d.Reason)
	}
}

// One record that cannot be read does not hide the others.
func TestAnUnreadableDeliveryHidesNoOther(t *testing.T) {
	w := newWorld(t)
	bad := w.admit()
	db, err := sql.Open("sqlite", w.path)
	w.ok(err)
	_, err = db.ExecContext(ctx, "UPDATE deliveries SET coders = 'x'")
	w.ok(errors.Join(err, db.Close()))
	if _, err := w.db.Delivery(ctx, bad); err == nil {
		t.Fatal("the record can be read")
	}
	a := approval("label 2")
	a.Issue = 8
	good, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	w.pass()
	if d := w.get(good.ID); d.State != coding {
		t.Errorf("the other delivery is %s", d.State)
	}
}

// A delivery that always has one more move stops no other one.
func TestADeliveryThatMovesWithoutEnd(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	a := approval("label 2")
	a.Issue = 8
	other, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	w.gh.look = func() { w.push(w.gh.branches[0]) }
	w.clock.Advance(time.Minute)
	w.pass()
	rev := w.get(id).Rev
	if w.pass(); w.get(id).Rev != rev {
		t.Error("it goes on at once in the next pass")
	}
	if d := w.get(other.ID); d.State != coding {
		t.Errorf("the other delivery is %s", d.State)
	}
}

// A lost coder leaves a commit on the branch, on top of old code that no review has read.
// Who wrote that does not review it either.
func TestALostCommitCanHaveOldCode(t *testing.T) {
	w := newWorld(t)
	w.models[review] = append(w.models[review], model("three", "third"))
	id := w.admit()
	first := true
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if s.Kind == review && first {
			first = false
			w.push(s.Branch) // by the owner, while the first commit of vendor one is reviewed
			return nil
		}
		return w.good(n, s)
	}
	w.run(id, ready)
	w.models[code] = []delivery.Model{model("two", "other coder")}
	w.boot()
	_, err := w.engine.Retry(ctx, id, "Less.", "")
	w.ok(err)
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		w.lose = s.Kind == code && !w.lose
		return w.good(n, s)
	}
	w.run(id, ready)
	if last := w.asked[len(w.asked)-1]; last.model != "third" {
		t.Errorf("%s reviews it", last.model)
	}
}

// A task that nobody took has pushed nothing: what the owner pushes after its cancel
// goes on as ever.
func TestAPushAfterACancelledTaskThatNeverRan(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	_, err := w.engine.Retry(ctx, id, "Less.", "")
	w.ok(err)
	_, _, err = w.db.Cancel(ctx, w.get(id).TaskID)
	w.ok(err)
	w.run(id, needsOwner)
	sha := w.push(w.gh.branches[0])
	if d := w.run(id, ready); d.Head != sha {
		t.Errorf("ready at %s, want %s", d.Head, sha)
	}
}

// The commit of a lost coder shows up when the delivery already waits for the owner.
// The next coder goes on from it, also when the owner is faster than the next look.
func TestALostCommitThatShowsUpLate(t *testing.T) {
	for _, pull := range []bool{false, true} { // whether there is a pull request
		for _, looked := range []bool{false, true} {
			w := newWorld(t)
			id := w.admit()
			if pull {
				w.run(id, ready)
				_, err := w.engine.Retry(ctx, id, "Less.", "")
				w.ok(err)
			}
			w.lose = true
			w.agents = func(n int, s runner.Step) *runner.TaskDone {
				w.gh.down = true
				return w.good(n, s)
			}
			w.run(id, needsOwner)
			sha, asked := w.gh.heads[delivery.Branch(w.get(id))], len(w.asked)
			if _, err := w.engine.Retry(ctx, id, "", ""); err == nil || w.get(id).State != needsOwner {
				t.Errorf("a retry that cannot look for the commit: %v, now %s", err, w.get(id).State)
			}
			w.gh.down, w.lose, w.agents = false, false, w.good
			if looked {
				w.clock.Advance(time.Minute)
				w.pass()
			}
			_, err := w.engine.Retry(ctx, id, "", "")
			w.ok(err)
			w.run(id, ready)
			if next := w.asked[asked]; next.Kind != code || next.Head == nil || string(*next.Head) != sha {
				t.Errorf("pull request %t, looked %t: the next step is %s from %v, want code from %s", pull, looked, next.Kind, next.Head, sha)
			}
		}
	}
}

// The record of a coding task cannot be read after its push. Its vendor still counts as
// an author of the commit.
func TestAnUnreadableCoderIsAnAuthor(t *testing.T) {
	w := newWorld(t)
	w.models[code] = []delivery.Model{model("two", "other coder")}
	w.boot()
	id := w.admit()
	w.run(id, ready)
	w.models[code] = []delivery.Model{model("two", "other coder"), model("one", "coder")}
	w.boot()
	_, err := w.engine.Retry(ctx, id, "Less.", "")
	w.ok(err)
	w.agents = func(int, runner.Step) *runner.TaskDone {
		return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Artifacts: []string{}}
	}
	w.pass()
	w.work()
	w.pass()
	w.agents = w.good
	w.work()
	db, err := sql.Open("sqlite", w.path)
	w.ok(err)
	_, err = db.ExecContext(ctx, "UPDATE tasks SET result = 'x' WHERE id = ?", w.get(id).TaskID)
	w.ok(errors.Join(err, db.Close()))
	if _, err := w.db.Task(ctx, w.get(id).TaskID); !errors.Is(err, store.ErrUnreadable) {
		t.Fatalf("the task can be read: %v", err)
	}
	for range 4 {
		w.pass()
		w.clock.Advance(time.Minute)
	}
	if d := w.get(id); d.State != needsOwner || d.Head != fmt.Sprintf("%040x", w.sha) || !slices.Contains(d.Coders, "one") {
		t.Errorf("%s at %s by %v: %s", d.State, d.Head, d.Coders, d.Reason)
	}
}

// Somebody opens a second pull request for the branch. The label of the first one still
// goes.
func TestAnotherPullRequestOfTheBranch(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	w.gh.sticks = true
	w.gh.pulls[0].State = delivery.PullClosed
	w.clock.Advance(time.Minute)
	w.pass()
	w.gh.sticks = false
	first := w.gh.pulls[0]
	w.gh.pulls = []*delivery.Pull{{Number: 99, State: delivery.PullOpen, Head: first.Head, Base: "trunk"}, first}
	w.gh.branches = append(w.gh.branches, w.gh.branches[0])
	w.clock.Advance(time.Minute)
	if w.pass(); first.Ready {
		t.Error("the label stays on the first pull request")
	}
}

// A runner names a commit whose push it did not see the end of. Only what GitHub shows
// counts, at once or later.
func TestACommitThatMayBePushed(t *testing.T) {
	missing := strings.Repeat("e", 40)
	names := func(s runner.Step) *runner.TaskDone {
		return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Summary: "nobody answered", Artifacts: []string{}, Result: &runner.StepResult{Kind: s.Kind, Head: new(runner.Commit(missing))}}
	}
	w := newWorld(t)
	id := w.admit()
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n == 1 {
			return names(s)
		}
		return w.good(n, s)
	}
	if d := w.run(id, ready); d.Head == missing || w.asked[1].Head != nil {
		t.Errorf("ready at %s, the second coder started at %v", d.Head, w.asked[1].Head)
	}

	// The push arrives when the delivery already waits for the owner.
	w = newWorld(t)
	id = w.admit()
	w.agents = func(_ int, s runner.Step) *runner.TaskDone { return names(s) }
	if d := w.run(id, needsOwner); d.Head != "" {
		t.Errorf("it goes on from %s, which is nowhere", d.Head)
	}
	w.gh.push(delivery.Branch(w.get(id)), missing)
	w.clock.Advance(time.Minute)
	w.pass()
	if d := w.get(id); d.State != needsOwner || d.Head != missing {
		t.Errorf("%s at %q", d.State, d.Head)
	}
	w.agents = w.good
	_, err := w.engine.Retry(ctx, id, "", "")
	w.ok(err)
	w.run(id, ready)
	if got := w.asked[2].Head; got == nil || string(*got) != missing {
		t.Errorf("the next coder starts at %v", got)
	}
}

// The runner dies after its push. The next attempt finds the branch moved and does not
// work, and the delivery goes on from the commit.
func TestRunnerDiesAfterItsPush(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	pushed := ""
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		switch {
		case pushed == "":
			tasks, err := w.db.OpenTasks(ctx)
			w.ok(err)
			w.take(tasks[0])
			pushed = w.push(s.Branch)
			w.clock.Advance(lease)
			_, err = w.db.Expire(ctx, 3)
			w.ok(err)
			return nil
		case s.Kind == code && s.Head == nil:
			return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Summary: "somebody else changed the branch", Artifacts: []string{}}
		}
		return w.good(n, s)
	}
	w.run(id, ready)
	w.wantKinds(code, code, review)
	if got := w.asked[1].Head; got == nil || string(*got) != pushed {
		t.Errorf("the next coder starts at %v, want %s", got, pushed)
	}
}

// Somebody else pushes while the first coder works. That coder names no commit, and the
// next one goes on from what is there.
func TestAnotherCommitOnANewBranch(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	other := ""
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n == 1 {
			other = w.push(s.Branch)
			return &runner.TaskDone{Status: runner.TaskDoneStatusFailed, Summary: "somebody else changed the branch", Artifacts: []string{}}
		}
		return w.good(n, s)
	}
	w.run(id, ready)
	if got := w.asked[1].Head; got == nil || string(*got) != other {
		t.Errorf("the next coder starts at %v, want %s", got, other)
	}
}

// A coding task that waits in the queue until the step is over has run nothing, so its vendor
// is no author. A task of the same vendor that did run before it stays.
func TestAQueuedTaskIsNoAuthor(t *testing.T) {
	w := newWorld(t)
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n > 1 {
			w.lose = false
			return nil // no runner takes it
		}
		return &runner.TaskDone{Status: runner.TaskDoneStatusDone, Artifacts: []string{}}
	}
	w.lose = true // the runner of the first task is lost, so it may have pushed
	id := w.admit()
	d := w.run(id, needsOwner)
	if !strings.Contains(d.Reason, "this took too long") || len(w.asked) != 1 {
		t.Fatalf("%d tasks, reason: %s", len(w.asked), d.Reason)
	}
	if want := []string{"one"}; !slices.Equal(d.Trying, want) {
		t.Errorf("trying %v, want %v: only the task that ran counts", d.Trying, want)
	}
}

// A queued task is cancelled while GitHub is down, so nobody can look for its commit.
func TestACancelledQueuedTaskIsNoAuthor(t *testing.T) {
	w := newWorld(t)
	w.agents = func(n int, s runner.Step) *runner.TaskDone {
		if n > 1 {
			tasks, err := w.db.OpenTasks(ctx)
			w.ok(err)
			for _, task := range tasks {
				_, _, err := w.db.Cancel(ctx, task.ID)
				w.ok(err)
			}
			w.gh.down, w.lose = true, false
			return nil
		}
		return &runner.TaskDone{Status: runner.TaskDoneStatusDone, Artifacts: []string{}}
	}
	w.lose = true // the runner of the first task is lost, so it may have pushed
	id := w.admit()
	d := w.run(id, needsOwner)
	if want := []string{"one"}; !slices.Equal(d.Trying, want) {
		t.Errorf("trying %v, want %v: the entry of the earlier task stays, the cancelled one goes", d.Trying, want)
	}
}

// A gate that failed is kept also when the task is cancelled and GitHub is down at the same
// time, so that an older pass of the commit cannot count again.
func TestAFailedGateIsKeptWhileGitHubIsDown(t *testing.T) {
	w := newWorld(t)
	w.gated([]project.Gate{{Name: new("verify"), Run: new("make verify")}}, func(int) []runner.GateResult {
		return []runner.GateResult{{Name: "verify", Output: new("red")}}
	})
	id := w.admit()
	w.cancelled, w.gh.down = true, true
	w.pass() // the coder is asked
	w.work()
	w.pass()
	results, err := w.db.DeliveryResults(ctx, id)
	w.ok(err)
	if len(results) == 0 || results[len(results)-1].Kind != "code" || results[len(results)-1].Pass {
		t.Errorf("the failed gate is not kept: %+v", results)
	}
	// When GitHub answers again, the commit that the coder pushed is still taken over.
	w.gh.down = false
	w.clock.Advance(time.Hour)
	for range 5 {
		w.pass()
	}
	if got := w.get(id).Head; got != w.gh.heads[delivery.Branch(w.get(id))] {
		t.Errorf("the pushed commit is not taken over: the delivery is at %q", got)
	}
}

// The button of a page that is behind is for where the delivery stopped then.
func TestARetryForAnEarlierStop(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	stopped := func() time.Time {
		d, err := w.db.DeliverySummary(ctx, id)
		w.ok(err)
		return d.UpdatedAt
	}
	newID := func() string { return ulid.MustNew(ulid.Timestamp(w.clock.Now()), rand.Reader).String() }
	first, change := stopped(), newID()
	for range 2 { // the second one is asked because the answer was lost
		_, err := w.engine.RetryShown(ctx, id, "Less.", change, first)
		w.ok(err)
	}
	w.clock.Advance(time.Minute)
	w.run(id, ready)
	before, err := w.db.Delivery(ctx, id)
	w.ok(err)
	if _, err := w.engine.RetryShown(ctx, id, "Less.", newID(), first); !errors.Is(err, delivery.ErrMovedOn) {
		t.Errorf("it stopped again since: %v", err)
	}
	if now, err := w.db.Delivery(ctx, id); err != nil || now.Rev != before.Rev {
		t.Errorf("revision %d after %d, %v", now.Rev, before.Rev, err)
	}
	if _, err := w.engine.RetryShown(ctx, id, "Less.", newID(), stopped()); err != nil {
		t.Errorf("the stop that is there: %v", err)
	}
}
