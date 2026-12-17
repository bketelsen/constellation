package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// Branch is the branch of a delivery. It is made from the approval alone, so the
// Hub finds its pull request again after a restart.
func Branch(d store.Delivery) string { return BranchOf(d.Approval.Issue, d.ID) }

// BranchOf is the Branch of the delivery of an issue with this id.
func BranchOf(issue int, id string) string {
	return fmt.Sprintf("constellation/%d-%s", issue, strings.ToLower(id))
}

// step looks at what a delivery waits for and returns its next form, or nil when
// it has to wait longer. Everything that it does at GitHub can be done twice.
func (e *Engine) step(ctx context.Context, d store.Delivery, k *known, taskEnded bool) (*move, error) {
	// First and without GitHub: so a result counts also when GitHub is down.
	if taskEnded {
		return e.took(ctx, d)
	}
	var pull *Pull
	if d.Pull != 0 || d.State == events.DeliveryStateStateVerifying {
		var err error
		if pull, err = e.GitHub.Pull(ctx, d.Approval.Repo, Branch(d), d.Pull); err != nil {
			return nil, err
		}
	}
	if d.WaitsFor == events.DeliveryStateWaitsForNothing {
		return e.unlabel(ctx, d, pull)
	}
	if pull != nil {
		d.Pull = pull.Number
		switch pull.State {
		case PullMerged:
			return end(d, events.DeliveryStateStateMerged), nil
		case PullClosed:
			return end(d, events.DeliveryStateStateClosed), nil
		}
		if m, err := e.compare(ctx, d, k, pull); m != nil || err != nil {
			return m, err
		}
	}
	switch d.State {
	case events.DeliveryStateStateAdmitted:
		if strict(d.Level) {
			return e.start(d, runner.StepKindPlan), nil
		}
		return e.code(d), nil
	case events.DeliveryStateStateChecking:
		return e.check(ctx, d)
	case events.DeliveryStateStateVerifying:
		return e.verify(ctx, d, pull)
	case events.DeliveryStateStateReady:
		// The owner may take the label away. From anybody else it says that something is
		// wrong, and without the label the owner may never see the pull request.
		if pull != nil && !pull.Ready && pull.HiddenBy != "" && !strings.EqualFold(pull.HiddenBy, e.Owner) {
			return needsOwner(d, fmt.Sprintf("%s took the label ready-for-human away from pull request %d", pull.HiddenBy, d.Pull), events.DeliveryStateStateVerifying), nil
		}
	case events.DeliveryStateStateNeedsOwner:
		// With a pull request, compare has looked for the commit of a lost coder.
		if d.Pull == 0 && len(d.Trying) > 0 {
			next, evidence, err := e.found(ctx, d, "")
			if err != nil || evidence == nil {
				return nil, err
			}
			return &move{Delivery: next, results: evidence}, nil
		}
	}
	return nil, nil
}

