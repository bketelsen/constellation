package delivery

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// Hindrance is why GitHub does not merge a commit now. Every other error of a merge says that
// nobody knows whether it was done.
type Hindrance struct {
	Why string
	// Stays is set when only somebody else can change it, so that there is no use in waiting.
	Stays bool
}

func (h *Hindrance) Error() string { return h.Why }

// ErrNoBranch is returned for a merge rule for a branch that no project has.
var ErrNoBranch = errors.New("no project has this branch of this repository")

// ErrRuleChanged is returned when a merge rule is turned on from a page that is older than its last
// change. Without it, a request that was lost could turn a rule on again after the owner has ended it.
var ErrRuleChanged = errors.New("the rule has been changed since this page showed it")

// byRule lets a rule of the owner take up a commit that has passed everything, and merges it
// (ADR-0025). It returns no move for a commit that is the owner's to merge, and then why, if there
// is a rule that does not merge it.
func (e *Engine) byRule(ctx context.Context, d store.Delivery, results []store.DeliveryResult, ci store.DeliveryResult, tested bool) (m *move, why string, err error) {
	try, err := e.tried(ctx, d)
	switch {
	case err != nil:
		return nil, "", err
	case try != nil && try.Refused != "":
		return nil, try.Refused, nil
	case try == nil:
		rule, err := e.Store.MergeRule(ctx, d.Approval.Repo, d.Base)
		if err != nil || rule == nil {
			return nil, "", err
		}
		// CI can have failed since, when somebody ran it again.
		passed := slices.ContainsFunc(results, func(r store.DeliveryResult) bool {
			return r.Kind == store.ResultCI && r.Head == d.Head && r.Pass
		})
		if passed {
			return nil, "the rule was turned on only after this commit had passed", nil
		}
		// Stored before anything is asked for at GitHub. The owner's label is not set, because
		// nothing waits for the owner.
		t := store.MergeTry{Head: d.Head, Rule: *rule, Refused: uncovered(d, *rule, d.Level, results)}
		if t.Refused != "" {
			m = e.handOver(d, t)
		} else {
			m = e.await(d, d.State, e.Limits.GitHub, fmt.Sprintf("the merge by the Hub: the owner's rule for %s of %s is up to %s", rule.Base, rule.Repo, rule.UpTo))
			m.try = &t
		}
		m.results = []store.DeliveryResult{ci}
		return m, "", nil
	}
	if !tested {
		err = &Hindrance{untested, true}
	} else {
		err = e.merge(ctx, d, *try, results)
	}
	var h *Hindrance
	switch {
	case err == nil:
		return end(d, events.DeliveryStateStateMerged), "", nil
	case !errors.As(err, &h) || !h.Stays && e.Clock.Now().Before(d.Until):
		return nil, "", err // looked at again soon, and GitHub then says whether it was merged
	}
	try.Refused = h.Why
	return e.handOver(d, *try), "", nil
}

// untested is said of a commit that no check has really looked at.
const untested = "no check that runs by itself for a change has ended in success, for example because all were skipped"

// tried returns what a rule did about the head of a delivery, or nil.
func (e *Engine) tried(ctx context.Context, d store.Delivery) (*store.MergeTry, error) {
	tries, err := e.Store.MergeTries(ctx, d.ID)
	if i := slices.IndexFunc(tries, func(t store.MergeTry) bool { return t.Head == d.Head }); i >= 0 {
		return &tries[i], err
	}
	return nil, err
}

// heldBack leaves a commit to the owner when somebody makes its pull request a draft while the Hub is
// about to merge it. The Hub itself has ended the draft before.
func (e *Engine) heldBack(ctx context.Context, d store.Delivery) (*move, error) {
	try, err := e.tried(ctx, d)
	if err != nil || try == nil || try.Refused != "" {
		return nil, err
	}
	try.Refused = "somebody made the pull request a draft"
	return e.handOver(d, *try), nil
}

// handOver leaves a commit to the owner, with the label that shows it.
func (e *Engine) handOver(d store.Delivery, t store.MergeTry) *move {
	d.Labelled = true
	m := e.await(d, d.State, e.Limits.GitHub, labelling)
	m.try = &t
	return m
}

