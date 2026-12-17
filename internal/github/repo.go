package github

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/delivery"
)

// readyLabel shows the owner that a pull request waits for a decision.
const readyLabel = "ready-for-human"

var (
	_ delivery.GitHub = (*App)(nil)
	_ delivery.Issues = (*App)(nil)
)

// variables returns the variables of a query about a repository.
func variables(repo string, more map[string]any) (map[string]any, error) {
	owner, name, err := split(repo)
	if err != nil {
		return nil, err
	}
	all := map[string]any{"owner": owner, "name": name}
	for k, v := range more {
		all[k] = v
	}
	return all, nil
}

// actor is who did something. An app has a login too, and it can be the same as the one
// of a person: only the type tells them apart.
type actor struct {
	Type  string `json:"__typename"`
	Login string `json:"login"`
	ID    int64  `json:"databaseId"`
}

// who has the fields of an actor.
const who = `{__typename login ...on User{databaseId}}`

// name returns the login, and for the owner always the one of the settings. So whoever
// has that login and is not the owner gets another name.
func (o Owner) name(a *actor) string {
	switch {
	case a == nil:
		return "a deleted account"
	case a.Type != "User":
		return a.Login + "[bot]"
	case a.ID == o.ID:
		return o.Login
	case strings.EqualFold(a.Login, o.Login):
		return fmt.Sprintf("%s (another account, %d)", a.Login, a.ID)
	}
	return a.Login
}