// took goes on with what the task that ended has returned.
func (e *Engine) took(ctx context.Context, d store.Delivery) (*move, error) {
	switch d.State {
	case events.DeliveryStateStatePlanning:
		return e.planned(ctx, d)
	case events.DeliveryStateStateCoding:
		return e.coded(ctx, d)
	}
	results, err := e.Store.DeliveryResults(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	if read(results, d, runner.StepKindReview) == nil {
		return e.reviewed(ctx, d, runner.StepKindReview)
	}
	return e.reviewed(ctx, d, runner.StepKindAccept)
}

// unlabel takes the label away from the pull request of a delivery that has ended
// without a merge: somebody can open it again and push to it.
func (e *Engine) unlabel(ctx context.Context, d store.Delivery, pull *Pull) (*move, error) {
	if pull != nil && pull.Ready && pull.State != PullMerged {
		if err := e.GitHub.HideReady(ctx, d.Approval.Repo, d.Pull); err != nil {
			return nil, err
		}
	}
	d.Labelled = false
	return &move{Delivery: d}, nil
}

// strict says whether a steward plans a change and checks it at the end.
func strict(level string) bool { return level == "L1" || level == "L2" }

// compare looks whether the pull request is still what the delivery is about.
func (e *Engine) compare(ctx context.Context, d store.Delivery, k *known, pull *Pull) (*move, error) {
	moved := pull.Head != d.Head || pull.Base != d.Base
	if d.State == events.DeliveryStateStateReady && moved {
		// Stored first: it is not ready any more, also when the label does not go.
		return e.await(d, events.DeliveryStateStateVerifying, e.Limits.GitHub, "the change of the pull request"), nil
	}
	shown := d.State == events.DeliveryStateStateReady || d.State == events.DeliveryStateStateVerifying
	if pull.Ready && (!shown || moved) {
		if err := e.GitHub.HideReady(ctx, d.Approval.Repo, d.Pull); err != nil {
			return nil, err
		}
	}
	if d.State == events.DeliveryStateStateVerifying && pull.Base != d.Base {
		return needsOwner(d, fmt.Sprintf("the pull request now goes to %s, and it was checked for %s", pull.Base, d.Base), d.State), nil
	}
	since := k.behind
	k.behind = time.Time{}
	// While the coder works, the runner is the one that pushes.
	if pull.Head == d.Head || d.State == events.DeliveryStateStateCoding {
		return nil, nil
	}
	results, err := e.Store.DeliveryResults(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	// For a while GitHub can still show a commit that the delivery was at before. When
	// that lasts, somebody went back to it.
	if slices.ContainsFunc(results, func(r store.DeliveryResult) bool { return r.Head == pull.Head }) {
		if since.IsZero() {
			since = e.Clock.Now()
		}
		if e.Clock.Now().Before(since.Add(e.Limits.Behind)) {
			k.behind = since
			return nil, nil
		}
	}
	late := len(d.Trying) > 0
	d, evidence := unknown(d, results, pull.Head)
	for _, r := range slices.Backward(results) {
		if r.Head == d.Head && r.Title != "" {
			d.PullTitle, d.PullBody = r.Title, r.Body // what the newer commits say is not about this one
			break
		}
	}
	if late && d.State == events.DeliveryStateStateNeedsOwner {
		// It can come from the coder that was stopped, so it decides nothing for the owner.
		return &move{Delivery: d, results: evidence}, nil
	}
	d.Findings = nil
	m := e.await(d, events.DeliveryStateStateChecking, e.Limits.GitHub, "the checks of the diff")
	m.results = evidence
	return m, nil
}

// unknown moves a delivery to a commit of which nobody said what is in it. So it can
// have code of everybody who wrote some for this delivery.
func unknown(d store.Delivery, results []store.DeliveryResult, head string) (store.Delivery, []store.DeliveryResult) {
	for _, r := range results {
		d.Coders = with(d.Coders, r.Coders...)
	}
	d.Coders, d.Trying, d.Head = with(d.Coders, d.Trying...), nil, head
	return d, []store.DeliveryResult{{Kind: store.ResultPushed, Head: head, Pass: true, Coders: d.Coders}}
}

// found looks on the branch for a new commit that no result reports. named is the one that
// the last coder said it pushed, or may have pushed, if any. Without a new one there is no
// evidence, and a coder that may have pushed stays in Trying: GitHub may not show it yet.
func (e *Engine) found(ctx context.Context, d store.Delivery, named string) (store.Delivery, []store.DeliveryResult, error) {
	head, err := e.GitHub.Head(ctx, d.Approval.Repo, Branch(d))
	if err != nil {
		return d, nil, err
	}
	results, err := e.Store.DeliveryResults(ctx, d.ID)
	if err != nil || head == "" || slices.ContainsFunc(results, func(r store.DeliveryResult) bool { return r.Head == head && !lostGate(r, d) }) {
		return d, nil, err
	}
	if head == named {
		task := d.TaskID
		d = wrote(d, results, head)
		return d, []store.DeliveryResult{{Kind: store.ResultPushed, Head: head, Pass: true, TaskID: task, Coders: d.Coders}}, nil
	}
	d, evidence := unknown(d, results, head)
	return d, evidence, nil
}

// lostGate tells a failed gate that was kept while GitHub could not be asked. It says
// nothing of whether the delivery has taken over the commit, so found still adopts it.
func lostGate(r store.DeliveryResult, d store.Delivery) bool {
	return r.Kind == string(runner.StepKindCode) && !r.Pass && r.Head != d.Head
}

// said returns the newest result of a kind about a commit, or nil.
func said(results []store.DeliveryResult, head, kind string) *store.DeliveryResult {
	for i := range slices.Backward(results) {
		if results[i].Head == head && results[i].Kind == kind {
			return &results[i]
		}
	}
	return nil
}

// read returns the review of the commit that counts, or nil when it needs one. One that passed
// the commit with another title or text has not read what the owner will read.
func read(results []store.DeliveryResult, d store.Delivery, kind runner.StepKind) *store.DeliveryResult {
	r := said(results, d.Head, string(kind))
	if r != nil && r.Pass && (r.Title != d.PullTitle || r.Body != d.PullBody) {
		return nil
	}
	return r
}

// with adds what a list does not have yet.
func with(list []string, more ...string) []string {
	list = slices.Clone(list)
	for _, s := range more {
		if !slices.Contains(list, s) {
			list = append(list, s)
		}
	}
	return list
}

// wrote moves a delivery to a commit of a coder. Everybody who may have written
// something since the last review counts as its author.
func wrote(d store.Delivery, results []store.DeliveryResult, head string) store.Delivery {
	if head != d.Head && said(results, d.Head, string(runner.StepKindReview)) != nil {
		d.Coders = nil
	}
	d.Coders, d.Trying, d.Head = with(d.Coders, d.Trying...), nil, head
	return d
}

func (e *Engine) planned(ctx context.Context, d store.Delivery) (*move, error) {
	r, m, err := e.result(ctx, d, runner.StepKindPlan)
	if r == nil {
		return m, err
	}
	d.Plan, d.Findings = *r.Plan, ownerNotes(d.Findings)
	m = e.code(d)
	m.results = []store.DeliveryResult{{Kind: string(r.Kind), Pass: true, TaskID: r.task, Model: r.model}}
	return m, nil
}

func (e *Engine) coded(ctx context.Context, d store.Delivery) (*move, error) {
	r, m, err := e.result(ctx, d, runner.StepKindCode)
	if r == nil {
		return m, err
	}
	results, err := e.Store.DeliveryResults(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	// The pull request and its reviewer get the same form of it.
	title, body := strings.TrimSpace(*r.Title), strings.TrimSpace(*r.Body)
	pass, findings := gates(r.project, r.Gates)
	evidence := store.DeliveryResult{Kind: string(r.Kind), Head: string(*r.Head), Pass: pass, Findings: findings, TaskID: r.task, Model: r.model, Coders: d.Coders}
	if string(*r.Head) == d.Head && said(results, d.Head, store.ResultChecks) != nil && (!pass || !settled(d, results, title, body)) {
		if r.attempts == 1 {
			d.Trying = d.Trying[:len(d.Trying)-1] // it has pushed nothing, and no lost runner has
		}
		m = needsOwner(d, "the coder made no new commit: "+body, events.DeliveryStateStateCoding)
		m.results = []store.DeliveryResult{evidence} // what the gates say now counts from now on
		return m, nil
	}
	d = wrote(d, results, string(*r.Head))
	d.PullTitle, d.PullBody, d.Findings = title, body, nil
	m = e.await(d, events.DeliveryStateStateChecking, e.Limits.GitHub, "the checks of the diff")
	evidence.Coders = d.Coders
	m.results = []store.DeliveryResult{evidence}
	return m, nil
}

// settled says whether a coder has answered the checks without a new commit: with another
// title or text, or because a gate that failed passes now. Once the checks have passed the
// commit, only a new one can settle something.
func settled(d store.Delivery, results []store.DeliveryResult, title, body string) bool {
	if said(results, d.Head, store.ResultChecks).Pass {
		return false
	}
	gates := said(results, d.Head, string(runner.StepKindCode))
	return title != d.PullTitle || body != d.PullBody || gates != nil && !gates.Pass
}

// gates returns a finding for each gate that the commit did not pass. When only gates failed
// that are not required, it passes and the findings are notes.
func gates(p project.ProjectSpec, said []runner.GateResult) (pass bool, findings runner.Findings) {
	var notes runner.Findings
	for i, g := range said {
		if g.Passed || i >= len(p.Gates) {
			continue
		}
		f := runner.Finding{Title: "The gate " + g.Name + " fails"}
		if g.Output != nil {
			f.Detail = *g.Output
		}
		if required := p.Gates[i].Required; required == nil || *required {
			findings = append(findings, f)
		} else {
			notes = append(notes, f)
		}
	}
	if len(findings) > 0 {
		return false, findings
	}
	return true, notes
}

// missingGate returns the name of the first gate of a project that a coding step says
// nothing about, or "". An older runner does not know them.
func missingGate(p project.ProjectSpec, said []runner.GateResult) string {
	for i, g := range p.Gates {
		name := ""
		if g.Name != nil {
			name = *g.Name
		}
		if i >= len(said) || said[i].Name != name {
			return cmp.Or(name, "without a name")
		}
	}
	return ""
}

// unreported looks for a commit that a coder pushed without a usable result. The next one
// goes on from there. Only GitHub knows whether it is there: a runner also names a commit
// whose push it did not see the end of.
func (e *Engine) unreported(ctx context.Context, d store.Delivery, task store.Task) (store.Delivery, []store.DeliveryResult, error) {
	named := ""
	switch {
	case task.ID == "": // it cannot be read, so nobody knows whether it ran
	case task.Result != nil && task.Result.Head != nil && string(*task.Result.Head) != d.Head:
		named = string(*task.Result.Head)
	case task.Attempts == 0 || task.LeaseID != "" && task.Attempts == 1:
		// It never ran, or the runner itself ended the only attempt, and would have named
		// a new commit. What is on the branch now is not by this coder.
		d.Trying = d.Trying[:len(d.Trying)-1]
	}
	return e.found(ctx, d, named)
}

func (e *Engine) check(ctx context.Context, d store.Delivery) (*move, error) {
	diff, err := e.GitHub.Diff(ctx, d.Approval.Repo, d.Base, d.Head)
	if err != nil {
		return nil, err
	}
	results, err := e.Store.DeliveryResults(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	var asked []string
	for _, r := range results {
		if r.Kind == store.ResultChecks && !r.Pass {
			for _, f := range r.Findings {
				asked = append(asked, f.Title)
			}
		}
	}
	checked := e.Check(d, diff, asked)
	if !slices.Contains([]string{"L1", "L2", "L3", "L4"}, checked.Level) {
		return nil, fmt.Errorf("the check gives the risk level %q", checked.Level)
	}
	d.Level = checked.Level
	// One round settles what the gates and the checks found.
	var findings runner.Findings
	if r := said(results, d.Head, string(runner.StepKindCode)); r != nil && !r.Pass {
		findings = slices.Clone(r.Findings)
	}
	findings = append(findings, checked.Findings...)
	var m *move
	if len(findings) > 0 {
		m = e.sendBack(d, findings)
	} else {
		m = e.await(d, events.DeliveryStateStateVerifying, e.Limits.GitHub, "the pull request and the review")
	}
	result := store.DeliveryResult{Kind: store.ResultChecks, Head: d.Head, Pass: len(findings) == 0, Findings: findings}
	if result.Pass {
		result.Findings = checked.Strict
	}
	m.results = []store.DeliveryResult{result}
	return m, nil
}

// verify opens the pull request, so that CI starts, and has the same commit
// reviewed meanwhile. It goes on when all have spoken, so one coding round settles
// what they found.
func (e *Engine) verify(ctx context.Context, d store.Delivery, pull *Pull) (*move, error) {
	results, err := e.Store.DeliveryResults(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	body := pullBody(d, results)
	if pull == nil {
		if pull, err = e.GitHub.OpenPull(ctx, d.Approval.Repo, NewPull{Branch: Branch(d), Base: d.Base, Title: d.PullTitle, Body: body}); err != nil {
			return nil, err
		}
		d.Pull = pull.Number
	}
	if pull.Head != d.Head {
		return nil, nil // GitHub has not seen the newest push yet
	}
	if pull.Title != d.PullTitle || strings.TrimSpace(pull.Body) != strings.TrimSpace(body) {
		if err := e.GitHub.DescribePull(ctx, d.Approval.Repo, d.Pull, d.PullTitle, body); err != nil {
			return nil, err
		}
	}

	hide := func() error {
		if !pull.Ready {
			return nil
		}
		return e.GitHub.HideReady(ctx, d.Approval.Repo, d.Pull)
	}
	var findings runner.Findings
	for _, kind := range []runner.StepKind{runner.StepKindReview, runner.StepKindAccept} {
		if kind == runner.StepKindAccept && (!strict(d.Level) || len(findings) > 0) {
			break // the steward looks only at what the reviewer has passed
		}
		r := read(results, d, kind)
		if r == nil {
			if err := hide(); err != nil {
				return nil, err
			}
			if d.TaskID == "" {
				return e.start(d, kind), nil
			}
			return nil, nil
		}
		if !r.Pass {
			findings = slices.Clone(r.Findings)
		}
	}

	// Before the last look at CI, because some workflows start only now.
	if pull.Draft {
		if held, err := e.heldBack(ctx, d); held != nil || err != nil {
			return held, err
		}
		return nil, e.GitHub.EndDraft(ctx, d.Approval.Repo, d.Pull)
	}
	ci, err := e.GitHub.CI(ctx, d.Approval.Repo, d.Pull, d.Head)
	if err != nil {
		return nil, err
	}
	if findings = append(findings, ci.Failed...); len(findings) > 0 || ci.Pending {
		if err := hide(); err != nil || ci.Pending {
			return nil, err
		}
	}
	evidence := store.DeliveryResult{Kind: store.ResultCI, Head: d.Head, Pass: len(ci.Failed) == 0, Findings: ci.Failed}
	var m *move
	if len(findings) > 0 {
		m = e.sendBack(d, findings)
	} else {
		byRule, why, err := e.byRule(ctx, d, results, evidence, ci.Tested)
		if byRule != nil || err != nil {
			return byRule, err
		}
		// Two moves: first that there will be a label, so it is found again whatever
		// happens. Then ready, once the owner can see it.
		if !d.Labelled || d.Reason != labelling {
			d.Labelled = true
			m = e.await(d, d.State, e.Limits.GitHub, labelling)
			// From now on it is the owner's, also when the delivery stops before it is ready.
			m.results = []store.DeliveryResult{evidence}
			return m, nil
		}
		if !pull.Ready {
			if err := e.GitHub.ShowReady(ctx, d.Approval.Repo, d.Pull, d.Head); err != nil {
				return nil, err
			}
		}
		d.State, d.WaitsFor, d.TaskID, d.Until = events.DeliveryStateStateReady, events.DeliveryStateWaitsForOwner, "", time.Time{}
		d.Resume, d.Reason = events.DeliveryStateStateCoding, fmt.Sprintf("a decision on pull request %d", d.Pull)
		if why != "" {
			d.Reason += ". The Hub did not merge it: " + why
		}
		if !ci.Tested && why != untested {
			d.Reason += ". Look at CI: " + untested
		}
		m = &move{Delivery: d}
		if last := said(results, d.Head, store.ResultCI); last != nil && last.Pass {
			return m, nil // it is there already
		}
	}
	m.results = []store.DeliveryResult{evidence}
	return m, nil
}

// labelling is what a delivery waits for when all have passed its commit.
const labelling = "the label for the owner"

// reviewed stores what the reviewer or the steward said about the commit.
func (e *Engine) reviewed(ctx context.Context, d store.Delivery, kind runner.StepKind) (*move, error) {
	r, m, err := e.result(ctx, d, kind)
	if r == nil {
		return m, err
	}
	m = e.await(d, d.State, e.Limits.CI, "CI")
	m.results = []store.DeliveryResult{{Kind: string(kind), Head: d.Head, Pass: *r.Verdict == runner.StepResultVerdictPass, Findings: r.Findings, TaskID: r.task, Model: r.model}}
	return m, nil
}

// result is a usable result of a step.
type result struct {
	*runner.StepResult
	task, model string
	project     project.ProjectSpec // of the task
	attempts    int
}

// result returns what the task of a step returned. When there is nothing to go on
// with, it returns the move that follows from that, or none while the task runs.
func (e *Engine) result(ctx context.Context, d store.Delivery, kind runner.StepKind) (*result, *move, error) {
	task, err := e.Store.Task(ctx, d.TaskID)
	unreadable := errors.Is(err, store.ErrUnreadable)
	if err != nil && !unreadable {
		return nil, nil, err
	}
	if !unreadable && !ended(task.State) {
		return nil, nil, nil
	}
	// problem is why the result cannot be used, and stop why only the owner can go on.
	problem, stop := "", ""
	switch r := task.Result; {
	case unreadable:
		problem = err.Error()
	case task.State == events.TaskStateCancelled || task.Cancelling:
		stop = "the task was cancelled"
	case task.State != events.TaskStateDone:
		problem = task.Reason
	case r == nil:
		problem = "it returned no result"
	case r.Kind != kind:
		problem = fmt.Sprintf("it returned a result for %s", r.Kind)
	case r.Blocked != nil:
		stop = *r.Blocked
	case kind == runner.StepKindPlan && r.Plan == nil:
		problem = "the result has no plan"
	case kind == runner.StepKindCode && (r.Head == nil || r.Title == nil || r.Body == nil):
		problem = "the result lacks the commit, the title or the text"
	case kind == runner.StepKindCode && missingGate(task.Spec.Project, r.Gates) != "":
		problem = "the runner does not say how the gate " + missingGate(task.Spec.Project, r.Gates) + " ended"
	case (kind == runner.StepKindReview || kind == runner.StepKindAccept) && (r.Head == nil || r.Verdict == nil):
		problem = "the result lacks the commit or the verdict"
	case (kind == runner.StepKindReview || kind == runner.StepKindAccept) && string(*r.Head) != d.Head:
		problem = "the result is about another commit"
	case r.Verdict != nil && *r.Verdict == runner.StepResultVerdictChanges && len(r.Findings) == 0:
		problem = "the result asks for changes and names none"
	default:
		model := ""
		if task.Spec.Model.ID != nil {
			model = *task.Spec.Model.ID
		}
		return &result{r, task.ID, model, task.Spec.Project, task.Attempts}, nil, nil
	}
	var evidence []store.DeliveryResult
	if kind == runner.StepKindCode {
		// A gate that failed is no less true, and is kept before GitHub is asked, which may
		// not answer for a while.
		if r := task.Result; r != nil && r.Head != nil {
			if pass, findings := gates(task.Spec.Project, r.Gates); !pass {
				evidence = append(evidence, store.DeliveryResult{Kind: string(kind), Head: string(*r.Head), Findings: findings, TaskID: task.ID, Coders: d.Coders})
			}
		}
		before, lost := d, evidence
		var found []store.DeliveryResult
		if d, found, err = e.unreported(ctx, d, task); err != nil {
			if before.Reason == lookingUp {
				return nil, nil, err
			}
			before.Reason, before.Until = lookingUp, e.Clock.Now().Add(e.Limits.GitHub)
			return nil, &move{Delivery: before, results: lost}, nil
		}
		evidence = append(found, evidence...)
	}
	var m *move
	if stop != "" {
		m = needsOwner(d, stop, d.State)
	} else if task.Limited {
		// It did not fail at its work, so it counts as no try. All such tasks of a step share
		// the time of the first one.
		if !d.StepUntil.IsZero() && !e.Clock.Now().Before(d.StepUntil) {
			m = needsOwner(d, fmt.Sprintf("%s took too long, the last time with: %s", kind, problem), d.State)
		} else if m = e.ask(d, kind, task.Spec.Model); m.task != nil && !d.StepUntil.IsZero() {
			m.Until, m.StepUntil = d.StepUntil, d.StepUntil
		}
	} else if d.Tries++; d.Tries >= e.Limits.Tries {
		m = needsOwner(d, fmt.Sprintf("%s failed %d times, the last time with: %s", kind, d.Tries, problem), d.State)
	} else {
		m = e.ask(d, kind, task.Spec.Model)
	}
	m.results, m.failed = evidence, problem
	return nil, m, nil
}

// lookingUp is what a coding task that has ended without a usable result waits for.
const lookingUp = "GitHub, for a commit that the coder may have pushed"

func ended(s events.TaskState) bool {
	return s == events.TaskStateDone || s == events.TaskStateFailed || s == events.TaskStateCancelled
}

// sendBack starts a coding round for findings, unless the rounds are used up.
func (e *Engine) sendBack(d store.Delivery, findings runner.Findings) *move {
	d.Findings = findings
	if d.Round >= e.Limits.Rounds {
		titles := make([]string, len(findings))
		for i, f := range findings {
			titles[i] = f.Title
		}
		return needsOwner(d, fmt.Sprintf("still open after %d coding rounds: %s", d.Round, strings.Join(titles, "; ")), events.DeliveryStateStateCoding)
	}
	return e.code(d)
}

func (e *Engine) code(d store.Delivery) *move {
	d.Round++
	return e.start(d, runner.StepKindCode)
}

// start begins a step with a first task.
func (e *Engine) start(d store.Delivery, kind runner.StepKind) *move {
	d.Tries = 0
	return e.ask(d, kind, sidecar.Model{})
}

// ask makes a task for a step. After a task without a usable result, it prefers the model
// after the one that had that task.
func (e *Engine) ask(d store.Delivery, kind runner.StepKind, last sidecar.Model) *move {
	agent, models := "steward", e.Models[kind]
	switch kind {
	case runner.StepKindPlan:
		d.State = events.DeliveryStateStatePlanning
	case runner.StepKindCode:
		agent, d.State = "coder", events.DeliveryStateStateCoding
	case runner.StepKindReview:
		agent, models = "reviewer", reviewers(e.Models, d.Coders)
	}
	if len(models) == 0 {
		return needsOwner(d, fmt.Sprintf("no model may review the code of %s: it must be of another vendor", strings.Join(d.Coders, " and ")), d.State)
	}
	first := 0
	if d.Tries > 0 {
		// 0 too when the task could not be read, or the settings have changed since.
		first = (slices.IndexFunc(models, func(m Model) bool { return reflect.DeepEqual(m.Model, last) }) + 1) % len(models)
	}
	models = slices.Concat(models[first:], models[:first])
	step := runner.Step{DeliveryID: events.Ulid(d.ID), Kind: kind, Base: d.Base, Branch: Branch(d)}
	if d.Head != "" {
		step.Head = new(runner.Commit(d.Head))
	}
	d.WaitsFor, d.TaskID, d.Until, d.Resume = events.DeliveryStateWaitsForTask, "", e.Clock.Now().Add(e.Limits.Task), ""
	d.StepUntil = d.Until
	d.Reason = fmt.Sprintf("the %s (%s)", agent, kind)
	return &move{Delivery: d, models: models, task: &store.DeliveryTask{Step: step,
		Task: api.NewTask{AgentID: agent, Project: project.Name(d.Approval.Project)}}}
}

// await makes a delivery wait for an event.
func (e *Engine) await(d store.Delivery, state events.DeliveryStateState, limit time.Duration, what string) *move {
	d.State, d.WaitsFor, d.TaskID, d.Until = state, events.DeliveryStateWaitsForEvent, "", e.Clock.Now().Add(limit)
	d.Reason, d.Resume = what, ""
	return &move{Delivery: d}
}

// needsOwner stops a delivery until the owner decides. A retry goes on at resume.
func needsOwner(d store.Delivery, why string, resume events.DeliveryStateState) *move {
	if resume == events.DeliveryStateStateAdmitted {
		resume = events.DeliveryStateStateCoding
		if strict(d.Level) {
			resume = events.DeliveryStateStatePlanning
		}
	}
	d.State, d.WaitsFor, d.TaskID, d.Until = events.DeliveryStateStateNeedsOwner, events.DeliveryStateWaitsForOwner, "", time.Time{}
	d.Reason, d.Resume = why, resume
	return &move{Delivery: d}
}

func end(d store.Delivery, state events.DeliveryStateState) *move {
	d.State, d.WaitsFor, d.TaskID, d.Until = state, events.DeliveryStateWaitsForNothing, "", time.Time{}
	d.Reason, d.Resume = "", ""
	d.Labelled = d.Labelled && state != events.DeliveryStateStateMerged
	return &move{Delivery: d}
}

// ownerNotes keeps what the owner said: the plan answers the other findings, but not a note that the coder is to get.
func ownerNotes(findings []runner.Finding) []runner.Finding {
	var kept []runner.Finding
	for _, f := range findings {
		if f.Title == "From the owner" {
			kept = append(kept, f)
		}
	}
	return kept
}
