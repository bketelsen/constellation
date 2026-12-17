package delivery_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const (
	owner = "the-owner"
	repo  = "acme/web"
	lease = 15 * time.Second
)

var ctx = context.Background()

// killed is what a kill of the Hub panics with.
type killed struct{}

// world is a Hub's database with an engine, a fake GitHub and a runner whose agents
// follow a script.
type world struct {
	t      *testing.T
	path   string
	clock  *clock.Fake
	db     *store.Store
	engine *delivery.Engine
	gh     *github
	ticks  clock.Clock // of the engine, clock unless a test sets it
	runner string
	models map[runner.StepKind][]delivery.Model
	limits delivery.Limits

	// level and wrong are what the check says about a commit.
	level  string
	wrong  map[string]runner.Findings
	strict runner.Findings // what makes each change risky
	before []string        // what each check was told that the ones before it found
	// checks is called at the start of each check.
	checks func(context.Context, store.Delivery)
	// agents answers a task; nil means that no runner takes it yet.
	agents func(n int, s runner.Step) *runner.TaskDone
	asked  []ask
	// cancelled is set when somebody cancels each task just before it ends.
	cancelled bool
	// lose is set when the runner of each task is lost for good.
	lose bool
	sha  int

	// points counts the moments at which the Hub can die; it dies at killAt.
	points, killAt int
}

// ask is a task that an agent got.
type ask struct {
	runner.Step
	model, prompt string
}

func model(vendor, id string) delivery.Model {
	return delivery.Model{Vendor: vendor, Model: sidecar.Model{Kind: sidecar.ModelKindPi, Provider: new(vendor), ID: new(id)}}
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, path: filepath.Join(t.TempDir(), "hub.db"), clock: clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)), level: "L3",
		wrong: map[string]runner.Findings{}, limits: delivery.Limits{Task: time.Hour},
		models: map[runner.StepKind][]delivery.Model{
			runner.StepKindPlan:   {model("one", "steward")},
			runner.StepKindCode:   {model("one", "coder")},
			runner.StepKindReview: {model("one", "same"), model("two", "reviewer")},
			runner.StepKindAccept: {model("one", "steward")},
		}}
	w.gh = &github{w: w, files: files, heads: map[string]string{}, ci: map[string]delivery.CI{}}
	w.agents = w.good
	w.boot()
	t.Cleanup(func() { w.ok(w.db.Close()) })
	spec := project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git", Branch: "trunk"}
	w.save(spec)
	var err error
	w.runner, _, err = auth.NewRunner(ctx, w.db, "a", store.Trust{Isolation: project.RunnerIsolationSandbox})
	w.ok(err)
	return w
}

// boot starts the Hub on the database, also after a kill.
func (w *world) boot() {
	w.t.Helper()
	if w.db != nil {
		w.db.Close() //nolint:errcheck // a test may have closed it already
	}
	var err error
	w.db, err = store.Open(ctx, w.path, w.clock)
	w.ok(err)
	w.engine, err = delivery.New(w.config())
	w.ok(err)
}

func (w *world) config() delivery.Config {
	return delivery.Config{Store: w.db, GitHub: w.gh, Clock: cmp.Or(w.ticks, clock.Clock(w.clock)), Owner: owner, Models: w.models, Limits: w.limits,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Wake: w.point,
		Check: func(d store.Delivery, diff delivery.Diff, asked []string) delivery.Checked {
			w.before = append(w.before, strings.Join(asked, "; "))
			if w.checks != nil {
				w.checks(ctx, d)
			}
			return delivery.Checked{Level: w.level, Strict: w.strict, Findings: w.wrong[diff.Commits[0].SHA]}
		}}
}

