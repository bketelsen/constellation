package delivery_test

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// still is everything that a refused reopen must leave as it was: the store and GitHub.
type still struct {
	d       store.Delivery
	results []store.DeliveryResult
	pulls   []delivery.Pull
	ops     []string
	heads   map[string]string
}

func (w *world) still(id string) still {
	w.t.Helper()
	results, err := w.db.DeliveryResults(ctx, id)
	w.ok(err)
	s := still{d: w.get(id), results: results, ops: slices.Clone(w.gh.ops), heads: map[string]string{}}
	for _, p := range w.gh.pulls {
		s.pulls = append(s.pulls, *p)
	}
	for k, v := range w.gh.heads {
		s.heads[k] = v
	}
	return s
}

// refused checks that a reopen is refused with this error and changes nothing.
func (w *world) refused(id string, want error, note string) error {
	w.t.Helper()
	before, change := w.still(id), newID()
	_, err := w.engine.Reopen(ctx, id, note, change)
	if err == nil || want != nil && !errors.Is(err, want) {
		w.t.Fatalf("reopen: %v, want %v", err, want)
	}
	if after := w.still(id); !reflect.DeepEqual(before, after) {
		w.t.Errorf("a refused reopen changed something:\nbefore %+v\nafter  %+v", before, after)
	}
	if _, done, err := w.db.ChangeMade(ctx, store.Change{ID: change, Request: "reopen " + id + " " + note}); err != nil || done {
		w.t.Errorf("the change is stored: %t, %v", done, err)
	}
	return err
}

// over runs a delivery to ready and ends it.
func (w *world) over(cancel bool) string {
	w.t.Helper()
	id := w.admit()
	w.run(id, ready)
	if cancel {
		_, err := w.engine.Cancel(ctx, id, "")
		w.ok(err)
	}
	return id
}

// Each delivery that can be cancelled is taken up again, and goes to a ready pull request with the same branch and number.
func TestReopenAfterACancel(t *testing.T) {
	for name, tc := range map[string]struct {
		level string
		stop  func(w *world)
		state events.DeliveryStateState
		pull  bool
	}{
		"admitted":    {"", func(*world) {}, events.DeliveryStateStateAdmitted, false},
		"planning":    {"L2", func(w *world) { w.agents = func(int, runner.Step) *runner.TaskDone { return nil } }, planning, false},
		"coding":      {"", func(w *world) { w.agents = func(int, runner.Step) *runner.TaskDone { return nil } }, coding, false},
		"checking":    {"", func(w *world) { w.agents = w.downAfterCode }, checking, true},
		"verifying":   {"", func(w *world) { w.agents = w.noReview }, verifying, true},
		"needs owner": {"", func(w *world) { w.gh.refuses = true }, needsOwner, true},
		"ready":       {"", func(*world) {}, ready, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			tc.stop(w)
			a := approval("label 1")
			a.Level = tc.level
			d, _, err := w.engine.Admit(ctx, a)
			w.ok(err)
			if tc.state != events.DeliveryStateStateAdmitted {
				w.run(d.ID, tc.state)
			}
			before := w.get(d.ID)
			_, err = w.engine.Cancel(ctx, d.ID, "")
			w.ok(err)
			w.gh.down, w.gh.refuses, w.agents = false, false, w.good
			w.asked = nil
			if _, err := w.engine.Reopen(ctx, d.ID, "Use the other one.", newID()); err != nil {
				t.Fatal(err)
			}
			now := w.get(d.ID)
			if now.WaitsFor == events.DeliveryStateWaitsForNothing || now.Round > 1 || now.Pull != before.Pull {
				t.Fatalf("after the reopen: %s at round %d, pull request %d, want %d", now.State, now.Round, now.Pull, before.Pull)
			}
			end := w.run(d.ID, ready)
			if end.Pull != cmp.Or(before.Pull, 40) || (tc.pull && len(w.gh.pulls) != 1) || len(w.gh.pulls) > 1 || delivery.Branch(end) != delivery.Branch(before) ||
				end.Approval.Title != "The page is slow" || end.Approval.Body != "Make it fast." || !w.gh.pulls[0].Ready {
				t.Errorf("ready at pull request %d (before %d), %d pull requests", end.Pull, before.Pull, len(w.gh.pulls))
			}
			// The first agent gets the note: the steward when there is a plan to make, else the coder.
			if first := w.asked[0].prompt; !strings.Contains(first, "From the owner") || !strings.Contains(first, "Use the other one.") {
				t.Errorf("the first agent does not see the note:\n%s", first)
			}
			if w.get(d.ID).Steered {
				t.Error("the owner's own reopen steers the delivery")
			}
		})
	}
}