// merge asks GitHub to merge the commit, if all that a rule needs is still true.
func (e *Engine) merge(ctx context.Context, d store.Delivery, t store.MergeTry, results []store.DeliveryResult) error {
	if rule, err := e.Store.MergeRule(ctx, d.Approval.Repo, d.Base); err != nil {
		return err
	} else if rule == nil || rule.ID != t.Rule.ID {
		return &Hindrance{store.ErrNoRule.Error(), true}
	}
	// The list of risky paths can have become stricter since the checks.
	diff, err := e.GitHub.Diff(ctx, d.Approval.Repo, d.Base, d.Head)
	if err != nil {
		return err
	}
	if len(diff.Files) == 0 { // then the level says nothing
		return &Hindrance{Why: "GitHub shows no changed file"}
	}
	if why := uncovered(d, t.Rule, e.Check(d, diff, nil).Level, results); why != "" {
		return &Hindrance{why, true}
	}
	// The end of a rule waits for this, so that one that the owner has turned off merges nothing any
	// more.
	e.merging.Lock()
	defer e.merging.Unlock()
	return e.GitHub.Merge(ctx, d.Approval.Repo, Merge{
		Number: d.Pull, Issue: d.Approval.Issue, UpTo: t.Rule.UpTo, Title: d.PullTitle, Body: pullBody(d, results), Commit: d.Head, Base: d.Base, BaseCommit: diff.Base,
		SquashTitle: fmt.Sprintf("%s (#%d)", d.PullTitle, d.Pull), SquashText: squashText(d),
	}, func() error {
		if err := e.Store.AskMerge(ctx, d.ID, d.Head); errors.Is(err, store.ErrNoRule) {
			return &Hindrance{err.Error(), true}
		} else if err != nil {
			return err
		}
		e.Logger.Info("the Hub merges", "delivery", d.ID, "repo", d.Approval.Repo, "pull", d.Pull, "commit", d.Head, "rule", t.Rule.ID)
		return nil
	})
}

// squashText is the message of the merge. It has nothing from the coder, because GitHub and other services
// read commands in it: [skip ci] keeps CI from running on the base branch, and a closing word closes an
// issue that nobody approved.
func squashText(d store.Delivery) string {
	return fmt.Sprintf("Fixes #%d\n\nPull request: https://github.com/%s/pull/%d", d.Approval.Issue, d.Approval.Repo, d.Pull)
}

// commands is what starts or ends a command in the title of a commit, such as [skip ci] and ***NO_CI***.
var commands = regexp.MustCompile(`[\[\]]|\*\*\*`)

// uncovered says why a rule does not cover the head of a delivery that has passed its reviews
// and CI, or "". The level is the one of now.
func uncovered(d store.Delivery, rule store.MergeRule, level string, results []store.DeliveryResult) string {
	gates, checked := said(results, d.Head, string(runner.StepKindCode)), said(results, d.Head, store.ResultChecks)
	level = min(level, d.Level) // the strictest one
	switch {
	case rule.UpTo != "L3" && rule.UpTo != "L4" || level < rule.UpTo:
		return fmt.Sprintf("the change is %s, and the rule is up to %s", level, rule.UpTo)
	case d.Plan != "":
		return "the issue was marked as L1 or L2"
	case commands.MatchString(d.PullTitle):
		return "the title has brackets or ***, in which GitHub and others read commands such as one that skips CI"
	case d.Steered:
		return "the chief started it, or a note for its agents may not be from the owner"
	case gates == nil || !gates.Pass || checked == nil || !checked.Pass:
		// Such as a commit that somebody pushed.
		return "no coder has reported this commit with its gates"
	}
	return ""
}

// Rule is a branch that the Hub could merge into, and the rule for it.
type Rule struct {
	Repo, Base string
	Projects   []string         // none when only the rule is left
	Changes    int64            // how often the rule was turned on or off
	Rule       *store.MergeRule // nil when the Hub merges nothing there
}