func (w *world) ok(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// point is a moment at which the Hub can die.
func (w *world) point() {
	if w.points++; w.points == w.killAt {
		panic(killed{})
	}
}

func (w *world) admit() string {
	w.t.Helper()
	d, created, err := w.engine.Admit(ctx, approval("label 1"))
	w.ok(err)
	if !created {
		w.t.Fatal("the approval started nothing")
	}
	return d.ID
}

func approval(key string) store.Approval {
	return store.Approval{Key: key, By: owner, Project: "web", Repo: repo, Issue: 7, Title: "The page is slow", Body: "Make it fast."}
}

func (w *world) get(id string) store.Delivery {
	w.t.Helper()
	d, err := w.db.Delivery(ctx, id)
	w.ok(err)
	return d
}

// pass is one pass of the engine, with a restart if it is killed.
func (w *world) pass() (next time.Time) {
	w.t.Helper()
	defer func() {
		switch p := recover(); p.(type) {
		case nil:
		case killed:
			w.ok(w.db.Close())
			w.boot()
			next = w.clock.Now()
		default:
			panic(p)
		}
	}()
	next, err := w.engine.Pass(ctx)
	w.ok(err)
	return next
}

// run lets everybody work until the delivery is in this state, and fails when
// nobody will ever do anything again.
func (w *world) run(id string, want events.DeliveryStateState) store.Delivery {
	w.t.Helper()
	for range 2000 {
		next := w.pass()
		d := w.get(id)
		if d.State == want {
			return d
		}
		if w.work() || !next.After(w.clock.Now()) && !next.IsZero() {
			continue
		}
		// The scheduler wakes up for the end of a pause.
		paused, err := w.db.Pauses(ctx)
		w.ok(err)
		for _, until := range paused {
			if until.Before(next) {
				next = until
			}
		}
		if next.IsZero() {
			w.t.Fatalf("stuck in %s, waiting for %s: %s; want %s", d.State, d.WaitsFor, d.Reason, want)
		}
		w.clock.Advance(next.Sub(w.clock.Now()))
	}
	d := w.get(id)
	w.t.Fatalf("still in %s: %s; want %s", d.State, d.Reason, want)
	return d
}

// work lets the runner do each queued task. It reports whether one ended.
func (w *world) work() (did bool) {
	w.t.Helper()
	tasks, err := w.db.OpenTasks(ctx)
	w.ok(err)
	paused, err := w.db.Pauses(ctx)
	w.ok(err)
	for _, task := range tasks {
		if task.State != events.TaskStateQueued || !paused[store.Provider(task.Spec.Model)].IsZero() {
			continue
		}
		done := w.agents(len(w.asked)+1, *task.Spec.Step)
		if done == nil {
			continue
		}
		w.asked = append(w.asked, ask{*task.Spec.Step, *task.Spec.Model.ID, task.Spec.Prompt})
		done.LeaseID = w.take(task).LeaseID
		if w.cancelled {
			_, _, err := w.db.Cancel(ctx, task.ID)
			w.ok(err)
		}
		if w.lose {
			w.clock.Advance(lease)
			_, err := w.db.Expire(ctx, 1)
			w.ok(err)
		} else {
			w.ok(w.db.Finish(ctx, w.runner, done))
		}
		did = true
	}
	return did
}

// take leases a task and starts it.
func (w *world) take(task store.Task) runner.LeaseOffer {
	w.t.Helper()
	until := w.clock.Now().Add(lease)
	offer, err := w.db.Lease(ctx, task.ID, task.Spec.ProjectVersion, w.runner, until)
	w.ok(err)
	_, err = w.db.Accept(ctx, w.runner, string(offer.LeaseID), until)
	w.ok(err)
	return offer
}

func returns(r runner.StepResult) *runner.TaskDone {
	return &runner.TaskDone{Status: runner.TaskDoneStatusDone, Artifacts: []string{}, Result: &r}
}

// good is what agents return when nothing goes wrong.
func (w *world) good(_ int, s runner.Step) *runner.TaskDone {
	switch s.Kind {
	case runner.StepKindPlan:
		return returns(runner.StepResult{Kind: s.Kind, Plan: new("Cache it.")})
	case runner.StepKindCode:
		return returns(runner.StepResult{Kind: s.Kind, Head: new(runner.Commit(w.push(s.Branch))), Title: new("fix: cache the page"), Body: new("It is fast now.")})
	}
	return returns(runner.StepResult{Kind: s.Kind, Head: s.Head, Verdict: new(runner.StepResultVerdictPass)})
}

// finds is a review with one finding.
func finds(s runner.Step, title string) *runner.TaskDone {
	return returns(runner.StepResult{Kind: s.Kind, Head: s.Head, Verdict: new(runner.StepResultVerdictChanges), Findings: runner.Findings{{Title: title, Detail: "detail of " + title}}})
}

// push puts a new commit on a branch, as the runner or the owner does.
func (w *world) push(branch string) string {
	w.sha++
	sha := fmt.Sprintf("%040x", w.sha)
	w.gh.push(branch, sha)
	return sha
}

func (w *world) kinds() (out []runner.StepKind) {
	for _, a := range w.asked {
		out = append(out, a.Kind)
	}
	return out
}

func (w *world) wantKinds(want ...runner.StepKind) {
	w.t.Helper()
	if got := w.kinds(); !slices.Equal(got, want) {
		w.t.Errorf("the agents did %v, want %v", got, want)
	}
}

// github is GitHub as the engine sees it, with one repository.
type github struct {
	asksFor     string // the level that a label of a pull request asks for
	w           *world
	heads       map[string]string // branch -> commit
	lag         int               // so many looks still show the commit before the newest push
	hidden      bool              // all looks do
	old         string
	pulls       []*delivery.Pull
	branches    []string // of pulls
	labelled    []string // the commit of each setting of the label
	refuses     bool     // every setting of the label
	sticks      bool     // the label cannot be taken away
	before      func(op string)
	private     bool
	looksAtHead func()
	look        func()                 // at each look at a pull request
	ci          map[string]delivery.CI // what is not here has passed
	realCI      func(ctx context.Context, repo string, number int, commit string) (delivery.CI, error)
	down        bool
	ops         []string // each change that was made at GitHub
	noReopen    string   // why GitHub does not open a pull request again
	lostReopen  bool     // GitHub opens it, and the answer is lost
	afterHead   func()   // runs once, right after a look at the head of a branch
	issueClosed bool
	files       []delivery.File
	message     string   // of the last merge
	upTo        string   // of its rule
	merges      []string // the commit and the title of each request for a merge
	mayMerge    func() error
	// merging can answer a request for a merge. done says whether GitHub has merged.
	merging func() (done bool, err error)
}

var errDown = errors.New("GitHub is down")

func (g *github) push(branch, sha string) {
	g.old, g.heads[branch] = g.heads[branch], sha
}

// act does something that the Hub can be killed before or after.
func (g *github) act(op string, f func() error) error {
	if g.down {
		return errDown
	}
	if g.before != nil {
		g.before(op)
	}
	g.w.point()
	err := f()
	if err == nil {
		g.ops = append(g.ops, op)
	}
	g.w.point()
	return err
}

func (g *github) Pull(_ context.Context, _, branch string, number int) (*delivery.Pull, error) {
	if g.down {
		return nil, errDown
	}
	if g.look != nil {
		g.look()
	}
	i := slices.Index(g.branches, branch)
	if number != 0 {
		i = slices.IndexFunc(g.pulls, func(p *delivery.Pull) bool { return p.Number == number })
	}
	if i < 0 {
		return nil, nil
	}
	p := *g.pulls[i]
	if p.Head = g.heads[branch]; g.hidden {
		p.Head = g.old
	} else if g.lag > 0 && g.old != "" {
		g.lag--
		p.Head = g.old
	}
	return &p, nil
}

func (g *github) OpenPull(_ context.Context, _ string, n delivery.NewPull) (p *delivery.Pull, err error) {
	err = g.act("open", func() error {
		if slices.Contains(g.branches, n.Branch) {
			return errors.New("a pull request already exists")
		}
		if n.Base != "trunk" || g.heads[n.Branch] == "" {
			return fmt.Errorf("cannot open %s on %s", n.Branch, n.Base)
		}
		g.pulls = append(g.pulls, &delivery.Pull{Number: 40 + len(g.pulls), State: delivery.PullOpen, Head: g.heads[n.Branch], Base: n.Base, Title: n.Title, Body: n.Body, Draft: true})
		g.branches = append(g.branches, n.Branch)
		return nil
	})
	if err != nil {
		return nil, err
	}
	now := *g.pulls[len(g.pulls)-1]
	return &now, nil
}

func (g *github) pull(number int) *delivery.Pull {
	return g.pulls[slices.IndexFunc(g.pulls, func(p *delivery.Pull) bool { return p.Number == number })]
}

func (g *github) DescribePull(_ context.Context, _ string, number int, title, body string) error {
	return g.act("describe", func() error {
		g.pull(number).Title, g.pull(number).Body = title, body
		return nil
	})
}

// ReopenPull opens a closed pull request again, unless GitHub is set to refuse.
func (g *github) ReopenPull(_ context.Context, _ string, number int) error {
	return g.act("reopen", func() error {
		if g.noReopen != "" {
			return errors.New(g.noReopen)
		}
		p := g.pull(number)
		if p.State == delivery.PullMerged {
			return errors.New("the pull request is merged")
		}
		p.State = delivery.PullOpen
		if g.lostReopen {
			g.lostReopen = false
			return errors.New("the answer is lost")
		}
		return nil
	})
}

func (g *github) OpenIssue(_ context.Context, _ string, number int) (delivery.OpenIssue, error) {
	if g.down {
		return delivery.OpenIssue{}, errDown
	}
	if g.issueClosed {
		return delivery.OpenIssue{}, delivery.ErrNoIssue
	}
	return delivery.OpenIssue{Number: number}, nil
}

func (g *github) EndDraft(_ context.Context, _ string, number int) error {
	return g.act("end draft", func() error {
		g.pull(number).Draft = false
		return nil
	})
}

func (g *github) ShowReady(_ context.Context, _ string, number int, commit string) error {
	return g.act("show", func() error {
		p := g.pull(number)
		if head := g.heads[g.branches[slices.Index(g.pulls, p)]]; g.refuses || head != commit {
			return fmt.Errorf("no label for %s: the branch is at %s", commit, head)
		}
		p.Ready, g.labelled = true, append(g.labelled, commit)
		return nil
	})
}

func (g *github) HideReady(_ context.Context, _ string, number int) error {
	return g.act("hide", func() error {
		if g.sticks {
			return errors.New("the label cannot be taken away")
		}
		g.pull(number).Ready = false
		return nil
	})
}

func (g *github) Head(_ context.Context, _, branch string) (string, error) {
	if g.down {
		return "", errDown
	}
	if g.looksAtHead != nil {
		g.looksAtHead()
	}
	if g.hidden {
		return g.old, nil
	}
	head := g.heads[branch]
	if f := g.afterHead; f != nil {
		g.afterHead = nil
		f()
	}
	return head, nil
}

func (g *github) CI(ctx context.Context, repo string, number int, commit string) (delivery.CI, error) {
	if g.pull(number).Draft {
		g.w.t.Error("CI counts before the draft has ended")
	}
	if g.down {
		return delivery.CI{}, errDown
	}
	if g.realCI != nil {
		return g.realCI(ctx, repo, number, commit)
	}
	if ci, ok := g.ci[commit]; ok {
		return ci, nil
	}
	return delivery.CI{Tested: true}, nil
}

func (g *github) Private(context.Context, string) (bool, error) {
	if g.down {
		return false, errDown
	}
	return g.private, nil
}

func (g *github) Candidate(_ context.Context, _ string, number int) (delivery.Candidate, error) {
	p := g.pull(number)
	return delivery.Candidate{Title: p.Title, State: p.State, Base: p.Base, Head: p.Head, Level: g.asksFor}, nil
}

func (g *github) MergeTapped(context.Context, string, int, string, string, string) error {
	return errors.New("only the owner's tap does that")
}

func (g *github) Merge(_ context.Context, _ string, m delivery.Merge, ask func() error) error {
	if g.down {
		return errDown
	}
	if m.Issue != 7 || m.UpTo != "L3" && m.UpTo != "L4" {
		g.w.t.Errorf("a merge for issue %d by a rule up to %q", m.Issue, m.UpTo)
	}
	g.upTo = m.UpTo
	p := g.pull(m.Number)
	if g.mayMerge != nil {
		if err := g.mayMerge(); err != nil {
			return err
		}
	} else if p.Draft || p.State != delivery.PullOpen || p.Title != m.Title || p.Body != m.Body || p.Base != m.Base || m.BaseCommit != trunk {
		return fmt.Errorf("pull request %d is %+v, and not %+v", m.Number, p, m)
	}
	if err := ask(); err != nil {
		return err
	}
	return g.act("merge", func() error {
		g.message = m.SquashText
		g.merges = append(g.merges, m.Commit+" "+m.SquashTitle)
		if head := g.heads[g.branches[slices.Index(g.pulls, p)]]; head != m.Commit || p.State != delivery.PullOpen {
			return &delivery.Hindrance{Why: "GitHub refuses the merge: it is at " + head}
		}
		done, err := true, error(nil)
		if g.merging != nil {
			done, err = g.merging()
		}
		if done {
			p.State = delivery.PullMerged
		}
		return err
	})
}

// trunk is the commit of the base branch.
const trunk = "the commit of trunk"

var files = []delivery.File{{Path: "page.go", Additions: 1}}

func (g *github) Diff(_ context.Context, _, base, commit string) (delivery.Diff, error) {
	if g.down {
		return delivery.Diff{}, errDown
	}
	if base != "trunk" {
		return delivery.Diff{}, fmt.Errorf("no branch %s", base)
	}
	return delivery.Diff{Base: trunk, Files: g.files, Commits: []delivery.Commit{{SHA: commit}}}, nil
}

// save saves a spec, and approves it when it weakens the project.
func (w *world) save(spec project.ProjectSpec) {
	w.t.Helper()
	_, _, err := w.db.ApplyProject(ctx, spec, "test", "test")
	if waits, ok := errors.AsType[*store.WaitsError](err); ok {
		err = w.db.DecideProposal(ctx, string(waits.Proposal.ID), true, store.Machine, "")
	}
	w.ok(err)
}
