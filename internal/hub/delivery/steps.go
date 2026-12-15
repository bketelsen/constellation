package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// Branch is the branch of a delivery. It is made from the approval alone, so the
// Hub finds its pull request again after a restart.
func Branch(d store.Delivery) string {
	return fmt.Sprintf("constellation/%d-%s", d.Approval.Issue, strings.ToLower(d.ID))
}

// step looks at what a delivery waits for and returns its next form, or nil when
// it has to wait longer. Everything that it does at GitHub can be done twice.
func (e *Engine) step(ctx context.Context, d store.Delivery) (*move, error) {
	var pull *Pull
	if d.Pull != 0 || d.State == events.DeliveryStateStateVerifying {
		var err error
		if pull, err = e.GitHub.Pull(ctx, d.Approval.Repo, Branch(d)); err != nil {
			return nil, err
		}
	}
	if pull != nil {
		d.Pull = pull.Number
		switch pull.State {
		case PullMerged:
			return end(d, events.DeliveryStateStateMerged), nil
		case PullClosed:
			return end(d, events.DeliveryStateStateClosed), nil
		}
		if m, err := e.pushed(ctx, d, pull); m != nil || err != nil {
			return m, err
		}
		// verify decides itself, because it is the one that shows the label.
		if pull.Ready && d.State != events.DeliveryStateStateReady && d.State != events.DeliveryStateStateVerifying {
			if err := e.GitHub.HideReady(ctx, d.Approval.Repo, d.Pull); err != nil {
				return nil, err
			}
		}
	}
	switch d.State {
	case events.DeliveryStateStateAdmitted:
		if strict(d.Level) {
			return e.start(d, runner.StepKindPlan), nil
		}
		return e.code(d), nil
	case events.DeliveryStateStatePlanning:
		return e.planned(ctx, d)
	case events.DeliveryStateStateCoding:
		return e.coded(ctx, d)
	case events.DeliveryStateStateChecking:
		return e.check(ctx, d)
	case events.DeliveryStateStateVerifying:
		return e.verify(ctx, d, pull)
	}
	return nil, nil
}

// strict says whether a steward plans a change and checks it at the end.
func strict(level string) bool { return level == "L1" || level == "L2" }

// pushed takes up a commit that nobody reported, such as one that the owner pushed:
// no result of the old one counts for it.
func (e *Engine) pushed(ctx context.Context, d store.Delivery, pull *Pull) (*move, error) {
	since, behind := e.behind[d.ID]
	delete(e.behind, d.ID)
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
		if !behind {
			since = e.Clock.Now()
		}
		if e.Clock.Now().Before(since.Add(e.Limits.Behind)) {
			e.behind[d.ID] = since
			return nil, nil
		}
	}
	d.Head, d.Findings = pull.Head, nil
	d.Coders, d.Trying = with(d.Coders, d.Trying...), nil
	m := e.await(d, events.DeliveryStateStateChecking, e.Limits.GitHub, "the checks of the diff")
	m.results = []store.DeliveryResult{{Kind: store.ResultPushed, Head: pull.Head, Pass: true}}
	return m, nil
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
	if said(results, d.Head, string(runner.StepKindReview)) != nil {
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
	d.Plan, d.Findings = *r.Plan, nil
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
	if string(*r.Head) == d.Head && said(results, d.Head, store.ResultChecks) != nil {
		return needsOwner(d, "the coder made no new commit: "+*r.Body, events.DeliveryStateStateCoding), nil
	}
	d = wrote(d, results, string(*r.Head))
	d.PullTitle, d.PullBody, d.Findings = *r.Title, *r.Body, nil
	m = e.await(d, events.DeliveryStateStateChecking, e.Limits.GitHub, "the checks of the diff")
	m.results = []store.DeliveryResult{{Kind: string(r.Kind), Head: d.Head, Pass: true, TaskID: r.task, Model: r.model}}
	return m, nil
}

// unreported looks for a commit that a coder pushed without a usable result. The
// next one goes on from there, and it counts as written by this one.
func (e *Engine) unreported(ctx context.Context, d store.Delivery) (store.Delivery, []store.DeliveryResult, error) {
	head, err := e.GitHub.Head(ctx, d.Approval.Repo, Branch(d))
	if err != nil {
		return d, nil, err
	}
	results, err := e.Store.DeliveryResults(ctx, d.ID)
	if err != nil {
		return d, nil, err
	}
	if head == "" || slices.ContainsFunc(results, func(r store.DeliveryResult) bool { return r.Head == head }) {
		d.Trying = d.Trying[:len(d.Trying)-1]
		return d, nil, nil
	}
	return wrote(d, results, head), []store.DeliveryResult{{Kind: store.ResultPushed, Head: head, Pass: true, TaskID: d.TaskID}}, nil
}

func (e *Engine) check(ctx context.Context, d store.Delivery) (*move, error) {
	base, err := e.base(ctx, d)
	if err != nil {
		return nil, err
	}
	diff, err := e.GitHub.Diff(ctx, d.Approval.Repo, base, d.Head)
	if err != nil {
		return nil, err
	}
	level, findings := e.Check(d, diff)
	d.Level = level
	var m *move
	if len(findings) > 0 {
		m = e.sendBack(d, findings)
	} else {
		m = e.await(d, events.DeliveryStateStateVerifying, e.Limits.GitHub, "the pull request and the review")
	}
	m.results = []store.DeliveryResult{{Kind: store.ResultChecks, Head: d.Head, Pass: len(findings) == 0, Findings: findings}}
	return m, nil
}