// Private says whether a repository is private. An internal one of an enterprise is private too.
func (a *App) Private(ctx context.Context, repo string) (bool, error) {
	vars, err := variables(repo, nil)
	if err != nil {
		return false, err
	}
	var data struct {
		Repository *struct {
			Private bool `json:"isPrivate"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!){repository(owner:$owner,name:$name,followRenames:false){isPrivate}}`, vars, &data); err != nil {
		return false, err
	}
	if data.Repository == nil {
		return false, fmt.Errorf("GitHub does not show the repository %s", repo)
	}
	return data.Repository.Private, nil
}

// Head returns the newest commit of a branch, or "" when there is no such branch.
func (a *App) Head(ctx context.Context, repo, branch string) (string, error) {
	vars, err := variables(repo, map[string]any{"ref": "refs/heads/" + branch})
	if err != nil {
		return "", err
	}
	var data struct {
		Repository *struct {
			Ref *struct {
				Target struct {
					OID string `json:"oid"`
				} `json:"target"`
			} `json:"ref"`
		} `json:"repository"`
	}
	err = a.query(ctx, repo, `query($owner:String!,$name:String!,$ref:String!){repository(owner:$owner,name:$name,followRenames:false){ref(qualifiedName:$ref){target{oid}}}}`, vars, &data)
	switch {
	case err != nil:
		return "", err
	case data.Repository == nil:
		return "", fmt.Errorf("GitHub shows no repository %s", repo)
	case data.Repository.Ref == nil:
		return "", nil
	}
	return data.Repository.Ref.Target.OID, nil
}

// maxEvents is how many events of a pull request are read.
const maxEvents = 100

const pullFields = `fragment pull on PullRequest{id number state isDraft isCrossRepository title body headRefOid baseRefName
	labels(first:100){nodes{name}}
	timelineItems(itemTypes:[UNLABELED_EVENT],last:100){nodes{...on UnlabeledEvent{label{name} actor` + who + `}}}}`

type pull struct {
	ID                string `json:"id"`
	Number            int    `json:"number"`
	State             string `json:"state"`
	IsDraft           bool   `json:"isDraft"`
	IsCrossRepository bool   `json:"isCrossRepository"`
	Title             string `json:"title"`
	Body              string `json:"body"`
	HeadRefOID        string `json:"headRefOid"`
	BaseRefName       string `json:"baseRefName"`
	Labels            struct {
		Nodes []label `json:"nodes"`
	} `json:"labels"`
	TimelineItems struct {
		Nodes []struct {
			Label label  `json:"label"`
			Actor *actor `json:"actor"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

type label struct {
	Name string `json:"name"`
}

func (l label) is(name string) bool { return strings.EqualFold(l.Name, name) }

func (p pull) ready() bool {
	return slices.ContainsFunc(p.Labels.Nodes, func(l label) bool { return l.is(readyLabel) })
}

func (p pull) seen(o Owner) *delivery.Pull {
	out := &delivery.Pull{Number: p.Number, State: delivery.PullState(strings.ToLower(p.State)), Head: p.HeadRefOID, Base: p.BaseRefName,
		Title: p.Title, Body: p.Body, Draft: p.IsDraft, Ready: p.ready()}
	for _, e := range slices.Backward(p.TimelineItems.Nodes) {
		if !out.Ready && e.Label.is(readyLabel) {
			out.HiddenBy = o.name(e.Actor)
			break
		}
	}
	if !out.Ready && out.HiddenBy == "" && len(p.TimelineItems.Nodes) == maxEvents {
		out.HiddenBy = "somebody" // it can be further back
	}
	return out
}

// Pull returns a pull request, by its number or by its branch.
func (a *App) Pull(ctx context.Context, repo, branch string, number int) (*delivery.Pull, error) {
	if number != 0 {
		p, err := a.pull(ctx, repo, number)
		if err != nil {
			return nil, err
		}
		return p.seen(a.owner), nil
	}
	pulls, err := a.pulls(ctx, repo, branch)
	if err != nil || len(pulls) == 0 {
		return nil, err
	}
	return pulls[max(0, slices.IndexFunc(pulls, func(p pull) bool { return p.State == "OPEN" }))].seen(a.owner), nil
}

// pulls returns the pull requests of a branch, the newest one first.
func (a *App) pulls(ctx context.Context, repo, branch string) ([]pull, error) {
	vars, err := variables(repo, map[string]any{"branch": branch})
	if err != nil {
		return nil, err
	}
	var data struct {
		Repository *struct {
			PullRequests struct {
				Nodes []pull `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$branch:String!){repository(owner:$owner,name:$name,followRenames:false){
		pullRequests(headRefName:$branch,first:100,orderBy:{field:CREATED_AT,direction:DESC}){nodes{...pull}}}} `+pullFields, vars, &data); err != nil {
		return nil, err
	}
	if data.Repository == nil {
		return nil, fmt.Errorf("GitHub shows no repository %s", repo)
	}
	// A fork can have a branch of the same name.
	return slices.DeleteFunc(data.Repository.PullRequests.Nodes, func(p pull) bool { return p.IsCrossRepository }), nil
}

func (a *App) pull(ctx context.Context, repo string, number int) (p pull, err error) {
	vars, err := variables(repo, map[string]any{"number": number})
	if err != nil {
		return p, err
	}
	var data struct {
		Repository *struct {
			PullRequest *pull `json:"pullRequest"`
		} `json:"repository"`
	}
	err = a.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name,followRenames:false){pullRequest(number:$number){...pull}}} `+pullFields, vars, &data)
	if err == nil && (data.Repository == nil || data.Repository.PullRequest == nil) {
		err = fmt.Errorf("GitHub shows no pull request %d of %s", number, repo)
	}
	if err != nil {
		return p, err
	}
	return *data.Repository.PullRequest, nil
}

// OpenPull opens a draft.
func (a *App) OpenPull(ctx context.Context, repo string, n delivery.NewPull) (*delivery.Pull, error) {
	var made struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	err := a.call(ctx, repo, "POST", "/repos/"+repo+"/pulls", map[string]any{"title": n.Title, "body": n.Body, "head": n.Branch, "base": n.Base, "draft": true}, &made)
	if err != nil {
		return nil, err
	}
	return &delivery.Pull{Number: made.Number, State: delivery.PullOpen, Head: made.Head.SHA, Base: made.Base.Ref, Title: made.Title, Body: made.Body, Draft: true}, nil
}

// DescribePull changes the title and the text.
func (a *App) DescribePull(ctx context.Context, repo string, number int, title, body string) error {
	return a.call(ctx, repo, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", repo, number), map[string]any{"title": title, "body": body}, nil)
}

// ReopenPull opens a pull request again that was closed without a merge. One that is open already is left as it
// is, so the same call again does no harm. One that is merged stays so, and GitHub's reason for any refusal is in the error.
func (a *App) ReopenPull(ctx context.Context, repo string, number int) error {
	p, err := a.pull(ctx, repo, number)
	switch {
	case err != nil:
		return err
	case p.State == "OPEN":
		return nil
	case p.State == "MERGED":
		return fmt.Errorf("pull request %d is merged", number)
	}
	return a.call(ctx, repo, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", repo, number), map[string]any{"state": "open"}, nil)
}

// EndDraft makes a draft an ordinary pull request.
func (a *App) EndDraft(ctx context.Context, repo string, number int) error {
	p, err := a.pull(ctx, repo, number)
	if err != nil || !p.IsDraft {
		return err
	}
	return a.query(ctx, repo, `mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": p.ID}, &struct{}{})
}

// ShowReady sets the label for the owner, if the pull request is at this commit before
// and after.
func (a *App) ShowReady(ctx context.Context, repo string, number int, commit string) error {
	p, err := a.pull(ctx, repo, number)
	if err != nil {
		return err
	}
	if p.HeadRefOID != commit {
		return fmt.Errorf("pull request %d is at %s and not at %s", number, p.HeadRefOID, commit)
	}
	if err := a.call(ctx, repo, "POST", fmt.Sprintf("/repos/%s/issues/%d/labels", repo, number), map[string]any{"labels": []string{readyLabel}}, nil); err != nil {
		return err
	}
	if p, err = a.pull(ctx, repo, number); err == nil {
		switch {
		case p.HeadRefOID != commit:
			err = fmt.Errorf("pull request %d went to %s while it got its label", number, p.HeadRefOID)
		case !p.ready():
			return fmt.Errorf("pull request %d does not show its label yet", number)
		default:
			return nil
		}
	}
	return errors.Join(err, a.HideReady(ctx, repo, number))
}

// HideReady takes the label away.
func (a *App) HideReady(ctx context.Context, repo string, number int) error {
	return a.unlabel(ctx, repo, number, readyLabel)
}

func (a *App) unlabel(ctx context.Context, repo string, number int, name string) error {
	err := a.call(ctx, repo, "DELETE", fmt.Sprintf("/repos/%s/issues/%d/labels/%s", repo, number, url.PathEscape(name)), nil, nil)
	if isStatus(err, http.StatusNotFound) {
		// Either it has no such label, or it is out of reach.
		var labels []label
		readErr := a.call(ctx, repo, "GET", fmt.Sprintf("/repos/%s/issues/%d/labels?per_page=100", repo, number), nil, &labels)
		if readErr == nil && !slices.ContainsFunc(labels, func(l label) bool { return l.is(name) }) {
			return nil
		}
		return errors.Join(err, readErr)
	}
	return err
}

// maxFiles is how many files GitHub lists for a comparison.
const maxFiles = 300

// Diff returns what a commit changes, seen from a base branch. It fails for a change that
// GitHub does not list in full, because nothing can check what is left out.
func (a *App) Diff(ctx context.Context, repo, base, commit string) (d delivery.Diff, err error) {
	// The base can move between two pages.
	from, err := a.Head(ctx, repo, base)
	if err != nil {
		return d, err
	}
	if from == "" {
		return d, fmt.Errorf("%s has no branch %s", repo, base)
	}
	d.Base = from
	for page := 1; ; page++ {
		var answer struct {
			TotalCommits int `json:"total_commits"`
			Commits      []struct {
				SHA    string `json:"sha"`
				Commit struct {
					Message string `json:"message"`
				} `json:"commit"`
			} `json:"commits"`
			Files []struct {
				Filename         string `json:"filename"`
				PreviousFilename string `json:"previous_filename"`
				Additions        int    `json:"additions"`
				Deletions        int    `json:"deletions"`
			} `json:"files"`
		}
		if err := a.call(ctx, repo, "GET", fmt.Sprintf("/repos/%s/compare/%s...%s?per_page=100&page=%d", repo, from, url.PathEscape(commit), page), nil, &answer); err != nil {
			return delivery.Diff{}, err
		}
		if page == 1 { // the other pages have only commits
			if d.RiskPaths, err = a.file(ctx, repo, from, delivery.RiskPathsFile); err != nil {
				return delivery.Diff{}, err
			}
			if len(answer.Files) >= maxFiles {
				return delivery.Diff{}, fmt.Errorf("the change has %d files or more, and GitHub lists no more than that", maxFiles)
			}
			for _, f := range answer.Files {
				d.Files = append(d.Files, delivery.File{Path: f.Filename, Additions: f.Additions, Removed: f.Deletions})
				if f.PreviousFilename != "" {
					d.Files = append(d.Files, delivery.File{Path: f.PreviousFilename})
				}
			}
		}
		for _, c := range answer.Commits {
			d.Commits = append(d.Commits, delivery.Commit{SHA: c.SHA, Message: c.Commit.Message})
		}
		if len(d.Commits) >= answer.TotalCommits {
			if n := len(d.Commits); n != answer.TotalCommits || n > 0 && d.Commits[n-1].SHA != commit {
				return delivery.Diff{}, fmt.Errorf("the list of commits does not end with %s", commit)
			}
			return d, nil
		}
		if len(answer.Commits) == 0 {
			return delivery.Diff{}, fmt.Errorf("GitHub lists %d of %d commits", len(d.Commits), answer.TotalCommits)
		}
	}
}

// file returns a file of a commit, or nil when there is none.
func (a *App) file(ctx context.Context, repo, commit, path string) ([]byte, error) {
	var answer struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	err := a.call(ctx, repo, "GET", fmt.Sprintf("/repos/%s/contents/%s?ref=%s", repo, path, commit), nil, &answer)
	if isStatus(err, http.StatusNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if answer.Type != "file" || answer.Encoding != "base64" {
		return nil, fmt.Errorf("%s of %s is no file that can be read", path, commit) // a link, or more than 1 MB
	}
	return base64.StdEncoding.DecodeString(strings.ReplaceAll(answer.Content, "\n", ""))
}

// Labelled returns the open issues that have a label now.
func (a *App) Labelled(ctx context.Context, repo, name string) (issues []delivery.Issue, err error) {
	var after *string
	for {
		vars, err := variables(repo, map[string]any{"label": name, "after": after})
		if err != nil {
			return nil, err
		}
		var data struct {
			Repository *struct {
				Issues struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []issue `json:"nodes"`
				} `json:"issues"`
			} `json:"repository"`
		}
		if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$label:String!,$after:String){repository(owner:$owner,name:$name,followRenames:false){
			issues(labels:[$label],states:OPEN,first:50,after:$after){pageInfo{hasNextPage endCursor} nodes{number title body lastEditedAt editor`+who+` labels(first:100){nodes{name}}
			timelineItems(itemTypes:[LABELED_EVENT,RENAMED_TITLE_EVENT,TRANSFERRED_EVENT,REOPENED_EVENT],last:100){nodes{__typename
				...on LabeledEvent{id createdAt label{name} actor`+who+`}
				...on RenamedTitleEvent{createdAt actor`+who+`}
				...on TransferredEvent{createdAt actor`+who+`}
				...on ReopenedEvent{createdAt actor`+who+`}}}}}}}`, vars, &data); err != nil {
			return nil, err
		}
		if data.Repository == nil {
			return nil, fmt.Errorf("GitHub shows no repository %s", repo)
		}
		for _, i := range data.Repository.Issues.Nodes {
			if seen, ok := i.seen(a.owner, name); ok {
				issues = append(issues, seen)
			}
		}
		if !data.Repository.Issues.PageInfo.HasNextPage {
			return issues, nil
		}
		after = &data.Repository.Issues.PageInfo.EndCursor
	}
}

type issue struct {
	Number        int        `json:"number"`
	Title         string     `json:"title"`
	Body          string     `json:"body"`
	LastEditedAt  *time.Time `json:"lastEditedAt"`
	Editor        *actor     `json:"editor"`
	Labels        labels     `json:"labels"`
	TimelineItems struct {
		Nodes []struct {
			Type      string    `json:"__typename"`
			ID        string    `json:"id"`
			CreatedAt time.Time `json:"createdAt"`
			Label     label     `json:"label"`
			Actor     *actor    `json:"actor"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

// seen finds who set the label last, and who changed the issue since.
func (i issue) seen(o Owner, name string) (delivery.Issue, bool) {
	out := delivery.Issue{Number: i.Number, Title: i.Title, Body: i.Body, Level: i.Labels.level()}
	var set time.Time
	for _, e := range slices.Backward(i.TimelineItems.Nodes) {
		if e.Type == "LabeledEvent" && e.Label.is(name) {
			out.Key, out.By, set = "github:"+e.ID, o.name(e.Actor), e.CreatedAt
			break
		}
	}
	if out.Key == "" {
		return out, false // nobody knows who set it
	}
	// GitHub's times are whole seconds, so the same second counts as later. An edit counts
	// also when it is by who set the label: it can hide an earlier one by somebody else.
	if i.LastEditedAt != nil && !i.LastEditedAt.Before(set) {
		out.ChangedBy = o.name(i.Editor)
	}
	for _, e := range i.TimelineItems.Nodes {
		if e.Type == "LabeledEvent" || e.CreatedAt.Before(set) || e.Type == "ReopenedEvent" && o.name(e.Actor) == out.By {
			continue
		}
		out.ChangedBy = o.name(e.Actor)
	}
	return out, true
}

// openIssues is how many issues a list has at most.
const openIssues = 100

// OpenIssues returns the newest open issues without their texts.
func (a *App) OpenIssues(ctx context.Context, repo string) (issues []delivery.OpenIssue, more bool, err error) {
	vars, err := variables(repo, map[string]any{"first": openIssues})
	if err != nil {
		return nil, false, err
	}
	var data struct {
		Repository *struct {
			Issues struct {
				PageInfo struct {
					HasNextPage bool `json:"hasNextPage"`
				} `json:"pageInfo"`
				Nodes []openIssue `json:"nodes"`
			} `json:"issues"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$first:Int!){repository(owner:$owner,name:$name,followRenames:false){
		issues(states:OPEN,first:$first,orderBy:{field:CREATED_AT,direction:DESC}){pageInfo{hasNextPage} nodes{number title createdAt}}}}`, vars, &data); err != nil {
		return nil, false, err
	}
	if data.Repository == nil {
		return nil, false, fmt.Errorf("GitHub shows no repository %s", repo)
	}
	for _, i := range data.Repository.Issues.Nodes {
		issues = append(issues, i.read(a.owner))
	}
	return issues, data.Repository.Issues.PageInfo.HasNextPage, nil
}

// OpenIssue returns an open issue with its text, or delivery.ErrNoIssue.
func (a *App) OpenIssue(ctx context.Context, repo string, number int) (delivery.OpenIssue, error) {
	vars, err := variables(repo, map[string]any{"number": number})
	if err != nil {
		return delivery.OpenIssue{}, err
	}
	var data struct {
		Repository *struct {
			Issue *openIssue `json:"issue"`
		} `json:"repository"`
	}
	err = a.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name,followRenames:false){
		issue(number:$number){number title body state createdAt author`+who+` viewerDidAuthor editor`+who+` labels(first:100){nodes{name}}}}}`, vars, &data)
	switch {
	case isStatus(err, http.StatusNotFound): // no issue, or a pull request
		return delivery.OpenIssue{}, delivery.ErrNoIssue
	case err != nil:
		return delivery.OpenIssue{}, err
	case data.Repository == nil:
		return delivery.OpenIssue{}, fmt.Errorf("GitHub shows no repository %s", repo)
	case data.Repository.Issue == nil || data.Repository.Issue.State != "OPEN":
		return delivery.OpenIssue{}, delivery.ErrNoIssue
	}
	return data.Repository.Issue.read(a.owner), nil
}

// NewIssue opens an issue as the App. GitHub opens one for each request, so it is sent once: again only after
// GitHub has said that it did not take the token.
func (a *App) NewIssue(ctx context.Context, repo, title, body string, asked func() error) (int, error) {
	// All that can fail before the request, so that what fails after it is about the issue.
	if _, err := a.token(ctx, repo); err != nil {
		return 0, err
	}
	if err := a.paused(repo); err != nil {
		return 0, err
	}
	if err := asked(); err != nil {
		return 0, err
	}
	var made struct {
		Number int `json:"number"`
	}
	err := a.call(ctx, repo, "POST", "/repos/"+repo+"/issues", map[string]any{"title": title, "body": body}, &made)
	// With 408 something on the way has lost its patience, and nobody knows what GitHub did.
	if said, ok := errors.AsType[*Error](err); ok && said.Status/100 == 4 && said.Status != http.StatusRequestTimeout {
		return 0, &delivery.Hindrance{Why: "GitHub refuses the new issue: " + said.Message}
	}
	if err == nil && made.Number < 1 {
		err = errors.New("GitHub does not say which number the new issue has")
	}
	return made.Number, err
}

// EditIssue changes the title and the text of an issue, and nothing else of it.
func (a *App) EditIssue(ctx context.Context, repo string, number int, title, body string) error {
	err := a.call(ctx, repo, "PATCH", fmt.Sprintf("/repos/%s/issues/%d", repo, number), map[string]any{"title": title, "body": body}, nil)
	if said, ok := errors.AsType[*Error](err); ok && said.Status/100 == 4 && said.Status != http.StatusRequestTimeout {
		return &delivery.Hindrance{Why: "GitHub refuses the new text: " + said.Message}
	}
	return err
}

// MarkedIssue looks through the newest issues that the App has opened. Somebody else can copy a mark into one of
// theirs, which can be older.
func (a *App) MarkedIssue(ctx context.Context, repo, mark string) (number int, err error) {
	vars, err := variables(repo, map[string]any{"first": openIssues})
	if err != nil {
		return 0, err
	}
	var data struct {
		Repository *struct {
			Issues struct {
				Nodes []openIssue `json:"nodes"`
			} `json:"issues"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$first:Int!){repository(owner:$owner,name:$name,followRenames:false){
		issues(first:$first,orderBy:{field:CREATED_AT,direction:DESC}){nodes{number body viewerDidAuthor}}}}`, vars, &data); err != nil {
		return 0, err
	}
	if data.Repository == nil {
		return 0, fmt.Errorf("GitHub shows no repository %s", repo)
	}
	for _, i := range data.Repository.Issues.Nodes {
		if i.Ours && strings.HasSuffix(strings.TrimSpace(i.Body), mark) && (number == 0 || i.Number < number) {
			number = i.Number
		}
	}
	return number, nil
}

type openIssue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"createdAt"`
	Author    *actor    `json:"author"`
	Ours      bool      `json:"viewerDidAuthor"`
	Editor    *actor    `json:"editor"`
	Labels    labels    `json:"labels"`
}

func (i openIssue) read(o Owner) delivery.OpenIssue {
	out := delivery.OpenIssue{Number: i.Number, Title: i.Title, Body: i.Body, By: o.name(i.Author), Ours: i.Ours, CreatedAt: i.CreatedAt, Level: i.Labels.level()}
	if i.Editor != nil {
		out.EditedBy = o.name(i.Editor)
	}
	return out
}

type labels struct {
	Nodes []label `json:"nodes"`
}

// OpenPulls returns the newest open pull requests, whoever made them.
func (a *App) OpenPulls(ctx context.Context, repo string) (pulls []delivery.OpenPull, more bool, err error) {
	vars, err := variables(repo, nil)
	if err != nil {
		return nil, false, err
	}
	var data struct {
		Repository *struct {
			PullRequests struct {
				PageInfo struct {
					HasNextPage bool `json:"hasNextPage"`
				} `json:"pageInfo"`
				Nodes []openPull `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!){repository(owner:$owner,name:$name,followRenames:false){
		pullRequests(states:OPEN,first:100,orderBy:{field:CREATED_AT,direction:DESC}){pageInfo{hasNextPage} nodes{number title createdAt isDraft isCrossRepository headRefName author`+who+`
			reviewDecision latestOpinionatedReviews(first:100,writersOnly:true){nodes{state}}
			commits(last:1){nodes{commit{statusCheckRollup{state}}}}}}}}`, vars, &data); err != nil {
		return nil, false, err
	}
	if data.Repository == nil {
		return nil, false, fmt.Errorf("GitHub shows no repository %s", repo)
	}
	for _, p := range data.Repository.PullRequests.Nodes {
		seen := delivery.OpenPull{Number: p.Number, Title: p.Title, By: a.owner.name(p.Author), CreatedAt: p.CreatedAt, Draft: p.IsDraft, Review: p.review(), Checks: p.checks()}
		if !p.IsCrossRepository {
			seen.Branch = p.HeadRefName
		}
		pulls = append(pulls, seen)
	}
	return pulls, data.Repository.PullRequests.PageInfo.HasNextPage, nil
}

type openPull struct {
	Number            int       `json:"number"`
	Title             string    `json:"title"`
	CreatedAt         time.Time `json:"createdAt"`
	IsDraft           bool      `json:"isDraft"`
	IsCrossRepository bool      `json:"isCrossRepository"`
	HeadRefName       string    `json:"headRefName"`
	Author            *actor    `json:"author"`
	ReviewDecision    string    `json:"reviewDecision"`
	// Reviews has the last one of each person with write access that approves or asks for changes.
	Reviews struct {
		Nodes []struct {
			State string `json:"state"`
		} `json:"nodes"`
	} `json:"latestOpinionatedReviews"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					State string `json:"state"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// review follows GitHub's decision. It makes none for a branch that requires no review, so then
// the reviews themselves count.
func (p openPull) review() delivery.Review {
	said := []string{p.ReviewDecision}
	if p.ReviewDecision == "" {
		for _, r := range p.Reviews.Nodes {
			said = append(said, r.State)
		}
	}
	switch {
	case slices.Contains(said, "CHANGES_REQUESTED"):
		return delivery.ReviewChanges
	case slices.Contains(said, "APPROVED"):
		return delivery.ReviewApproved
	}
	return delivery.ReviewNeeded
}

func (p openPull) checks() delivery.Checks {
	if len(p.Commits.Nodes) == 0 || p.Commits.Nodes[0].Commit.StatusCheckRollup == nil {
		return ""
	}
	return checksOf(p.Commits.Nodes[0].Commit.StatusCheckRollup.State)
}

// checksOf reads the state of a statusCheckRollup.
func checksOf(state string) delivery.Checks {
	switch state {
	case "SUCCESS":
		return delivery.ChecksPassed
	case "FAILURE", "ERROR":
		return delivery.ChecksFailed
	}
	return delivery.ChecksRunning
}

// level returns the strictest risk level that the labels name, or "".
func (l labels) level() (strictest string) {
	for _, l := range l.Nodes {
		for name, level := range map[string]string{"level:L1": "L1", "level:L2": "L2", "risk:high": "L2", "level:L3": "L3", "level:L4": "L4"} {
			if l.is(name) && (strictest == "" || level < strictest) {
				strictest = level
			}
		}
	}
	return strictest
}

// Refuse takes the label away from an issue and says there why nothing starts.
func (a *App) Refuse(ctx context.Context, repo string, number int, name, why string) error {
	// The label first: as long as it is there, this is done again, and an issue must not
	// get the same comment many times.
	if err := a.unlabel(ctx, repo, number, name); err != nil {
		return err
	}
	return a.call(ctx, repo, "POST", fmt.Sprintf("/repos/%s/issues/%d/comments", repo, number), map[string]any{"body": why}, nil)
}

// IssuesToRead returns the newest open issues with their texts.
func (a *App) IssuesToRead(ctx context.Context, repo string) (issues []delivery.OpenIssue, more bool, err error) {
	vars, err := variables(repo, map[string]any{"first": openIssues})
	if err != nil {
		return nil, false, err
	}
	var data struct {
		Repository *struct {
			Issues struct {
				PageInfo struct {
					HasNextPage bool `json:"hasNextPage"`
				} `json:"pageInfo"`
				Nodes []openIssue `json:"nodes"`
			} `json:"issues"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$first:Int!){repository(owner:$owner,name:$name,followRenames:false){
		issues(states:OPEN,first:$first,orderBy:{field:CREATED_AT,direction:DESC}){pageInfo{hasNextPage} nodes{number title body createdAt author`+who+` viewerDidAuthor editor`+who+`}}}}`, vars, &data); err != nil {
		return nil, false, err
	}
	if data.Repository == nil {
		return nil, false, fmt.Errorf("GitHub shows no repository %s", repo)
	}
	for _, i := range data.Repository.Issues.Nodes {
		issues = append(issues, i.read(a.owner))
	}
	return issues, data.Repository.Issues.PageInfo.HasNextPage, nil
}

// BaseChecks returns what CI says about the newest commit of a branch, with at most 100 of its checks.
func (a *App) BaseChecks(ctx context.Context, repo, branch string) (out delivery.BaseChecks, err error) {
	vars, err := variables(repo, map[string]any{"ref": "refs/heads/" + branch})
	if err != nil {
		return out, err
	}
	var data struct {
		Repository *struct {
			Ref *struct {
				Target struct {
					Rollup *struct {
						State    string `json:"state"`
						Contexts struct {
							Nodes []struct {
								Name       string `json:"name"`
								Conclusion string `json:"conclusion"`
								Context    string `json:"context"`
								State      string `json:"state"`
							} `json:"nodes"`
						} `json:"contexts"`
					} `json:"statusCheckRollup"`
				} `json:"target"`
			} `json:"ref"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$ref:String!){repository(owner:$owner,name:$name,followRenames:false){
		ref(qualifiedName:$ref){target{...on Commit{statusCheckRollup{state contexts(first:100){nodes{...on CheckRun{name conclusion} ...on StatusContext{context state}}}}}}}}}`, vars, &data); err != nil {
		return out, err
	}
	if data.Repository == nil || data.Repository.Ref == nil {
		return out, fmt.Errorf("GitHub shows no branch %s of %s", branch, repo)
	}
	rollup := data.Repository.Ref.Target.Rollup
	if rollup == nil {
		return out, nil
	}
	out.Checks = checksOf(rollup.State)
	for _, c := range rollup.Contexts.Nodes {
		name, bad := c.Name, slices.Contains([]string{"FAILURE", "TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED"}, c.Conclusion)
		if c.Context != "" {
			name, bad = c.Context, c.State == "FAILURE" || c.State == "ERROR"
		}
		if bad {
			out.Failed = append(out.Failed, name)
		}
	}
	return out, nil
}