// downAfterCode lets GitHub go down when the coder returns, so that the checks of the diff cannot be made.
func (w *world) downAfterCode(n int, s runner.Step) *runner.TaskDone {
	done := w.good(n, s)
	if s.Kind == code {
		w.gh.down = true
	}
	return done
}

// noReview leaves a review task in the queue.
func (w *world) noReview(n int, s runner.Step) *runner.TaskDone {
	if s.Kind == review {
		return nil
	}
	return w.good(n, s)
}

// The same, for a pull request that somebody closed at GitHub.
func TestReopenAClosedPullRequest(t *testing.T) {
	w := newWorld(t)
	id := w.over(false)
	w.gh.pulls[0].State = delivery.PullClosed
	w.clock.Advance(time.Hour)
	w.run(id, closed)
	if w.gh.pulls[0].Ready {
		t.Fatal("the label stays on a closed pull request")
	}
	w.asked = nil
	if _, err := w.engine.Reopen(ctx, id, "Try again.", newID()); err != nil {
		t.Fatal(err)
	}
	if p := w.gh.pulls[0]; p.State != delivery.PullOpen || p.Ready {
		t.Errorf("pull request %+v: it must be open, without the label", *p)
	}
	d := w.run(id, ready)
	if d.Pull != 40 || len(w.gh.pulls) != 1 || !w.gh.pulls[0].Ready || w.gh.pulls[0].State != delivery.PullOpen || slices.Contains(w.gh.ops, "open") && w.count("open") != 1 {
		t.Errorf("delivery at pull request %d, pull requests %+v, ops %v", d.Pull, w.gh.pulls, w.gh.ops)
	}
	w.wantKinds(code, review)
}

func (w *world) count(op string) (n int) {
	for _, o := range w.gh.ops {
		if o == op {
			n++
		}
	}
	return n
}

// Everything that refuses leaves the store and GitHub as they were.
func TestReopenRefusals(t *testing.T) {
	t.Run("open", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(false)
		w.refused(id, delivery.ErrNotEnded, "Again.")
	})
	t.Run("merged", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(false)
		w.gh.pulls[0].State = delivery.PullMerged
		w.run(id, merged)
		w.refused(id, delivery.ErrNotEnded, "Again.")
	})
	t.Run("its pull request was merged meanwhile", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(true)
		w.gh.pulls[0].State = delivery.PullMerged
		w.refused(id, delivery.ErrPullMerged, "Again.")
	})
	t.Run("another open delivery", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(true)
		other, created, err := w.engine.Admit(ctx, approval("label 2"))
		if err != nil || !created {
			t.Fatalf("%v %t", err, created)
		}
		w.refused(id, store.ErrOtherOpen, "Again.")
		if got := w.get(other.ID); got.Rev != other.Rev {
			t.Error("the other delivery changed")
		}
	})
	t.Run("the issue is closed", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(true)
		w.gh.issueClosed = true
		w.refused(id, delivery.ErrIssueClosed, "Again.")
	})
	t.Run("another repository", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(true)
		w.save(project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/other.git", Branch: "trunk"})
		w.refused(id, delivery.ErrProjectChanged, "Again.")
	})
	t.Run("another base branch", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(true)
		w.save(project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git", Branch: "main"})
		w.refused(id, delivery.ErrProjectChanged, "Again.")
	})
	t.Run("the branch is gone", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(true)
		w.gh.pulls[0].State = delivery.PullClosed
		delete(w.gh.heads, w.gh.branches[0])
		w.refused(id, delivery.ErrBranchGone, "Again.")
	})
	t.Run("GitHub refuses", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(true)
		w.gh.pulls[0].State = delivery.PullClosed
		w.gh.noReopen = "the branch was deleted"
		if err := w.refused(id, nil, "Again."); !strings.Contains(err.Error(), "the branch was deleted") {
			t.Errorf("GitHub's reason is not in %q", err)
		}
	})
	t.Run("GitHub does not answer", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(true)
		w.gh.pulls[0].State = delivery.PullClosed
		w.gh.down = true
		w.refused(id, nil, "Again.")
	})
	t.Run("no note", func(t *testing.T) {
		w := newWorld(t)
		id := w.over(true)
		w.refused(id, delivery.ErrNoReopenNote, "")
	})
}

