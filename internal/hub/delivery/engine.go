// Package delivery takes each issue that the owner approved to a pull request
// that is ready for a decision (ADR-0018). Agents do the single steps, as tasks
// of the Hub. This package decides what comes next, from what the steps return
// and from what GitHub says, and stores each decision before it acts on it.
package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

var (
	// ErrNotOwner is returned for an approval by anyone but the owner.
	ErrNotOwner = errors.New("only the owner starts a delivery")
	// ErrNotWaiting is returned for a retry of a delivery that does not wait for
	// the owner.
	ErrNotWaiting = errors.New("the delivery does not wait for the owner")
	// ErrMovedOn is returned for a retry of a delivery that has changed since the owner saw it.
	ErrMovedOn = errors.New("the delivery has changed since, so this retry is not for where it has stopped now")
	// ErrNoNote is returned for a retry of a ready delivery that does not say what
	// must change.
	ErrNoNote = errors.New("the delivery is ready: say what must change")
	// ErrEnded is returned for a change of a delivery that has ended.
	ErrEnded = errors.New("the delivery has already ended")
	// ErrNotEnded is returned for the reopening of a delivery that is open or merged.
	ErrNotEnded = errors.New("only a delivery that was cancelled or whose pull request was closed can be taken up again: this one is open or merged")
	// ErrNoReopenNote is returned for the reopening of a delivery without a note.
	ErrNoReopenNote = errors.New("say what to do differently: a delivery is not taken up again without a note")
	// ErrPullMerged is returned for the reopening of a delivery whose pull request was merged in the meantime.
	ErrPullMerged = errors.New("its pull request was merged in the meantime, so the delivery cannot be taken up again")
	// ErrIssueClosed is returned for the reopening of a delivery of an issue that is closed.
	ErrIssueClosed = errors.New("the issue is closed, so its delivery cannot be taken up again")
	// ErrProjectChanged is returned for the reopening of a delivery whose project is gone, or has another repository or base
	// branch than at the approval.
	ErrProjectChanged = errors.New("the project is gone or has another repository or base branch than when the issue was approved, so the delivery cannot be taken up again")
	// ErrBranchGone is returned for the reopening of a delivery that had a commit whose branch is gone.
	ErrBranchGone = errors.New("the branch of the delivery is gone, so it cannot be taken up again")
	// ErrUnsure is returned for a change with an id when the Hub could not find out whether an
	// earlier request with this id made the change.
	ErrUnsure = errors.New("the Hub cannot tell whether this was done before, so ask again")
)

// Model is a model that can do a step.
type Model struct {
	sidecar.Model
	// Vendor is who makes it. The one who reviews a change is never of the vendor
	// that wrote it.
	Vendor string
}

// Limits bound how long and how often a delivery tries something before it needs
// the owner.
type Limits struct {
	Rounds int           // coding rounds, 3 by default
	Tries  int           // tasks for one step that end without a usable result, 2 by default
	Task   time.Duration // from the creation of a task to its end, 24 h by default
	GitHub time.Duration // for what the Hub itself does at GitHub, 15 min by default
	CI     time.Duration // from the end of the review to the end of CI, 1 h by default
	Poll   time.Duration // between two looks at GitHub, 30 s by default
	Behind time.Duration // how long GitHub can show an older commit before that counts as a push, 2 min by default
}

// Config is what an engine needs.
type Config struct {
	Store  *store.Store
	GitHub GitHub
	Clock  clock.Clock
	Logger *slog.Logger
	// Owner is the login on GitHub of the one person whose approval counts.
	Owner string
	// Check says which risk level a change has and what is wrong with it. asked has the
	// titles of what it found for this delivery before.
	Check func(d store.Delivery, diff Diff, asked []string) Checked
	// Models has the models for each kind of step, the preferred one first. The
	// next one is used when a task ends without a usable result.
	Models map[runner.StepKind][]Model
	Limits Limits
	// Wake is called when a task has been queued. It must not wait for anything.
	Wake func()
}

