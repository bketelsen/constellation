package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"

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

// MayMerge says whether GitHub would let a commit of a pull request be merged now, and nobody asks
// for changes.
func (a *App) MayMerge(ctx context.Context, repo string, number int, commit string) error {
	vars, err := variables(repo, map[string]any{"number": number})
	if err != nil {
		return err
	}
	var data struct {
		Repository *struct {
			Squash      bool `json:"squashMergeAllowed"`
			PullRequest *struct {
				State          string `json:"state"`
				Head           string `json:"headRefOid"`
				Draft          bool   `json:"isDraft"`
				Merge          string `json:"mergeStateStatus"`
				ReviewDecision string `json:"reviewDecision"`
				Reviews        struct {
					PageInfo struct {
						HasNextPage bool `json:"hasNextPage"`
					} `json:"pageInfo"`
					Nodes []opinion `json:"nodes"`
				} `json:"latestOpinionatedReviews"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name,followRenames:false){squashMergeAllowed
		pullRequest(number:$number){state headRefOid isDraft mergeStateStatus reviewDecision latestOpinionatedReviews(first:100){pageInfo{hasNextPage} nodes{state author`+who+`}}}}}`, vars, &data); err != nil {
		return err
	}
	if data.Repository == nil || data.Repository.PullRequest == nil {
		return fmt.Errorf("GitHub shows no pull request %d of %s", number, repo)
	}
	p := data.Repository.PullRequest
	stays := func(format string, args ...any) error {
		return &delivery.Hindrance{Why: fmt.Sprintf(format, args...), Stays: true}
	}
	waits := func(format string, args ...any) error {
		return &delivery.Hindrance{Why: fmt.Sprintf(format, args...)}
	}
	switch {
	case p.Head != commit || p.State != "OPEN":
		return waits("the pull request has changed")
	case p.Draft:
		return stays("somebody made the pull request a draft")
	case !data.Repository.Squash:
		return stays("the repository does not allow squash merges")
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

// Merge squashes a pull request into its base, if this commit is still its newest one. The call can
// be made again: GitHub merges a pull request only once. The message is the title and the text that
// were checked, and not those of the single commits.
func (a *App) Merge(ctx context.Context, repo string, number int, commit, title, text string) error {
	_, name, err := split(repo)
	if err != nil {
		return err
	}
	proof, err := a.proof()
	if err != nil {
		return err
	}
	t, err := a.mint(ctx, proof, repo, name, mergePermissions)
	if isStatus(err, http.StatusUnprocessableEntity) {
		return &delivery.Hindrance{Why: "the GitHub App needs the permission to write contents in this repository, which a merge takes, and does not have it", Stays: true}
	} else if err != nil {
		return err
	}
	var answer struct {
		Merged bool `json:"merged"`
	}
	err = a.send(ctx, t.value, repo, "PUT", fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, number), map[string]any{"sha": commit, "merge_method": "squash", "commit_title": title, "commit_message": text}, &answer)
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