// The Hub stops right after GitHub has opened the pull request again. Asking again goes on, and no second pull request comes.
func TestReopenAfterAStop(t *testing.T) {
	w := newWorld(t)
	id := w.over(true)
	w.gh.pulls[0].State = delivery.PullClosed
	change := newID()
	func() {
		defer func() {
			if p := recover(); p != nil {
				if _, ok := p.(killed); !ok {
					panic(p)
				}
			}
		}()
		w.killAt = w.points + 2 // before and after the call at GitHub
		_, err := w.engine.Reopen(ctx, id, "Again.", change)
		t.Errorf("the Hub was not stopped: %v", err)
	}()
	w.killAt = 0
	w.ok(w.db.Close())
	w.boot()
	if d := w.get(id); d.State != cancelled || w.gh.pulls[0].State != delivery.PullOpen {
		t.Fatalf("the store knows it: %s; GitHub shows %s", d.State, w.gh.pulls[0].State)
	}
	if _, err := w.engine.Reopen(ctx, id, "Again.", change); err != nil {
		t.Fatal(err)
	}
	d := w.run(id, ready)
	if d.Pull != 40 || len(w.gh.pulls) != 1 || w.count("open") != 1 || w.count("reopen") != 1 {
		t.Errorf("pull %d, pull requests %d, ops %v", d.Pull, len(w.gh.pulls), w.gh.ops)
	}
}

// A commit that somebody pushed after the end is the one that the coder starts from, and nobody of a vendor that may have written it reviews it.
func TestReopenFromAPushedCommit(t *testing.T) {
	w := newWorld(t)
	w.models[runner.StepKindCode] = []delivery.Model{model("one", "coder")}
	id := w.over(true)
	old := w.get(id).Head
	pushed := w.push(w.gh.branches[0])
	w.asked = nil
	if _, err := w.engine.Reopen(ctx, id, "Keep my commit.", newID()); err != nil {
		t.Fatal(err)
	}
	d := w.get(id)
	if d.Head != pushed || d.Head == old || !slices.Contains(d.Coders, "one") || d.State != coding {
		t.Fatalf("at %s (was %s), coders %v, %s", d.Head, old, d.Coders, d.State)
	}
	results, err := w.db.DeliveryResults(ctx, id)
	w.ok(err)
	if r := results[len(results)-1]; r.Kind != store.ResultPushed || r.Head != pushed {
		t.Errorf("the newest evidence is %+v", r)
	}
	end := w.run(id, ready)
	if end.Head == pushed || end.Head == old {
		t.Errorf("the coder made no new commit: %s", end.Head)
	}
	if w.asked[0].Kind != code || w.asked[0].Head == nil || string(*w.asked[0].Head) != pushed {
		t.Errorf("the coder started from %+v", w.asked[0].Head)
	}
	for _, a := range w.asked {
		if a.Kind == review && a.model != "reviewer" {
			t.Errorf("%s reviewed it, of a vendor that wrote it", a.model)
		}
	}
	// No review of an older commit counts: this one is read now.
	if w.kinds()[len(w.kinds())-1] != review {
		t.Errorf("the agents did %v", w.kinds())
	}
}

// The chief and a client token send a delivery that no rule merges. A browser does not.
func TestReopenAndTheMergeRules(t *testing.T) {
	for name, by := range map[string]func(*world) func(ctxID, id, note, change string) error{
		"chief": func(w *world) func(ctxID, id, note, change string) error { return w.reopenWith(w.engine.ReopenByChief) },
		"client": func(w *world) func(ctxID, id, note, change string) error {
			return w.reopenWith(w.engine.ReopenByClient)
		},
		"owner": func(w *world) func(ctxID, id, note, change string) error { return w.reopenWith(w.engine.Reopen) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			id := w.over(true)
			w.rule("L3")
			w.ok(by(w)("", id, "Again.", newID()))
			if name == "owner" {
				w.run(id, merged)
				if len(w.gh.merges) != 1 {
					t.Errorf("merges %v", w.gh.merges)
				}
				return
			}
			d := w.run(id, ready)
			for range 5 {
				w.clock.Advance(60e9)
				w.pass()
			}
			if !d.Steered || len(w.gh.merges) != 0 || w.get(id).State != ready {
				t.Errorf("steered %t, merges %v, %s", d.Steered, w.gh.merges, w.get(id).State)
			}
		})
	}
}

type ctxID = string