// Look returns a pull request as the owner has to see it before they merge it with a tap, with the risk level of its paths.
func (e *Engine) Look(ctx context.Context, repo string, number int) (Candidate, error) {
	c, err := e.GitHub.Candidate(ctx, repo, number)
	if err != nil || c.State != PullOpen {
		return c, err
	}
	diff, err := e.GitHub.Diff(ctx, repo, c.Base, c.Head)
	if err != nil {
		return c, err
	}
	if level := e.Check(store.Delivery{Base: c.Base}, diff, nil).Level; c.Level == "" || level < c.Level {
		c.Level = level
	}
	return c, nil
}

// MergeTapped merges a commit that the owner has just asked for. No rule has a part in it.
func (e *Engine) MergeTapped(ctx context.Context, repo string, number int, base, commit, title string) error {
	e.Logger.Info("the owner merges", "repo", repo, "pull", number, "commit", commit)
	return e.GitHub.MergeTapped(ctx, repo, number, base, commit, title)
}

// MergeRules returns the branches of the projects, and the rules that hold. One that is missing merges
// nothing any more, because this waits for a change of a rule that is not done.
func (e *Engine) MergeRules(ctx context.Context) ([]Rule, error) {
	e.ruling.Lock()
	defer e.ruling.Unlock()
	return e.rules(ctx)
}

func (e *Engine) rules(ctx context.Context) (all []Rule, err error) {
	projects, err := e.Store.Projects(ctx)
	if err != nil {
		// One that cannot be read hides no rule, so that the owner can always turn one off.
		e.Logger.Error("the projects cannot all be read", "error", err)
	}
	rules, err := e.Store.MergeRules(ctx)
	if err != nil {
		return nil, err
	}
	at := func(repo, base string) *Rule {
		i := slices.IndexFunc(all, func(r Rule) bool { return strings.EqualFold(r.Repo, repo) && r.Base == base })
		if i < 0 {
			i, all = len(all), append(all, Rule{Repo: repo, Base: base})
		}
		return &all[i]
	}
	for _, p := range projects {
		if repo := repourl.GitHub(p.Spec.Repo); repo != "" {
			r := at(repo, p.Spec.Branch)
			r.Projects = append(r.Projects, string(p.Spec.Project))
		}
	}
	for _, r := range rules {
		at(r.Repo, r.Base).Rule = &r
	}
	for i := range all {
		if all[i].Changes, err = e.Store.MergeRuleChanges(ctx, all[i].Repo, all[i].Base); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// NotSeen turns a rule off whatever it is now.
const NotSeen = -1

// SetMergeRule turns the rule for a branch on, or off when upTo is empty. It takes the number
// of its changes that the owner has seen, which only for off can be NotSeen. When it returns, the rule
// before it merges nothing any more. The same change again does nothing.
func (e *Engine) SetMergeRule(ctx context.Context, repo, base, upTo string, seen int64, browser, changeID string) error {
	e.ruling.Lock()
	defer e.ruling.Unlock()
	c := store.Change{ID: changeID, Request: fmt.Sprintf("merge rule %s %s %s %d", repo, base, upTo, seen)}
	_, done, err := e.Store.ChangeMade(ctx, c)
	if err != nil {
		return err
	}
	if !done && (upTo != "" || seen != NotSeen) {
		all, err := e.rules(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(all, func(r Rule) bool {
			return strings.EqualFold(r.Repo, repo) && r.Base == base && (upTo == "" || len(r.Projects) > 0)
		})
		if i < 0 {
			return ErrNoBranch
		}
		if all[i].Changes != seen {
			return ErrRuleChanged
		}
	}
	if !done {
		if err := e.Store.SetMergeRule(ctx, store.MergeRule{Repo: repo, Base: base, UpTo: upTo, Browser: browser}, c); err != nil {
			return err
		}
	}
	// Nothing new is asked for now. A request that is on its way ends first.
	if e.waits != nil {
		e.waits()
	}
	e.merging.Lock()
	defer e.merging.Unlock()
	return nil
}
