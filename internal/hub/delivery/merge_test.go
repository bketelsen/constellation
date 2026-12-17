package delivery_test

import (
	"context"
	"crypto/rand"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// rule turns a merge rule on, or off with "".
func (w *world) rule(upTo string) {
	w.t.Helper()
	seen, err := w.db.MergeRuleChanges(ctx, repo, "trunk")
	w.ok(err)
	w.ok(w.engine.SetMergeRule(ctx, repo, "trunk", upTo, seen, "phone", newID()))
}

func (w *world) tries(id string) []store.MergeTry {
	w.t.Helper()
	all, err := w.db.MergeTries(ctx, id)
	w.ok(err)
	return all
}

// Without a rule for exactly this repository and branch, the Hub never asks for a merge.
func TestNothingMergesWithoutARule(t *testing.T) {
	for name, set := range map[string]func(*world){
		"no rule":        func(*world) {},
		"one turned off": func(w *world) { w.rule("L3"); w.rule("") },
		"another branch": func(w *world) {
			w.ok(w.db.SetMergeRule(ctx, store.MergeRule{Repo: repo, Base: "main", UpTo: "L3", Browser: "phone"}, store.Change{}))
		},
		"another repository": func(w *world) {
			w.ok(w.db.SetMergeRule(ctx, store.MergeRule{Repo: "acme/webs", Base: "trunk", UpTo: "L3", Browser: "phone"}, store.Change{}))
		},
	} {
		for _, level := range []string{"L1", "L2", "L3", "L4"} {
			w := newWorld(t)
			w.level = level
			set(w)
			id := w.admit()
			d := w.run(id, ready)
			for range 5 {
				w.clock.Advance(time.Hour)
				w.pass()
			}
			if d = w.get(id); d.State != ready || len(w.gh.merges) != 0 || len(w.tries(id)) != 0 || d.Reason != "a decision on pull request 40" || !w.gh.pulls[0].Ready {
				t.Errorf("%s, %s: %s (%s), merges %v", name, level, d.State, d.Reason, w.gh.merges)
			}
		}
	}
}

func TestARuleMerges(t *testing.T) {
	for upTo, levels := range map[string]string{"L3": "L3 L4", "L4": "L4"} {
		for _, level := range []string{"L1", "L2", "L3", "L4"} {
			w := newWorld(t)
			w.level = level
			w.rule(upTo)
			id := w.admit()
			if !strings.Contains(levels, level) {
				d := w.run(id, ready)
				if want := "a decision on pull request 40. The Hub did not merge it: the change is " + level + ", and the rule is up to " + upTo; d.Reason != want || len(w.gh.merges) != 0 || !w.gh.pulls[0].Ready {
					t.Errorf("up to %s, %s: %q, merges %v", upTo, level, d.Reason, w.gh.merges)
				}
				continue
			}
			d := w.run(id, merged)
			if want := []string{d.Head + " fix: cache the page (#40)"}; !slices.Equal(w.gh.merges, want) {
				t.Errorf("up to %s, %s: asked for %q, want %q", upTo, level, w.gh.merges, want)
			}
			if want := "Fixes #7\n\nPull request: https://github.com/acme/web/pull/40"; w.gh.message != want || w.gh.upTo != upTo {
				t.Errorf("the message is %q, want %q, by a rule up to %s, want %s", w.gh.message, want, w.gh.upTo, upTo)
			}
			if len(w.gh.labelled) != 0 {
				t.Error("the label calls the owner to something that the Hub merges")
			}
			if tries := w.tries(id); len(tries) != 1 || tries[0].Head != d.Head || tries[0].AskedAt.IsZero() || tries[0].Refused != "" || tries[0].Rule.Browser != "phone" {
				t.Errorf("stored: %+v", tries)
			}
		}
	}
}

// A delivery that is ready waits for the owner, also when a rule comes later.
func TestARuleIsNotForWhatIsReady(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	w.rule("L3")
	for range 5 {
		w.clock.Advance(time.Hour)
		w.pass()
	}
	if d := w.get(id); d.State != ready || len(w.gh.merges) != 0 {
		t.Errorf("%s, merges %v", d.State, w.gh.merges)
	}

	// Also after it has stopped, at the same commit.
	w.gh.pulls[0].Ready, w.gh.pulls[0].HiddenBy = false, "bot[bot]"
	w.run(id, needsOwner)
	_, err := w.engine.Retry(ctx, id, "", newID())
	w.ok(err)
	if d := w.run(id, ready); len(w.gh.merges) != 0 || !strings.Contains(d.Reason, "only after this commit had passed") {
		t.Errorf("%q, merges %v", d.Reason, w.gh.merges)
	}

	// Also when CI has failed at it since, and somebody has sent the branch back to it.
	first := w.get(id).Head
	_, err = w.engine.Retry(ctx, id, "", newID())
	if err == nil {
		t.Error("a ready delivery goes on without a note")
	}
	w.gh.pulls[0].Ready = false
	w.run(id, needsOwner)
	_, err = w.engine.Retry(ctx, id, "", newID())
	w.ok(err)
	w.gh.ci[first] = delivery.CI{Failed: runner.Findings{{Title: "a test fails"}}}
	w.run(id, coding)
	delete(w.gh.ci, first)
	w.rule("")
	w.run(id, ready)
	w.rule("L3")
	w.gh.push(w.gh.branches[0], first)
	for w.get(id).Head != first {
		w.clock.Advance(time.Minute)
		w.pass()
	}
	if d := w.run(id, ready); d.Head != first || len(w.gh.merges) != 0 {
		t.Errorf("at %s: %q, merges %v", d.Head, d.Reason, w.gh.merges)
	}

	// And when it was about to be ready.
	w = newWorld(t)
	id = w.admit()
	w.gh.before = func(op string) {
		if op == "show" {
			w.gh.before = nil
			w.rule("L3")
		}
	}
	w.gh.refuses = true
	for w.gh.before != nil {
		next := w.pass()
		if !w.work() {
			w.clock.Advance(next.Sub(w.clock.Now()))
		}
	}
	w.gh.refuses = false
	if w.run(id, ready); len(w.gh.merges) != 0 {
		t.Errorf("merges %v", w.gh.merges)
	}

	// Or stopped just before that, because the label could not be set.
	w = newWorld(t)
	id = w.admit()
	w.gh.refuses = true
	w.run(id, needsOwner)
	w.rule("L3")
	w.gh.refuses = false
	_, err = w.engine.Retry(ctx, id, "", newID())
	w.ok(err)
	if d := w.run(id, ready); len(w.gh.merges) != 0 {
		t.Errorf("%q, merges %v", d.Reason, w.gh.merges)
	}
}

// Each of these is true only after the rule has taken the commit up, or is nothing that the reviews
// and CI look at.
func TestWhatARuleDoesNotMerge(t *testing.T) {
	for name, c := range map[string]struct {
		change func(w *world, id string)
		why    string
	}{
		"CI tested nothing": {func(w *world, id string) { w.gh.ci[w.get(id).Head] = delivery.CI{} }, "no check that runs by itself"},
		"turned off":        {func(w *world, _ string) { w.rule("") }, "turned off"},
		"changed":           {func(w *world, _ string) { w.rule("L4") }, "changed"},
		"changed and back":  {func(w *world, _ string) { w.rule(""); w.rule("L3") }, "changed"},
		"a stricter list":   {func(w *world, _ string) { w.level = "L2" }, "the change is L2"},
		"no files":          {func(w *world, _ string) { w.gh.files = nil }, "no changed file"},
		"a draft":           {func(w *world, _ string) { w.gh.pulls[0].Draft = true }, "draft"},
		"changes asked for": {func(w *world, _ string) { w.gh.mayMerge = stays("bob asked for changes") }, "bob asked for changes"},
		"refused for good": {func(w *world, _ string) {
			w.gh.merging = func() (bool, error) { return false, stays("the GitHub App needs the permission")() }
		}, "needs the permission"},
		"refused for long": {func(w *world, _ string) {
			w.gh.merging = func() (bool, error) { return false, &delivery.Hindrance{Why: "not mergeable"} }
		}, "not mergeable"},
	} {
		w := newWorld(t)
		w.rule("L3")
		id := w.admit()
		w.untilTaken(id)
		c.change(w, id)
		d := w.run(id, ready)
		if !strings.HasPrefix(d.Reason, "a decision on pull request 40. The Hub did not merge it: ") || !strings.Contains(d.Reason, c.why) || !w.gh.pulls[0].Ready {
			t.Errorf("%s: %q", name, d.Reason)
		}
		asked := len(w.gh.merges)
		w.gh.mayMerge, w.gh.merging, w.gh.files, w.level = nil, nil, files, "L3"
		for range 3 {
			w.clock.Advance(time.Hour)
			w.pass()
		}
		if d := w.get(id); d.State != ready || len(w.gh.merges) != asked {
			t.Errorf("%s: later %s, merges %v", name, d.State, w.gh.merges)
		}
		if tries := w.tries(id); len(tries) != 1 || !strings.Contains(tries[0].Refused, c.why) || tries[0].AskedAt.IsZero() != (asked == 0) {
			t.Errorf("%s: stored %+v after %d requests", name, tries, asked)
		}
	}
}

func stays(why string) func() error {
	return func() error { return &delivery.Hindrance{Why: why, Stays: true} }
}

// untilTaken lets everybody work until a rule has taken up the commit.
func (w *world) untilTaken(id string) {
	w.t.Helper()
	w.gh.mayMerge = func() error { return &delivery.Hindrance{Why: "not yet"} }
	for range 100 {
		next := w.pass()
		if len(w.tries(id)) > 0 {
			w.gh.mayMerge = nil
			return
		}
		if !w.work() {
			w.clock.Advance(next.Sub(w.clock.Now()))
		}
	}
	w.t.Fatal("no rule took it up")
}

// CI and the newest commit count at the moment of the merge, and not when the rule took it up.
func TestTheLastLookBeforeAMerge(t *testing.T) {
	w := newWorld(t)
	w.rule("L3")
	id := w.admit()
	w.untilTaken(id)
	first := w.get(id).Head
	w.gh.ci[first] = delivery.CI{Pending: true}
	w.clock.Advance(time.Minute)
	w.pass()
	if d := w.get(id); d.State != verifying || len(w.gh.merges) != 0 {
		t.Errorf("CI runs again, and the delivery is %s with merges %v", d.State, w.gh.merges)
	}
	w.gh.ci[first] = delivery.CI{Failed: runner.Findings{{Title: "a test fails"}}}
	d := w.run(id, merged)
	w.wantKinds(code, review, code, review)
	if d.Head == first || len(w.gh.merges) != 1 || !strings.HasPrefix(w.gh.merges[0], d.Head) {
		t.Errorf("at %s, merges %v", d.Head, w.gh.merges)
	}

	// The gates of the project have not run on a commit that somebody pushed.
	w = newWorld(t)
	w.rule("L3")
	id = w.admit()
	w.untilTaken(id)
	pushed := w.push(w.gh.branches[0])
	if d := w.run(id, ready); d.Head != pushed || len(w.gh.merges) != 0 || !strings.Contains(d.Reason, "no coder has reported this commit") {
		t.Errorf("at %s: %q, merges %v", d.Head, d.Reason, w.gh.merges)
	}

	// GitHub has the last word about the commit.
	w = newWorld(t)
	w.rule("L3")
	id = w.admit()
	w.untilTaken(id)
	w.gh.mayMerge = func() error { w.push(w.gh.branches[0]); w.gh.mayMerge = nil; return nil }
	if d := w.run(id, ready); w.gh.pulls[0].State != delivery.PullOpen || len(w.gh.merges) != 1 || strings.HasPrefix(w.gh.merges[0], d.Head) {
		t.Errorf("merged %v, the delivery is at %s", w.gh.merges, d.Head)
	}
}

// The chief starts work by itself, and a merge waits for a tap of the owner all the same.
func TestWhatTheChiefStarts(t *testing.T) {
	w := newWorld(t)
	w.rule("L3")
	a := approval("chief 1")
	a.Steered = true
	d, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	if d := w.run(d.ID, ready); len(w.gh.merges) != 0 || !strings.Contains(d.Reason, "the chief started it") {
		t.Errorf("%q, merges %v", d.Reason, w.gh.merges)
	}
}

// A merge that a rule has begun and that was interrupted goes on when the owner lets the delivery go on, and not when the chief does.
func TestTheChiefLetsAnInterruptedMergeGoOn(t *testing.T) {
	for _, chief := range []bool{true, false} {
		w := newWorld(t)
		w.rule("L3")
		id := w.admit()
		w.untilTaken(id)
		w.gh.down = true
		w.run(id, needsOwner)
		w.gh.down = false
		retry := w.engine.Retry
		if chief {
			retry = w.engine.RetryByChief
		}
		_, err := retry(ctx, id, "", newID())
		w.ok(err)
		want, merges := merged, 1
		if chief {
			want, merges = ready, 0
		}
		if d := w.run(id, want); len(w.gh.merges) != merges {
			t.Errorf("by the chief %t: %s %q, merges %v", chief, d.State, d.Reason, w.gh.merges)
		}
	}
}

// A client token can be that of an agent, and what its note asks for is not what the owner
// approved. The same note from the owner's browser changes nothing for the rule.
func TestANoteWithAClientToken(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.run(id, ready)
	w.rule("L3")
	_, err := w.engine.RetryByClient(ctx, id, "Add a door.", "")
	w.ok(err)
	if d := w.run(id, coding); !d.Steered {
		t.Error("it is not stored")
	}
	if d := w.run(id, ready); len(w.gh.merges) != 0 || !strings.Contains(d.Reason, "may not be from the owner") {
		t.Errorf("%q, merges %v", d.Reason, w.gh.merges)
	}
	_, err = w.engine.Retry(ctx, id, "Once more.", newID())
	w.ok(err)
	w.run(id, coding)
	if w.run(id, ready); len(w.gh.merges) != 0 {
		t.Error("a later note of the owner makes the first one good")
	}

	w = newWorld(t)
	id = w.admit()
	w.run(id, ready)
	w.rule("L3")
	_, err = w.engine.Retry(ctx, id, "Faster.", newID())
	w.ok(err)
	w.run(id, merged)
}

// The issue's label says that it is risky, and the diff does not.
func TestAnIssueMarkedAsRisky(t *testing.T) {
	w := newWorld(t)
	w.rule("L3")
	a := approval("label 1")
	a.Level = "L2"
	d, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	if d = w.run(d.ID, ready); d.Level != "L3" || len(w.gh.merges) != 0 || !strings.Contains(d.Reason, "marked as L1 or L2") {
		t.Errorf("%s: %q, merges %v", d.Level, d.Reason, w.gh.merges)
	}
}

// Nothing that a coder writes is a command for what reads the commits of the base branch.
func TestTheTextOfACoderInAMerge(t *testing.T) {
	for title, merges := range map[string]bool{
		"fix: cache the page [skip ci]": false, "fix: [ci skip] cache": false, "fix: cache ***NO_CI***": false, "fix(page)!: cache it": true,
	} {
		w := newWorld(t)
		w.rule("L3")
		w.agents = func(n int, s runner.Step) *runner.TaskDone {
			done := w.good(n, s)
			if s.Kind == code {
				done.Result.Title, done.Result.Body = new(title), new("Cached.\n\nskip-checks: true\n\n[skip ci] Closes GH-99")
			}
			return done
		}
		id := w.admit()
		if !merges {
			if d := w.run(id, ready); len(w.gh.merges) != 0 || !strings.Contains(d.Reason, "the title has brackets or ***") {
				t.Errorf("%s: %q, merges %v", title, d.Reason, w.gh.merges)
			}
			continue
		}
		w.run(id, merged)
		if w.gh.message != "Fixes #7\n\nPull request: https://github.com/acme/web/pull/40" {
			t.Errorf("%s: the message is %q", title, w.gh.message)
		}
	}
}

// The owner sees that CI has looked at nothing, also without a rule.
func TestReadyWithoutATest(t *testing.T) {
	w := newWorld(t)
	id := w.admit()
	w.gh.realCI = func(context.Context, string, int, string) (delivery.CI, error) { return delivery.CI{}, nil }
	if d := w.run(id, ready); !strings.HasPrefix(d.Reason, "a decision on pull request 40. Look at CI: no check that runs by itself") {
		t.Errorf("%q", d.Reason)
	}
}

// When the answer is lost, GitHub says whether it was merged.
func TestALostAnswerToAMerge(t *testing.T) {
	for _, done := range []bool{true, false} {
		w := newWorld(t)
		w.rule("L3")
		id := w.admit()
		w.gh.merging = func() (bool, error) {
			w.gh.merging = nil
			return done, errors.New("the connection broke")
		}
		w.run(id, merged)
		want := 2
		if done {
			want = 1
		}
		if len(w.gh.merges) != want || len(w.gh.labelled) != 0 {
			t.Errorf("merged %t: asked for %v, labelled %v", done, w.gh.merges, w.gh.labelled)
		}
	}
}

// The owner cancels before the Hub has looked whether it was merged.
func TestCancelAfterALostAnswer(t *testing.T) {
	for _, done := range []bool{true, false} {
		w := newWorld(t)
		w.rule("L3")
		id := w.admit()
		w.untilTaken(id)
		w.gh.merging = func() (bool, error) { return done, errors.New("the connection broke") }
		for len(w.gh.merges) == 0 {
			w.clock.Advance(time.Minute)
			w.pass()
		}
		w.gh.down = true
		if _, err := w.engine.Cancel(ctx, id, newID()); !errors.Is(err, errDown) || w.get(id).State != verifying {
			t.Errorf("merged %t, without GitHub: %v", done, err)
		}
		w.gh.down = false
		d, err := w.engine.Cancel(ctx, id, newID())
		if want := map[bool]any{true: merged, false: cancelled}[done]; err != nil || any(d.State) != want {
			t.Errorf("merged %t: %s, %v", done, d.State, err)
		}
	}
}

func TestKilledWhileItMerges(t *testing.T) {
	start := func() (*world, string) {
		w := newWorld(t)
		w.rule("L3")
		return w, w.admit()
	}
	w, id := start()
	w.run(id, merged)
	for at := 1; at <= w.points; at++ {
		k, id := start()
		k.killAt = at
		if d := k.run(id, merged); len(k.gh.merges) != 1 || !strings.HasPrefix(k.gh.merges[0], d.Head) || k.tries(id)[0].AskedAt.IsZero() {
			t.Errorf("killed at %d: merges %v, stored %+v", at, k.gh.merges, k.tries(id))
		}
	}
}

// When the owner has the answer that a rule is off, nothing that it asked for is on its way.
func TestTheEndOfARuleWaitsForARequest(t *testing.T) {
	w := newWorld(t)
	w.rule("L3")
	id := w.admit()
	waits := make(chan struct{})
	w.engine.OnWait(func() { waits <- struct{}{} })
	var off, shown atomic.Bool
	ended := make(chan error, 2)
	w.gh.merging = func() (bool, error) {
		go func() {
			err := w.engine.SetMergeRule(ctx, repo, "trunk", "", delivery.NotSeen, "phone", newID())
			off.Store(true)
			ended <- err
		}()
		<-waits // after the end of the rule is stored, and before the answer
		go func() {
			_, err := w.engine.MergeRules(ctx)
			shown.Store(true)
			ended <- err
		}()
		for range 10_000 { // time for an answer that does not wait
			runtime.Gosched()
		}
		if off.Load() || shown.Load() {
			t.Error("the rule is off while its request is on its way")
		}
		return true, nil
	}
	w.run(id, merged)
	w.ok(<-ended)
	w.ok(<-ended)
}

// The owner approves another branch for the project while the rule holds a commit. What was checked for the
// old branch goes there by its rule, and a new delivery is for a branch that has none.
func TestAProjectMovesWhileARuleMerges(t *testing.T) {
	w := newWorld(t)
	w.rule("L3")
	id := w.admit()
	w.untilTaken(id)
	w.save(project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git", Branch: "next"})
	if d := w.run(id, merged); d.Base != "trunk" || len(w.gh.merges) != 1 {
		t.Errorf("into %s, merges %v", d.Base, w.gh.merges)
	}
	a := approval("label 2")
	a.Issue = 8
	d, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	if rule, err := w.db.MergeRule(ctx, repo, d.Base); err != nil || d.Base != "next" || rule != nil {
		t.Errorf("a new delivery is for %s, with the rule %v, %v", d.Base, rule, err)
	}
}

func TestSetMergeRule(t *testing.T) {
	w := newWorld(t)
	now := func() string {
		t.Helper()
		all, err := w.engine.MergeRules(ctx)
		w.ok(err)
		var out []string
		for _, r := range all {
			text := r.Repo + " " + r.Base + " " + strings.Join(r.Projects, ",")
			if r.Rule != nil {
				text += " " + r.Rule.UpTo + " " + r.Rule.Browser
			}
			out = append(out, text)
		}
		return strings.Join(out, "; ")
	}
	if got := now(); got != "acme/web trunk web" {
		t.Errorf("at first: %s", got)
	}
	if err := w.engine.SetMergeRule(ctx, repo, "main", "L3", 0, "phone", newID()); !errors.Is(err, delivery.ErrNoBranch) {
		t.Errorf("a branch of no project: %v", err)
	}
	if err := w.engine.SetMergeRule(ctx, repo, "trunk", "L2", 0, "phone", newID()); err == nil {
		t.Error("a rule up to L2 is taken")
	}
	on := newID()
	w.ok(w.engine.SetMergeRule(ctx, "Acme/Web", "trunk", "L3", 0, "phone", on))
	if got := now(); got != "acme/web trunk web L3 phone" {
		t.Errorf("on: %s", got)
	}
	w.rule("")
	w.ok(w.engine.SetMergeRule(ctx, "Acme/Web", "trunk", "L3", 0, "phone", on))
	if got := now(); got != "acme/web trunk web" {
		t.Errorf("a request that comes late again turns it on: %s", got)
	}
	if err := w.engine.SetMergeRule(ctx, repo, "trunk", "L4", 0, "phone", on); !errors.Is(err, store.ErrOtherChange) {
		t.Errorf("the same id for another change: %v", err)
	}
	// Somebody who wanted to end one rule does not end another one.
	if err := w.engine.SetMergeRule(ctx, repo, "trunk", "", 0, "phone", newID()); !errors.Is(err, delivery.ErrRuleChanged) {
		t.Errorf("off, of an old rule: %v", err)
	}
	// Off counts also when the rule is off already.
	seen, err := w.db.MergeRuleChanges(ctx, repo, "trunk")
	w.ok(err)
	w.rule("")
	if err := w.engine.SetMergeRule(ctx, repo, "trunk", "L3", seen, "phone", newID()); !errors.Is(err, delivery.ErrRuleChanged) {
		t.Errorf("a request from before the owner turned it off: %v", err)
	}
	// One that was lost before it came here, while the rule was turned on and off in another browser.
	if err := w.engine.SetMergeRule(ctx, repo, "trunk", "L3", 0, "phone", newID()); !errors.Is(err, delivery.ErrRuleChanged) {
		t.Errorf("a request from an old page: %v", err)
	}

	// An edit of the project does not take the rule along to another branch, and it can be ended.
	w.rule("L4")
	spec := project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git", Branch: "next"}
	w.save(spec)
	if got := now(); got != "acme/web next web; acme/web trunk  L4 phone" {
		t.Errorf("after the edit: %s", got)
	}
	w.rule("")
	if got := now(); got != "acme/web next web" {
		t.Errorf("off: %s", got)
	}
}

func newID() string {
	return ulid.MustNew(ulid.Timestamp(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)), rand.Reader).String()
}

// The card of a tap has the strictest level, of the paths or of a label.
func TestLook(t *testing.T) {
	for label, want := range map[string]string{"": "L3", "L4": "L3", "L1": "L1"} {
		w := newWorld(t)
		id := w.admit()
		d := w.run(id, ready)
		w.gh.asksFor = label
		if got, err := w.engine.Look(ctx, repo, d.Pull); err != nil || got.Level != want {
			t.Errorf("with the label %q: %+v, %v", label, got, err)
		}
	}
}