// Engine moves the deliveries of one Hub.
type Engine struct {
	Config
	wake chan struct{}

	mu sync.Mutex
	// issues has one lock for each issue (repository in lower case, and number).
	issues map[string]chan struct{}
	known  map[string]*known // of each delivery since the start of the Hub: an item is small
	// ordering lets one change of the order run at a time.
	ordering sync.Mutex
	// ruling lets one change of a merge rule run at a time, and merging one request for a merge.
	ruling, merging sync.Mutex
	// waits is called before something waits for a delivery that is being moved. Only
	// tests set it.
	waits func()
}

// known is what the engine keeps in memory about a delivery.
type known struct {
	// free has one item while nobody moves the delivery. Who takes it keeps it from
	// the read of the delivery to the store of its next form, with what is done at
	// GitHub in between. So nothing is done there any more for a delivery that the
	// owner has cancelled or sent back.
	free chan struct{}
	look look
	// pause is until when nothing moves it, after too many moves.
	pause time.Time
	// behind is since when GitHub shows an older commit, zero when it does not.
	behind time.Time
}

// hold waits until nobody moves a delivery, and then keeps it until release.
func (e *Engine) hold(ctx context.Context, id string) (k *known, release func(), err error) {
	e.mu.Lock()
	k = e.known[id]
	if k == nil {
		k = &known{free: make(chan struct{}, 1)}
		k.free <- struct{}{}
		e.known[id] = k
	}
	e.mu.Unlock()
	release = func() { k.free <- struct{}{} }
	select {
	case <-k.free:
		return k, release, nil
	default:
	}
	if e.waits != nil {
		e.waits()
	}
	select {
	case <-k.free:
		return k, release, nil
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

// lockIssue waits until nobody admits a delivery for the issue or reopens one of it, and then keeps it until
// the function that it returns is called. It is taken after the lock of a delivery, never before.
func (e *Engine) lockIssue(ctx context.Context, repo string, issue int) (func(), error) {
	key := fmt.Sprintf("%s#%d", strings.ToLower(repo), issue)
	e.mu.Lock()
	c := e.issues[key]
	if c == nil {
		if e.issues == nil {
			e.issues = map[string]chan struct{}{}
		}
		c = make(chan struct{}, 1)
		c <- struct{}{}
		e.issues[key] = c
	}
	e.mu.Unlock()
	select {
	case <-c:
		return func() { c <- struct{}{} }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// patience is the longest that one step of the engine can take at GitHub.
const patience = time.Minute

// look is what the engine saw when a delivery could not go on. It looks again at
// the time next, or at once when the delivery changes or its task ends.
type look struct {
	rev       int
	taskEnded bool
	next      time.Time
}

// New checks the configuration.
func New(c Config) (*Engine, error) {
	if c.Store == nil || c.GitHub == nil || c.Check == nil || c.Owner == "" {
		return nil, errors.New("delivery: the store, GitHub, the check and the owner are required")
	}
	for _, kind := range []runner.StepKind{runner.StepKindPlan, runner.StepKindCode, runner.StepKindReview, runner.StepKindAccept, runner.StepKindLook} {
		// A look takes those for plans when it has none of its own.
		if len(c.Models[kind]) == 0 && kind != runner.StepKindLook {
			return nil, fmt.Errorf("delivery: no model for %s", kind)
		}
		for i, m := range c.Models[kind] {
			if m.Vendor == "" {
				return nil, fmt.Errorf("delivery: a model for %s has no vendor", kind)
			}
			// After a failure comes the model behind the one that failed.
			if slices.ContainsFunc(c.Models[kind][:i], func(o Model) bool { return reflect.DeepEqual(o.Model, m.Model) }) {
				return nil, fmt.Errorf("delivery: a model is in the list for %s twice", kind)
			}
		}
	}
	for _, coder := range c.Models[runner.StepKindCode] {
		if len(reviewers(c.Models, []string{coder.Vendor})) == 0 {
			return nil, fmt.Errorf("delivery: no model to review the code of %s: it must be of another vendor", coder.Vendor)
		}
	}
	if c.Clock == nil {
		c.Clock = clock.Real{}
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	if c.Wake == nil {
		c.Wake = func() {}
	}
	l := &c.Limits
	l.Rounds, l.Tries = cmp.Or(l.Rounds, 3), cmp.Or(l.Tries, 2)
	l.Task, l.GitHub = cmp.Or(l.Task, 24*time.Hour), cmp.Or(l.GitHub, 15*time.Minute)
	l.CI, l.Poll = cmp.Or(l.CI, time.Hour), cmp.Or(l.Poll, 30*time.Second)
	l.Behind = cmp.Or(l.Behind, 2*time.Minute)
	return &Engine{Config: c, wake: make(chan struct{}, 1), known: map[string]*known{}}, nil
}

// reviewers returns the models that may review code of these vendors.
func reviewers(models map[runner.StepKind][]Model, coders []string) []Model {
	return slices.DeleteFunc(slices.Clone(models[runner.StepKindReview]), func(m Model) bool {
		return slices.ContainsFunc(coders, func(coder string) bool { return strings.EqualFold(m.Vendor, coder) })
	})
}

// Run moves deliveries until ctx ends. It looks again whenever the event log
// grows, because the end of a task is an event.
func (e *Engine) Run(ctx context.Context) error {
	for {
		changed := e.Store.Changed()
		next, err := e.Pass(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			e.Logger.Error("delivery pass failed", "error", err)
			next = e.Clock.Now().Add(time.Second)
		}
		var timer <-chan time.Time
		if !next.IsZero() {
			timer = e.Clock.At(next)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		case <-e.wake:
		case <-timer:
		}
	}
}

// Pass moves each open delivery as far as it can go now. It returns when to look
// again if nothing happens before, zero for never. What goes wrong with one
// delivery does not hold up the others.
func (e *Engine) Pass(ctx context.Context) (next time.Time, err error) {
	ids, err := e.Store.DeliveriesToMove(ctx)
	if err != nil {
		return next, err
	}
	for _, id := range ids {
		at, err := e.advance(ctx, id)
		if ctx.Err() != nil {
			return next, ctx.Err()
		}
		if err != nil {
			e.Logger.Error("delivery cannot be read", "delivery", id, "error", err)
			at = e.Clock.Now().Add(e.Limits.Poll)
		}
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return next, nil
}

// move is the next form of a delivery, as store.DeliveryChange has it.
type move struct {
	store.Delivery
	task *store.DeliveryTask
	// models can do the task, the preferred one first. save chooses one.
	models  []Model
	results []store.DeliveryResult
	givesUp bool
	// failed is why the task before this one gave no usable result.
	failed string
	// change is the id of what the owner asked for, if this move is that.
	change store.Change
	// try is what a merge rule does about the head, if this move is that.
	try *store.MergeTry
	// reopen says that the delivery was over and is open again with this move.
	reopen bool
	// github says that GitHub was changed for this move (a pull request opened again, a label taken off), so a
	// failure to store it leaves an outcome that is not known.
	github bool
}

// advance moves one delivery until it has to wait, and returns until when.
func (e *Engine) advance(ctx context.Context, id string) (time.Time, error) {
	for range maxMoves {
		at, more, err := e.once(ctx, id)
		if err != nil || !more {
			return at, err
		}
	}
	e.Logger.Error("delivery moves without an end", "delivery", id)
	k, release, err := e.hold(ctx, id)
	if err != nil {
		return time.Time{}, err
	}
	defer release()
	k.pause = e.Clock.Now().Add(e.Limits.Poll)
	return k.pause, nil
}

// maxMoves is more than a delivery can make in one pass, because it soon needs a task.
// So a mistake in the engine does not stop the other deliveries.
const maxMoves = 20

// once makes one move of a delivery, if it can, and says whether another one may
// follow at once.
func (e *Engine) once(ctx context.Context, id string) (at time.Time, more bool, err error) {
	k, release, err := e.hold(ctx, id)
	if err != nil {
		return time.Time{}, false, err
	}
	defer release()
	if e.Clock.Now().Before(k.pause) {
		return k.pause, false, nil
	}
	d, err := e.Store.Delivery(ctx, id)
	if err != nil || d.WaitsFor == events.DeliveryStateWaitsForNothing && !d.Labelled {
		return time.Time{}, false, err
	}
	done, err := e.taskEnded(ctx, d)
	if err != nil {
		return time.Time{}, false, err
	}
	if k.look.rev == d.Rev && k.look.taskEnded == done && e.Clock.Now().Before(k.look.next) {
		return k.look.next, false, nil
	}

	limited, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	m, err := e.step(limited, d, k, done)
	if err == nil && m != nil {
		_, err = e.save(ctx, m)
	}
	if ctx.Err() != nil {
		return time.Time{}, false, ctx.Err()
	}
	if m != nil && err == nil || errors.Is(err, store.ErrStale) {
		return time.Time{}, true, nil
	}
	now := e.Clock.Now()
	if err != nil {
		e.Logger.Warn("delivery cannot go on, trying again later", "delivery", id, "state", d.State, "error", err)
	}
	// Only after the step: what it waited for can have come while the Hub was down.
	if !d.Until.IsZero() && !now.Before(d.Until) {
		why := "this took too long: " + d.Reason
		if err != nil {
			why += ": " + err.Error()
		}
		d = e.unrun(ctx, d)
		m := needsOwner(d, why, d.State)
		// A task that ends only now has a result, and the next move takes it.
		m.givesUp = !done
		if _, err = e.save(ctx, m); err == nil || errors.Is(err, store.ErrStale) {
			return time.Time{}, true, nil
		}
		e.Logger.Error("delivery cannot be given to the owner", "delivery", id, "error", err)
	}
	at = now.Add(e.Limits.Poll)
	if now.Before(d.Until) && d.Until.Before(at) {
		at = d.Until
	}
	k.look = look{rev: d.Rev, taskEnded: done, next: at}
	return at, false, nil
}

// unrun takes the vendor of a coding task out of Trying when the task was never leased,
// whether it still waits in the queue or ended without a runner: it cannot have written
// anything. When the task cannot be read, the vendor stays, which is the safe side.
func (e *Engine) unrun(ctx context.Context, d store.Delivery) store.Delivery {
	if d.State != events.DeliveryStateStateCoding || d.TaskID == "" || len(d.Trying) == 0 {
		return d
	}
	task, err := e.Store.Task(ctx, d.TaskID)
	if err == nil && task.Attempts == 0 && task.LeaseID == "" {
		d.Trying = d.Trying[:len(d.Trying)-1]
	}
	return d
}

// taskEnded says whether the task that a delivery waits for has ended.
func (e *Engine) taskEnded(ctx context.Context, d store.Delivery) (bool, error) {
	if d.TaskID == "" {
		return false, nil
	}
	task, err := e.Store.Task(ctx, d.TaskID)
	if errors.Is(err, store.ErrUnreadable) {
		return true, nil // it can never run
	}
	return ended(task.State), err
}

func (e *Engine) save(ctx context.Context, m *move) (store.Delivery, error) {
	if m.task != nil {
		if err := e.choose(ctx, m); err != nil {
			return m.Delivery, err
		}
		results, err := e.Store.DeliveryResults(ctx, m.ID)
		if err != nil {
			return m.Delivery, err
		}
		notebook, err := e.notebook(ctx, m.Delivery, m.task.Step.Kind)
		if err != nil {
			return m.Delivery, err
		}
		m.task.Task.Prompt = prompt(m.Delivery, m.task.Step.Kind, append(results, m.results...), m.failed, notebook)
	}
	d, err := e.Store.SaveDelivery(ctx, store.DeliveryChange{Delivery: m.Delivery, Task: m.task, Results: m.results, GivesUp: m.givesUp, Change: m.change, Try: m.try, Reopen: m.reopen})
	if errors.Is(err, store.ErrSpecTooLarge) {
		stopped := needsOwner(m.Delivery, "the prompt is too long: "+err.Error(), m.State)
		stopped.results, stopped.change, stopped.reopen, stopped.github, m = m.results, m.change, m.reopen, m.github, stopped
		d, err = e.Store.SaveDelivery(ctx, store.DeliveryChange{Delivery: m.Delivery, Results: m.results, Change: m.change, Reopen: m.reopen})
	}
	if err != nil {
		return d, err
	}
	e.Logger.Info("delivery moved", "delivery", d.ID, "issue", fmt.Sprintf("%s#%d", d.Approval.Repo, d.Approval.Issue), "state", d.State, "reason", d.Reason)
	if m.task != nil {
		e.Wake()
	}
	return d, nil
}

// choose takes the first model whose plan has room. When none has, it takes the one that
// comes back first, and the task waits for it in the queue.
func (e *Engine) choose(ctx context.Context, m *move) error {
	paused, err := e.Store.Pauses(ctx)
	if err != nil {
		return err
	}
	// Zero for a model with room, so that is the earliest.
	model := slices.MinFunc(m.models, func(a, b Model) int { return paused[store.Provider(a.Model)].Compare(paused[store.Provider(b.Model)]) })
	m.task.Task.Model = model.Model
	if m.task.Step.Kind == runner.StepKindCode {
		// One entry for each task, the newest one last.
		m.Trying = append(slices.Clone(m.Trying), model.Vendor)
	}
	return nil
}

// Admit starts a delivery for an issue that the owner approved on GitHub. The same
// approval again, or one for an issue with an open delivery, starts nothing.
func (e *Engine) Admit(ctx context.Context, a store.Approval) (store.Delivery, bool, error) {
	if !strings.EqualFold(a.By, e.Owner) {
		return store.Delivery{}, false, fmt.Errorf("%w: %s#%d was approved by %q", ErrNotOwner, a.Repo, a.Issue, a.By)
	}
	// A reopen of a delivery of the issue holds the same lock from its look at the deliveries to its store.
	unlock, err := e.lockIssue(ctx, a.Repo, a.Issue)
	if err != nil {
		return store.Delivery{}, false, err
	}
	d, created, err := e.Store.Admit(ctx, a, e.Clock.Now().Add(e.Limits.GitHub))
	unlock()
	e.poke()
	return d, created, err
}

// Retry lets a delivery go on that waits for the owner, with the full number of
// rounds. A note goes to the agent, so it leads to a coding round, unless the
// delivery has no code yet.
//
// With the id of a change that was made already, Retry and Cancel change nothing and return where
// the delivery is now. One that could not be made is not stored, and can be asked for again.
func (e *Engine) Retry(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.retry(ctx, id, note, changeID, time.Time{}, false)
}

// RetryShown is a Retry of a delivery as the owner saw it, which had changed at the time shown for the last
// time. One that has changed since then stays as it is, also when it has stopped again.
func (e *Engine) RetryShown(ctx context.Context, id, note, changeID string, shown time.Time) (store.Delivery, error) {
	return e.retry(ctx, id, note, changeID, shown, false)
}

// RetryByClient is a Retry with a client token. Whoever has one need not be the owner, so after a
// note from there no rule merges the delivery.
func (e *Engine) RetryByClient(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.retry(ctx, id, note, changeID, time.Time{}, note != "")
}

// RetryByChief is a Retry that the chief makes. No rule merges the delivery after it, with a note or without one: a merge
// that a rule had begun would go on with it, and the chief may have been misled.
func (e *Engine) RetryByChief(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.retry(ctx, id, note, changeID, time.Time{}, true)
}

func (e *Engine) retry(ctx context.Context, id, note, changeID string, shown time.Time, steered bool) (store.Delivery, error) {
	return e.change(ctx, id, store.Change{ID: changeID, Request: "retry " + id + " " + note}, func(d store.Delivery) (*move, error) {
		if d.WaitsFor != events.DeliveryStateWaitsForOwner {
			return nil, ErrNotWaiting
		}
		if !shown.IsZero() {
			// A change after this look makes d stale, and then the move is not stored.
			if now, err := e.Store.DeliverySummary(ctx, id); err != nil {
				return nil, err
			} else if !now.UpdatedAt.Equal(shown) {
				return nil, ErrMovedOn
			}
		}
		if d.State == events.DeliveryStateStateReady && note == "" {
			return nil, ErrNoNote
		}
		resume := d.Resume
		if note != "" {
			d.Findings = append(d.Findings, runner.Finding{Title: "From the owner", Detail: note})
			if resume != events.DeliveryStateStatePlanning {
				resume = events.DeliveryStateStateCoding
			}
		}
		d.Round, d.Tries, d.Steered = 0, 0, d.Steered || steered
		switch resume {
		case events.DeliveryStateStatePlanning:
			return e.start(d, runner.StepKindPlan), nil
		case events.DeliveryStateStateCoding:
			var evidence []store.DeliveryResult
			if len(d.Trying) > 0 {
				// The next coder must start from what a lost one has pushed.
				limited, cancel := context.WithTimeout(ctx, patience)
				defer cancel()
				var err error
				if d, evidence, err = e.found(limited, d, ""); err != nil {
					return nil, fmt.Errorf("look for the commit of a lost coder: %w", err)
				}
			}
			m := e.code(d)
			m.results = evidence
			return m, nil
		case events.DeliveryStateStateVerifying:
			return e.await(d, resume, e.Limits.CI, "GitHub and the review"), nil
		}
		return e.await(d, events.DeliveryStateStateChecking, e.Limits.GitHub, "the checks of the diff"), nil
	})
}

// Reopen lets a delivery go on that was cancelled, or whose pull request was closed, with the full number of rounds
// and a note for the coder. It continues on the same branch and the same pull request, which the Hub opens again at GitHub
// first: the engine ends an open delivery whose pull request is closed. It goes to the end of the order. When it
// refuses, nothing is changed in the store or at GitHub. The same request again, with the id of a change, reopens it once.
func (e *Engine) Reopen(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.reopen(ctx, id, note, changeID, false)
}

// ReopenByClient is a Reopen with a client token. Whoever has one need not be the owner, so no rule merges the
// delivery after it.
func (e *Engine) ReopenByClient(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.reopen(ctx, id, note, changeID, true)
}

// ReopenByChief is a Reopen that the chief makes. No rule merges the delivery after it.
func (e *Engine) ReopenByChief(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.reopen(ctx, id, note, changeID, true)
}

func (e *Engine) reopen(ctx context.Context, id, note, changeID string, steered bool) (store.Delivery, error) {
	c := store.Change{ID: changeID, Request: "reopen " + id + " " + note}
	var github bool
	return e.changing(ctx, id, c, true, func(d store.Delivery) (*move, error) {
		github = false
		if d.State != events.DeliveryStateStateCancelled && d.State != events.DeliveryStateStateClosed {
			return nil, ErrNotEnded
		}
		if note == "" {
			return nil, ErrNoReopenNote
		}
		// Everything that can refuse comes before the first change at GitHub, and that before the store.
		if open, err := e.Store.OpenDelivery(ctx, d.Approval.Repo, d.Approval.Issue); err != nil {
			return nil, err
		} else if open != "" && open != d.ID {
			return nil, store.ErrOtherOpen
		}
		p, err := e.Store.Project(ctx, d.Approval.Project, 0)
		if errors.Is(err, store.ErrNoProject) {
			return nil, ErrProjectChanged
		} else if err != nil {
			return nil, err
		}
		if repo := repourl.GitHub(p.Spec.Repo); !strings.EqualFold(repo, d.Approval.Repo) || p.Spec.Branch != d.Base {
			return nil, ErrProjectChanged
		}
		limited, cancel := context.WithTimeout(ctx, patience)
		defer cancel()
		if _, err := e.GitHub.OpenIssue(limited, d.Approval.Repo, d.Approval.Issue); errors.Is(err, ErrNoIssue) {
			return nil, ErrIssueClosed
		} else if err != nil {
			return nil, fmt.Errorf("look at the issue: %w", err)
		}
		results, err := e.Store.DeliveryResults(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		// The pull request is read first: GitHub can delete the branch of one that it merged, and that is the reason to give.
		var pull *Pull
		if d.Pull != 0 {
			var err error
			if pull, err = e.GitHub.Pull(limited, d.Approval.Repo, Branch(d), d.Pull); err != nil {
				return nil, fmt.Errorf("look at the pull request: %w", err)
			}
			if pull == nil {
				return nil, fmt.Errorf("GitHub shows no pull request %d", d.Pull)
			}
			if pull.State == PullMerged {
				return nil, ErrPullMerged
			}
		}
		head, err := e.GitHub.Head(limited, d.Approval.Repo, Branch(d))
		if err != nil {
			return nil, fmt.Errorf("look at the branch: %w", err)
		}
		// A coder that is in Trying may have pushed a commit that nobody reported.
		had := d.Head != "" || len(d.Trying) > 0 || slices.ContainsFunc(results, func(r store.DeliveryResult) bool { return r.Head != "" })
		if head == "" && had {
			return nil, ErrBranchGone
		}
		if pull != nil && pull.State == PullClosed {
			// Asked again after a stop right here, GitHub shows it open and nothing is done twice.
			github = true
			if err := e.GitHub.ReopenPull(limited, d.Approval.Repo, d.Pull); err != nil {
				// GitHub can have done it and lost the answer: what it shows now decides.
				again, lookErr := e.GitHub.Pull(limited, d.Approval.Repo, Branch(d), d.Pull)
				if lookErr != nil {
					// GitHub may have opened it: the outcome is not known, and the same request must be sent again.
					return nil, unsure(c, fmt.Errorf("GitHub does not say whether pull request %d is open again: %w", d.Pull, errors.Join(err, lookErr)))
				}
				if again == nil || again.State != PullOpen {
					return nil, fmt.Errorf("GitHub does not open pull request %d again: %w", d.Pull, err)
				}
				pull = again
			}
		}
		// The label must be off before the work starts again: a delivery that was cancelled while it was ready still has it.
		if pull != nil && pull.Ready {
			github = true
			if err := e.GitHub.HideReady(limited, d.Approval.Repo, d.Pull); err != nil {
				// The pull request is open by now, so the same request has to be sent again.
				return nil, unsure(c, fmt.Errorf("take the label from pull request %d: %w", d.Pull, err))
			}
		}
		d.Labelled = false
		finish := func(m *move) *move { m.github = github; return m }
		d.Findings = append(d.Findings, runner.Finding{Title: "From the owner", Detail: note})
		d.Round, d.Tries, d.Steered = 0, 0, d.Steered || steered
		if head == "" {
			if strict(d.Level) && d.Plan == "" {
				return finish(e.start(d, runner.StepKindPlan)), nil
			}
			return finish(e.code(d)), nil
		}
		// The newest commit of the branch can be one that nobody reported, which is then handled as such.
		// The head that was read above is the one to start from: a push since then is found by the next step.
		var evidence []store.DeliveryResult
		if d.Head != head {
			d, evidence = unknown(d, results, head)
		} else {
			d.Coders, d.Trying = with(d.Coders, d.Trying...), nil
		}
		m := e.code(d)
		m.results = evidence
		return finish(m), nil
	})
}

// Cancel ends a delivery. A pull request that it has stays open, without the label. One that the Hub has
// merged, without getting the answer, ends as merged.
func (e *Engine) Cancel(ctx context.Context, id, changeID string) (store.Delivery, error) {
	return e.change(ctx, id, store.Change{ID: changeID, Request: "cancel " + id}, func(d store.Delivery) (*move, error) {
		if try, err := e.tried(ctx, d); err != nil {
			return nil, err
		} else if try != nil && !try.AskedAt.IsZero() && try.Refused == "" {
			pull, err := e.GitHub.Pull(ctx, d.Approval.Repo, Branch(d), d.Pull)
			if err != nil {
				return nil, err
			}
			if pull != nil && pull.State == PullMerged {
				return end(d, events.DeliveryStateStateMerged), nil
			}
		}
		// A coder whose task never ran has pushed nothing: it must not count as one that may have.
		return end(e.unrun(ctx, d), events.DeliveryStateStateCancelled), nil
	})
}

// First puts a delivery before all other open ones: when several tasks could start, the one whose
// delivery comes first does. It does not wait for what the engine does with the delivery, because the
// engine does not use the place.
func (e *Engine) First(ctx context.Context, id, changeID string) (store.Delivery, error) {
	// The same request that comes twice at once must find what the other one did.
	e.ordering.Lock()
	defer e.ordering.Unlock()
	c := store.Change{ID: changeID, Request: "first " + id}
	_, done, err := e.Store.ChangeMade(ctx, c)
	if err != nil {
		return store.Delivery{}, unsure(c, err)
	}
	d, err := e.Store.Delivery(ctx, id)
	if err != nil && done {
		return d, unsure(c, err)
	}
	if err != nil || done {
		return d, err
	}
	if d.WaitsFor == events.DeliveryStateWaitsForNothing {
		return d, ErrEnded
	}
	if err := e.Store.MoveFirst(ctx, id, c); err != nil {
		return d, err
	}
	e.Wake()
	return d, nil
}

// change applies what the owner asked for. It waits for what the engine does with
// the delivery at this moment.
func (e *Engine) change(ctx context.Context, id string, c store.Change, f func(store.Delivery) (*move, error)) (store.Delivery, error) {
	return e.changing(ctx, id, c, false, f)
}

// changing is change for a delivery that is open, or for one that has ended when reopen is set: a change that
// takes up a delivery again has to be made on an ended one, and it only.
func (e *Engine) changing(ctx context.Context, id string, c store.Change, reopen bool, f func(store.Delivery) (*move, error)) (store.Delivery, error) {
	defer e.poke()
	_, release, err := e.hold(ctx, id)
	if err != nil {
		return store.Delivery{}, unsure(c, err)
	}
	defer release()
	// After the wait, because the same request can have come before this one.
	_, done, err := e.Store.ChangeMade(ctx, c)
	if err != nil {
		return store.Delivery{}, unsure(c, err)
	}
	d, err := e.Store.Delivery(ctx, id)
	if err != nil && done {
		return d, unsure(c, err)
	}
	if err != nil || done {
		return d, err
	}
	if !reopen && d.WaitsFor == events.DeliveryStateWaitsForNothing {
		return d, ErrEnded
	}
	if reopen && d.WaitsFor != events.DeliveryStateWaitsForNothing {
		return d, ErrNotEnded
	}
	if reopen {
		// Nothing is admitted for the issue from the look at its deliveries until the reopen is stored. The
		// delivery was taken first, and the order is always that.
		unlock, err := e.lockIssue(ctx, d.Approval.Repo, d.Approval.Issue)
		if err != nil {
			return d, unsure(c, err)
		}
		defer unlock()
	}
	m, err := f(d)
	if err != nil {
		return d, err
	}
	m.change, m.reopen = c, reopen
	saved, err := e.save(ctx, m)
	// A reopen that finds the pull request open again may follow an earlier request that opened it and failed to
	// store: the failure of the store is not a final answer then either, and no other error of it is.
	if err != nil && (m.github || reopen && !errors.Is(err, store.ErrOtherOpen) && !errors.Is(err, store.ErrStale)) {
		err = unsure(c, err)
	}
	return saved, err
}

// unsure marks an error that came before the id of a change was looked up, or for a change that
// was made: the Hub cannot say then that no earlier request has made it.
func unsure(c store.Change, err error) error {
	if err == nil || c.ID == "" || errors.Is(err, store.ErrOtherChange) || errors.Is(err, store.ErrChangeTime) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnsure, err)
}

func (e *Engine) poke() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}