func (w *world) reopenWith(f func(c context.Context, id, note, change string) (store.Delivery, error)) func(ctxID, id, note, change string) error {
	return func(_ ctxID, id, note, change string) error {
		_, err := f(ctx, id, note, change)
		return err
	}
}

// The same request twice reopens once, and the delivery goes to the end of the order.
func TestReopenOnceAndLast(t *testing.T) {
	w := newWorld(t)
	first := w.over(true)
	a := approval("label 2")
	a.Issue = 8
	second, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	change := newID()
	one, err := w.engine.Reopen(ctx, first, "Again.", change)
	w.ok(err)
	two, err := w.engine.Reopen(ctx, first, "Again.", change)
	w.ok(err)
	if one.Rev != two.Rev || w.get(first).Rev != one.Rev {
		t.Errorf("revisions %d, %d, %d", one.Rev, two.Rev, w.get(first).Rev)
	}
	ids, err := w.db.DeliveriesToMove(ctx)
	w.ok(err)
	if !slices.Equal(ids, []string{second.ID, first}) {
		t.Errorf("order %v, want the second one first", ids)
	}
}

// GitHub opens the pull request and the answer is lost: the Hub looks again and goes on, so the owner is not refused with a pull request that is open.
func TestReopenWithALostAnswer(t *testing.T) {
	w := newWorld(t)
	id := w.over(true)
	w.gh.pulls[0].State = delivery.PullClosed
	w.gh.lostReopen = true
	if _, err := w.engine.Reopen(ctx, id, "Again.", newID()); err != nil {
		t.Fatal(err)
	}
	if w.gh.pulls[0].State != delivery.PullOpen || w.get(id).State == cancelled || w.get(id).State == closed {
		t.Errorf("pull request %s, delivery %s", w.gh.pulls[0].State, w.get(id).State)
	}
	w.run(id, ready)
}

// A pull request that GitHub merged can have lost its branch: the owner is told that it was merged.
func TestReopenAMergedPullRequestWithoutBranch(t *testing.T) {
	w := newWorld(t)
	id := w.over(true)
	w.gh.pulls[0].State = delivery.PullMerged
	delete(w.gh.heads, w.gh.branches[0])
	w.refused(id, delivery.ErrPullMerged, "Again.")
}

// A delivery that was cancelled while it was ready has the label: it is off before the coder works again.
func TestReopenTakesTheLabelOff(t *testing.T) {
	w := newWorld(t)
	id := w.over(true)
	if !w.gh.pulls[0].Ready {
		t.Fatal("the pull request has no label to take off")
	}
	if _, err := w.engine.Reopen(ctx, id, "Again.", newID()); err != nil {
		t.Fatal(err)
	}
	if w.gh.pulls[0].Ready || w.get(id).Labelled {
		t.Errorf("the label is on while the coder works: %+v", *w.gh.pulls[0])
	}
}

// A push between the two looks at the branch is not what the coder starts from: the one that was read is, and the next step finds the other.
func TestReopenWithAPushWhileLooking(t *testing.T) {
	w := newWorld(t)
	id := w.over(true)
	first := w.push(w.gh.branches[0])
	w.gh.afterHead = func() { w.push(w.gh.branches[0]) }
	if _, err := w.engine.Reopen(ctx, id, "Again.", newID()); err != nil {
		t.Fatal(err)
	}
	if d := w.get(id); d.Head != first {
		t.Errorf("the coder starts from %s, not from %s", d.Head, first)
	}
}

// The pull request is open again at GitHub, but the label stays: the answer is not a refusal, and the same request goes on when asked again.
func TestReopenFailingAfterGitHubOpenedIt(t *testing.T) {
	w := newWorld(t)
	id := w.over(true)
	w.gh.pulls[0].State = delivery.PullClosed
	change := newID()
	w.gh.sticks = true
	if _, err := w.engine.Reopen(ctx, id, "Again.", change); !errors.Is(err, delivery.ErrUnsure) {
		t.Fatalf("got %v, want an unsure outcome", err)
	}
	w.gh.sticks = false
	if _, err := w.engine.Reopen(ctx, id, "Again.", change); err != nil {
		t.Fatal(err)
	}
	w.run(id, ready)
}

