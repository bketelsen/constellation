package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bketelsen/constellation/internal/hub/delivery"
)

// mergePermissions is what one merge needs (ADR-0025). The token for it is made for that request
// and kept nowhere. Without the right to change workflows, GitHub refuses a merge that does.
var mergePermissions = map[string]string{"contents": "write"}

// opinion is the last review of somebody that approves or asks for changes.
type opinion struct {
	State  string `json:"state"`
	Author *actor `json:"author"`
}

// mayMerge says whether a pull request is still what was checked, GitHub would let it be merged now, and
// nobody asks for changes. It returns a Hindrance when not.
func (a *App) mayMerge(ctx context.Context, repo string, m delivery.Merge) error {
	stays := func(format string, args ...any) error {
		return &delivery.Hindrance{Why: fmt.Sprintf(format, args...), Stays: true}
	}
	if m.Issue <= 0 || m.UpTo != "L3" && m.UpTo != "L4" { // then no label could hold it back
		return stays("the Hub asked for a merge for issue %d by a rule up to %q, which cannot be", m.Issue, m.UpTo)
	}
	vars, err := variables(repo, map[string]any{"number": m.Number, "issue": m.Issue})
	if err != nil {
		return err
	}
	var data struct {
		Repository *struct {
			Squash bool `json:"squashMergeAllowed"`
			Issue  *struct {
				Labels labels `json:"labels"`
			} `json:"issue"`
			PullRequest *struct {
				State    string `json:"state"`
				Title    string `json:"title"`
				Body     string `json:"body"`
				BaseName string `json:"baseRefName"`
				Base     *struct {
					Target struct {
						OID string `json:"oid"`
					} `json:"target"`
				} `json:"baseRef"`
				Head           string `json:"headRefOid"`
				Labels         labels `json:"labels"`
				Draft          bool   `json:"isDraft"`
				Merge          string `json:"mergeStateStatus"`
				ReviewDecision string `json:"reviewDecision"`
				Reviews        struct {
					PageInfo struct {
						HasNextPage bool `json:"hasNextPage"`
					} `json:"pageInfo"`
					Nodes []opinion `json:"nodes"`
				} `json:"latestOpinionatedReviews"`
				Drafts struct {
					Nodes []struct{} `json:"nodes"`
				} `json:"timelineItems"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!,$issue:Int!){repository(owner:$owner,name:$name,followRenames:false){squashMergeAllowed
		issue(number:$issue){labels(first:100){nodes{name}}} pullRequest(number:$number){labels(first:100){nodes{name}} state title body baseRefName baseRef{target{oid}} headRefOid isDraft mergeStateStatus reviewDecision
		timelineItems(itemTypes:[CONVERT_TO_DRAFT_EVENT],first:1){nodes{__typename}} latestOpinionatedReviews(first:100){pageInfo{hasNextPage} nodes{state author`+who+`}}}}}`, vars, &data); isStatus(err, http.StatusNotFound) {
		return stays("GitHub does not show the issue or the pull request: %v", err)
	} else if err != nil {
		return err
	}
	if data.Repository == nil || data.Repository.PullRequest == nil || data.Repository.Issue == nil {
		return fmt.Errorf("GitHub does not show pull request %d and issue %d of %s", m.Number, m.Issue, repo)
	}
	p := data.Repository.PullRequest
	waits := func(format string, args ...any) error {
		return &delivery.Hindrance{Why: fmt.Sprintf(format, args...)}
	}
	switch {
	case p.Head != m.Commit || p.State != "OPEN" || p.BaseName != m.Base || p.Title != m.Title || strings.TrimSpace(p.Body) != strings.TrimSpace(m.Body):
		return waits("the pull request has changed")
	case p.Base == nil || p.Base.Target.OID != m.BaseCommit: // and with it the list of risky paths, perhaps
		return waits("%s has just changed", m.Base)
	case p.Draft || len(p.Drafts.Nodes) > 0: // the Hub never makes one a draft again, but it ends a draft
		return stays("somebody made the pull request a draft")
	case !data.Repository.Squash:
		return stays("the repository does not allow squash merges")
	}
	// A label only makes it stricter, whoever set it. The level of the change itself is checked elsewhere.
	for _, l := range []labels{data.Repository.Issue.Labels, p.Labels} {
		if level := l.level(); level != "" && level < m.UpTo {
			return stays("a label asks for %s, and the rule is up to %s", level, m.UpTo)
		}
	}
	// Of anybody, also without the right to write: the owner then looks at it.
	for _, r := range p.Reviews.Nodes {
		if r.State == "CHANGES_REQUESTED" {
			return stays("%s asked for changes at GitHub", a.owner.name(r.Author))
		}
	}
	switch {
	case p.ReviewDecision == "CHANGES_REQUESTED":
		return stays("somebody asked for changes at GitHub")
	case p.Reviews.PageInfo.HasNextPage:
		return stays("it has too many reviews at GitHub to read all")
	case p.ReviewDecision == "REVIEW_REQUIRED":
		return stays("a rule of the branch requires the review of a person")
	case p.Merge == "BEHIND":
		return stays("the branch is behind its base, and a rule of the base wants it up to date")
	case p.Merge == "BLOCKED":
		return waits("a rule of the branch at GitHub blocks the merge")
	case p.Merge == "UNSTABLE":
		return waits("a check at GitHub has not passed")
	case p.Merge != "CLEAN" && p.Merge != "HAS_HOOKS":
		return waits("GitHub does not say that it can be merged (%s)", p.Merge)
	}
	return nil
}

// candidate is what GitHub says of a pull request that the owner may merge with a tap.
type candidate struct {
	openPull
	State     string `json:"state"`
	BaseName  string `json:"baseRefName"`
	Head      string `json:"headRefOid"`
	Labels    labels `json:"labels"`
	Merge     string `json:"mergeStateStatus"`
	Files     int    `json:"changedFiles"`
	Additions int    `json:"additions"`
	Removed   int    `json:"deletions"`
}

// Candidate returns a pull request as the owner has to see it before they merge it.
func (a *App) Candidate(ctx context.Context, repo string, number int) (delivery.Candidate, error) {
	vars, err := variables(repo, map[string]any{"number": number})
	if err != nil {
		return delivery.Candidate{}, err
	}
	var data struct {
		Repository *struct {
			Squash      bool       `json:"squashMergeAllowed"`
			PullRequest *candidate `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name,followRenames:false){squashMergeAllowed
		pullRequest(number:$number){number title state isDraft baseRefName headRefOid mergeStateStatus changedFiles additions deletions author`+who+` labels(first:100){nodes{name}}
		reviewDecision latestOpinionatedReviews(first:100,writersOnly:true){nodes{state}} commits(last:1){nodes{commit{statusCheckRollup{state}}}}}}}`, vars, &data); isStatus(err, http.StatusNotFound) {
		return delivery.Candidate{}, &delivery.Hindrance{Why: fmt.Sprintf("GitHub shows no pull request %d in %s", number, repo), Stays: true}
	} else if err != nil {
		return delivery.Candidate{}, err
	}
	if data.Repository == nil || data.Repository.PullRequest == nil {
		return delivery.Candidate{}, fmt.Errorf("GitHub does not show pull request %d of %s", number, repo)
	}
	p := data.Repository.PullRequest
	c := delivery.Candidate{Title: p.Title, By: a.owner.name(p.Author), State: delivery.PullState(strings.ToLower(p.State)), Base: p.BaseName, Head: p.Head,
		Files: p.Files, Additions: p.Additions, Removed: p.Removed, Checks: p.checks(), Level: p.Labels.level()}
	switch {
	case c.State == delivery.PullMerged:
		c.Hindrance = "it is merged already"
	case c.State != delivery.PullOpen:
		c.Hindrance = "it is closed"
	case p.IsDraft:
		c.Hindrance = "it is a draft"
	case !data.Repository.Squash:
		c.Hindrance = "the repository does not allow squash merges, so merge it at GitHub"
	case p.review() == delivery.ReviewChanges:
		c.Hindrance = "somebody who may write to the repository asked for changes at GitHub"
	case c.Checks == delivery.ChecksFailed:
		c.Hindrance = "a check has failed"
	case c.Checks == delivery.ChecksRunning:
		c.Hindrance = "its checks still run"
	case p.Merge == "DIRTY":
		c.Hindrance = "it has a conflict with " + c.Base
	case p.Merge == "BEHIND":
		c.Hindrance = "it is behind " + c.Base + ", and a rule of that branch wants it up to date"
	case p.Merge == "BLOCKED":
		c.Hindrance = "a rule of " + c.Base + " at GitHub blocks the merge"
	case p.Merge != "CLEAN" && p.Merge != "HAS_HOOKS":
		c.Hindrance = fmt.Sprintf("GitHub does not say that it can be merged (%s)", p.Merge)
	}
	return c, nil
}

// MergeTapped squashes the commit of a pull request that the owner has just asked for into its base. The title is the one that they have
// read: GitHub would take the newest words of the pull request, in which commands such as [skip ci] can stand.
func (a *App) MergeTapped(ctx context.Context, repo string, number int, base, commit, title string) error {
	token, err := a.merger(ctx, repo)
	if err != nil {
		return err
	}
	switch c, err := a.Candidate(ctx, repo, number); {
	case err != nil:
		return err
	case c.Head != commit || c.Base != base:
		return &delivery.Hindrance{Why: "the pull request has changed: it has another commit or another branch to go into", Stays: true}
	case c.State == delivery.PullMerged:
		return nil // such as by the request before this one, whose answer got lost
	case c.Hindrance != "":
		return &delivery.Hindrance{Why: c.Hindrance}
	}
	return a.squash(ctx, token, repo, number, map[string]any{"sha": commit, "merge_method": "squash",
		"commit_title": fmt.Sprintf("%s (#%d)", title, number), "commit_message": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)})
}

// Merge squashes a pull request into its base. GitHub itself only makes sure that the commit is still the
// newest one, so all else is looked at as late as possible. The call can be made again: GitHub merges a
// pull request only once.
func (a *App) Merge(ctx context.Context, repo string, m delivery.Merge, ask func() error) error {
	token, err := a.merger(ctx, repo)
	if err != nil {
		return err
	}
	if err := a.mayMerge(ctx, repo, m); err != nil {
		return err
	}
	if err := a.paused(repo); err != nil { // then the request would not be sent
		return err
	}
	if err := ask(); err != nil {
		return err
	}
	return a.squash(ctx, token, repo, m.Number, map[string]any{"sha": m.Commit, "merge_method": "squash", "commit_title": m.SquashTitle, "commit_message": m.SquashText})
}

// merger returns a token for one merge.
func (a *App) merger(ctx context.Context, repo string) (string, error) {
	_, name, err := split(repo)
	if err != nil {
		return "", err
	}
	proof, err := a.proof()
	if err != nil {
		return "", err
	}
	t, err := a.mint(ctx, proof, repo, name, mergePermissions)
	if isStatus(err, http.StatusUnprocessableEntity) {
		return "", &delivery.Hindrance{Why: "the GitHub App needs the permission to write contents in this repository, which a merge takes, and does not have it", Stays: true}
	}
	return t.value, err
}

// squash sends the request to merge, and says what came of it.
func (a *App) squash(ctx context.Context, token, repo string, number int, how map[string]any) error {
	var answer struct {
		Merged bool `json:"merged"`
	}
	err := a.send(ctx, token, repo, "PUT", fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, number), how, &answer)
	var said *Error
	switch {
	case err == nil && !answer.Merged:
		return errors.New("GitHub does not say that it has merged the pull request")
	case !errors.As(err, &said) || a.paused(repo) != nil: // also when GitHub asks for a pause with 403
		return err
	case said.Status == http.StatusForbidden || said.Status == http.StatusNotFound || said.Status == http.StatusUnprocessableEntity:
		return &delivery.Hindrance{Why: "GitHub refuses the merge by the App: " + said.Message, Stays: true}
	case said.Status == http.StatusMethodNotAllowed || said.Status == http.StatusConflict:
		// Such as when the base has just changed, or GitHub does not know yet whether it can be merged.
		return &delivery.Hindrance{Why: "GitHub refuses the merge: " + said.Message}
	}
	return err
}
