package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
)

// Errors of the Desk.
var (
	// ErrNoIssue is returned for an issue that is not open in the project's repository.
	ErrNoIssue = errors.New("there is no such open issue in the project's repository")
	// ErrIssueChanged is returned for a start of something else than what is there now.
	ErrIssueChanged = errors.New("the issue or its repository has changed since you opened it, so nothing started: read it again")
)

// OpenIssues is what the Desk needs of GitHub.
type OpenIssues interface {
	// OpenIssues returns the newest open issues of a repository without their texts, and
	// whether there are more.
	OpenIssues(ctx context.Context, repo string) (issues []OpenIssue, more bool, err error)
	// OpenIssue returns an open issue, or ErrNoIssue.
	OpenIssue(ctx context.Context, repo string, number int) (OpenIssue, error)
	// NewIssue opens an issue and returns its number. It calls asked right before the one request that can do it,
	// and an error of that stops it. After that, a Hindrance says that there is no issue, and with every other error
	// nobody knows.
	NewIssue(ctx context.Context, repo, title, body string, asked func() error) (number int, err error)
	// MarkedIssue returns the number of the first issue whose text ends with a mark among the newest ones, open or not, 0 when
	// there is none. An issue that somebody else has opened does not count, whatever its text says.
	MarkedIssue(ctx context.Context, repo, mark string) (number int, err error)
	// EditIssue gives an issue another title and text. A Hindrance says that GitHub refuses it, and with every other
	// error nobody knows. The same again does no harm.
	EditIssue(ctx context.Context, repo string, number int, title, body string) error
}

// OpenIssue is an issue that the owner can start.
type OpenIssue struct {
	Number      int
	Title, Body string
	// By is who wrote it, and Ours says that this is the App.
	By   string
	Ours bool
	// EditedBy is who has changed the text last, "" when nobody has.
	EditedBy  string
	CreatedAt time.Time
	// Level is the risk level that its labels name, if any.
	Level string
	// mark is what Issue has taken off the end of the text.
	mark string
}

// Digest stands for the repository, the title and the text. A start names it, so that the owner
// starts only what was on the screen, also when the project has got another repository since.
func (i OpenIssue) Digest(repo string) string {
	// The first two have only one line. The digests of before began with the title, which is never
	// empty, so none of them can be one of these.
	sum := sha256.Sum256([]byte("\n" + repo + "\n" + i.Title + "\n" + i.Body))
	return hex.EncodeToString(sum[:])
}

// ProjectIssues are the open issues of one project.
type ProjectIssues struct {
	Project string
	Repo    string // "" when the project cannot be read
	Issues  []OpenIssue
	More    bool
	Err     error // why they cannot be read
}

// Desk shows the owner the open issues, and starts the one that the owner picks, or a new one. The Intake does
// the same for a label.
type Desk struct {
	Engine *Engine
	GitHub OpenIssues

	// starting lets one start run at a time. The same request that comes twice at once must not
	// hear from GitHub that the issue has changed while the other one starts it.
	starting sync.Mutex
}

// listing is how long GitHub may take for the issues of all projects. A page waits for them.
const listing = 8 * time.Second

// Issues returns the open issues of each project with a repository at GitHub, by the name of the
// project. One that cannot be read is there too, with the reason, and hides no other.
func (d *Desk) Issues(ctx context.Context) ([]ProjectIssues, error) {
	projects, err := d.Engine.Store.Projects(ctx)
	var unreadable store.UnreadableProjects
	if err != nil && !errors.As(err, &unreadable) {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, listing)
	defer cancel()
	var all []ProjectIssues
	for _, p := range projects {
		if repo := repourl.GitHub(p.Spec.Repo); repo != "" {
			all = append(all, ProjectIssues{Project: string(p.Spec.Project), Repo: repo})
		}
	}
	var wg sync.WaitGroup
	for i := range all {
		p := &all[i]
		wg.Go(func() { p.Issues, p.More, p.Err = d.GitHub.OpenIssues(ctx, p.Repo) })
	}
	wg.Wait()
	for _, u := range unreadable {
		all = append(all, ProjectIssues{Project: u.Project, Err: u.Err})
	}
	slices.SortFunc(all, func(a, b ProjectIssues) int { return strings.Compare(a.Project, b.Project) })
	return all, nil
}

// Issue returns an open issue of a project with its text, as it is at GitHub now.
func (d *Desk) Issue(ctx context.Context, project string, number int) (repo string, issue OpenIssue, err error) {
	p, err := d.Engine.Store.Project(ctx, project, 0)
	if err != nil {
		return "", issue, err
	}
	if repo = repourl.GitHub(p.Spec.Repo); repo == "" {
		return "", issue, ErrNoIssue
	}
	ctx, cancel := context.WithTimeout(ctx, listing)
	defer cancel()
	issue, err = d.GitHub.OpenIssue(ctx, repo, number)
	whole := issue.Body
	issue.Body = unmarked(whole)
	issue.mark = whole[len(issue.Body):]
	return repo, issue, err
}

// Start is a start that the owner asks for in the web app.
type Start struct {
	Project string
	Number  int
	// Digest is that of the issue that the owner read, in the repository where it was.
	Digest string
	// Browser is the name of the paired browser.
	Browser string
	// ChangeID is the id of this request. The same one again starts nothing.
	ChangeID string
	// Chief says that the chief asks, and not a browser. No rule merges what it starts.
	Chief bool
}

// Start starts a delivery of an issue, if it is still what the owner read. It is an approval by
// the owner, as a label is. An issue that has an open delivery starts nothing, and gets that one.
func (d *Desk) Start(ctx context.Context, s Start) (store.Delivery, error) {
	if s.ChangeID == "" || s.Browser == "" {
		return store.Delivery{}, errors.New("a start needs an id and a browser")
	}
	d.starting.Lock()
	defer d.starting.Unlock()
	c := store.Change{ID: s.ChangeID, Request: fmt.Sprintf("start %s#%d %s", s.Project, s.Number, s.Digest)}
	if made, done, err := d.made(ctx, c); done || err != nil {
		return made, err
	}
	started, failed := d.start(ctx, s, c)
	if failed != nil {
		// The delivery can be there all the same, when only the read after it has failed.
		if made, done, err := d.made(ctx, c); done || err != nil {
			return made, err
		}
	}
	return started, failed
}

// made returns the delivery of a start that was made.
func (d *Desk) made(ctx context.Context, c store.Change) (made store.Delivery, done bool, err error) {
	id, done, err := d.Engine.Store.ChangeMade(ctx, c)
	if done {
		made, err = d.Engine.Store.Delivery(ctx, id)
	}
	return made, done, unsure(c, err)
}

func (d *Desk) start(ctx context.Context, s Start, c store.Change) (store.Delivery, error) {
	repo, issue, err := d.Issue(ctx, s.Project, s.Number)
	if err != nil {
		return store.Delivery{}, err
	}
	if issue.Digest(repo) != s.Digest {
		return store.Delivery{}, ErrIssueChanged
	}
	made, _, err := d.Engine.Admit(ctx, store.Approval{Key: "browser:" + s.ChangeID, By: d.Engine.Owner, Browser: s.Browser, Change: c,
		Project: s.Project, Repo: repo, Issue: issue.Number, Title: issue.Title, Body: issue.Body, Level: issue.Level, Steered: s.Chief})
	if errors.Is(err, store.ErrWrongRepo) { // the project got another one just now
		err = ErrIssueChanged
	}
	return made, err
}