// An admission of the same issue during the change at GitHub waits for the reopen and then gets the reopened
// delivery: it creates none. The admission of another issue does not wait.
func TestReopenHoldsAnAdmissionOfTheSameIssue(t *testing.T) {
	w := newWorld(t)
	id := w.over(true)
	w.gh.pulls[0].State = delivery.PullClosed
	type admitted struct {
		d       store.Delivery
		created bool
		err     error
	}
	same := make(chan admitted, 1)
	w.gh.before = func(op string) {
		if op != "reopen" {
			return
		}
		w.gh.before = nil
		go func() {
			d, created, err := w.engine.Admit(ctx, approval("label 3"))
			same <- admitted{d, created, err}
		}()
		other := approval("label 4")
		other.Issue = 8
		if _, created, err := w.engine.Admit(ctx, other); err != nil || !created {
			t.Errorf("another issue: %t, %v", created, err)
		}
	}
	if _, err := w.engine.Reopen(ctx, id, "Again.", newID()); err != nil {
		t.Fatal(err)
	}
	got := <-same
	if got.err != nil || got.created || got.d.ID != id {
		t.Errorf("admitted %+v, want the reopened delivery %s and none created", got, id)
	}
	if d := w.get(id); d.WaitsFor == events.DeliveryStateWaitsForNothing {
		t.Errorf("the delivery is %s", d.State)
	}
}

// An earlier request opened the pull request again and did not store it. When the next one finds nothing to change at
// GitHub and the store fails, the answer is still not final: asking again with the same id must stay possible.
func TestReopenKeepsTheOutcomeUnsureOnAsking(t *testing.T) {
	w := newWorld(t)
	id := w.over(true)
	w.gh.pulls[0].State = delivery.PullClosed
	change := newID()
	w.gh.sticks = true
	if _, err := w.engine.Reopen(ctx, id, "Again.", change); !errors.Is(err, delivery.ErrUnsure) {
		t.Fatalf("got %v, want an unsure outcome", err)
	}
	w.gh.sticks = false
	cctx, cancel := context.WithCancel(ctx)
	w.gh.looksAtHead = cancel
	_, err := w.engine.Reopen(cctx, id, "Again.", change)
	w.gh.looksAtHead = nil
	if !errors.Is(err, delivery.ErrUnsure) {
		t.Fatalf("got %v, want an unsure outcome", err)
	}
	if _, err := w.engine.Reopen(ctx, id, "Again.", change); err != nil {
		t.Fatal(err)
	}
}

// The owner's note is for the coder, also when the steward makes a plan first.
func TestReopenKeepsTheNoteAfterThePlan(t *testing.T) {
	w := newWorld(t)
	a := approval("label 1")
	a.Level = "L1"
	d, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	w.run(d.ID, planning)
	_, err = w.engine.Cancel(ctx, d.ID, "")
	w.ok(err)
	_, err = w.engine.Reopen(ctx, d.ID, "Do it another way.", newID())
	w.ok(err)
	if got := w.get(d.ID); got.State != planning {
		t.Fatalf("it is %s, not planning", got.State)
	}
	got := w.run(d.ID, coding)
	if !slices.ContainsFunc(got.Findings, func(f runner.Finding) bool { return f.Title == "From the owner" && f.Detail == "Do it another way." }) {
		t.Errorf("the coder gets %+v", got.Findings)
	}
}

// A coder that was cancelled before it reported may have pushed: with its branch gone, the reopen is refused.
func TestReopenWithAnUnreportedCoderAndNoBranch(t *testing.T) {
	w := newWorld(t)
	w.lose = true
	id := w.admit()
	w.run(id, coding)
	w.work()
	_, err := w.engine.Cancel(ctx, id, "")
	w.ok(err)
	if d := w.get(id); len(d.Trying) == 0 || d.Head != "" {
		t.Skipf("the delivery has no unreported coder: %+v", d)
	}
	clear(w.gh.heads)
	w.refused(id, delivery.ErrBranchGone, "Again.")
}

// A prompt that is too large moves the reopened delivery to the owner, and it still counts as a reopen: it goes to the end of the order.
func TestReopenWithATooLargePrompt(t *testing.T) {
	w := newWorld(t)
	first := w.over(true)
	a := approval("label 2")
	a.Issue = 8
	second, _, err := w.engine.Admit(ctx, a)
	w.ok(err)
	d, err := w.engine.Reopen(ctx, first, strings.Repeat("x", 5<<20), newID())
	w.ok(err)
	if d.State != events.DeliveryStateStateNeedsOwner {
		t.Fatalf("it is %s, not needs-owner", d.State)
	}
	ids, err := w.db.DeliveriesToMove(ctx)
	w.ok(err)
	if len(ids) == 2 && !slices.Equal(ids, []string{second.ID, first}) {
		t.Errorf("order %v, want the second one first", ids)
	}
}