// base is the branch that the change goes to.
func (e *Engine) base(ctx context.Context, d store.Delivery) (string, error) {
	p, err := e.Store.Project(ctx, d.Approval.Project, 0)
	return p.Spec.Branch, err
}

// verify opens the pull request, so that CI starts, and has the same commit
// reviewed meanwhile. It goes on when all have spoken, so one coding round settles
// what they found.
func (e *Engine) verify(ctx context.Context, d store.Delivery, pull *Pull) (*move, error) {
	body := pullBody(d)
	if pull == nil {
		base, err := e.base(ctx, d)
		if err != nil {
			return nil, err
		}
		if pull, err = e.GitHub.OpenPull(ctx, d.Approval.Repo, NewPull{Branch: Branch(d), Base: base, Title: d.PullTitle, Body: body}); err != nil {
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

	results, err := e.Store.DeliveryResults(ctx, d.ID)
	if err != nil {
		return nil, err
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
		r := said(results, d.Head, string(kind))
		if r == nil {
			if err := hide(); err != nil {
				return nil, err
			}
			if d.TaskID == "" {
				return e.start(d, kind), nil
			}
			return e.reviewed(ctx, d, kind)
		}
		if !r.Pass {
			findings = slices.Clone(r.Findings)
		}
	}

	ci, err := e.GitHub.CI(ctx, d.Approval.Repo, d.Head)
	if err != nil {
		return nil, err
	}
	if findings = append(findings, ci.Failed...); len(findings) > 0 || ci.Pending {
		if err := hide(); err != nil || ci.Pending {
			return nil, err
		}
	}
	var m *move
	if len(findings) > 0 {
		m = e.sendBack(d, findings)
	} else {
		// Before ready is stored, so ready means that the owner can see it. When the
		// Hub dies in between, it comes here again and finds the label.
		if !pull.Ready {
			if err := e.GitHub.ShowReady(ctx, d.Approval.Repo, d.Pull, d.Head); err != nil {
				return nil, err
			}
		}
		d.State, d.WaitsFor, d.TaskID, d.Until = events.DeliveryStateStateReady, events.DeliveryStateWaitsForOwner, "", time.Time{}
		d.Resume, d.Reason = events.DeliveryStateStateCoding, fmt.Sprintf("a decision on pull request %d", d.Pull)
		m = &move{Delivery: d}
	}
	m.results = []store.DeliveryResult{{Kind: store.ResultCI, Head: d.Head, Pass: len(ci.Failed) == 0, Findings: ci.Failed}}
	return m, nil
}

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
	problem := ""
	switch r := task.Result; {
	case unreadable:
		problem = err.Error()
	case task.State == events.TaskStateCancelled || task.Cancelling:
		return nil, needsOwner(d, "the task was cancelled", d.State), nil
	case task.State != events.TaskStateDone:
		problem = task.Reason
	case r == nil:
		problem = "it returned no result"
	case r.Kind != kind:
		problem = fmt.Sprintf("it returned a result for %s", r.Kind)
	case r.Blocked != nil:
		return nil, needsOwner(d, *r.Blocked, d.State), nil
	case kind == runner.StepKindPlan && r.Plan == nil:
		problem = "the result has no plan"
	case kind == runner.StepKindCode && (r.Head == nil || r.Title == nil || r.Body == nil):
		problem = "the result lacks the commit, the title or the text"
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
		return &result{r, task.ID, model}, nil, nil
	}
	var evidence []store.DeliveryResult
	if kind == runner.StepKindCode {
		if d, evidence, err = e.unreported(ctx, d); err != nil {
			return nil, nil, err
		}
	}
	var m *move
	if d.Tries++; d.Tries >= e.Limits.Tries {
		m = needsOwner(d, fmt.Sprintf("%s failed %d times, the last time with: %s", kind, d.Tries, problem), d.State)
	} else {
		m = e.ask(d, kind)
	}
	m.results = evidence
	return nil, m, nil
}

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
	return e.ask(d, kind)
}

// ask makes a task for a step. After a task without a usable result, it goes to
// the next model.
func (e *Engine) ask(d store.Delivery, kind runner.StepKind) *move {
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
	model := models[d.Tries%len(models)]
	if kind == runner.StepKindCode {
		// The newest one last.
		d.Trying = append(slices.DeleteFunc(slices.Clone(d.Trying), func(v string) bool { return v == model.Vendor }), model.Vendor)
	}
	step := runner.Step{DeliveryID: events.Ulid(d.ID), Kind: kind, Branch: Branch(d)}
	if d.Head != "" {
		step.Head = new(runner.Commit(d.Head))
	}
	d.WaitsFor, d.TaskID, d.Until, d.Resume = events.DeliveryStateWaitsForTask, "", e.Clock.Now().Add(e.Limits.Task), ""
	d.Reason = fmt.Sprintf("the %s (%s)", agent, kind)
	return &move{Delivery: d, task: &store.DeliveryTask{Step: step,
		Task: api.NewTask{AgentID: agent, Model: model.Model, Project: project.Name(d.Approval.Project), Prompt: prompt(d, kind)}}}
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
	return &move{Delivery: d}
}
