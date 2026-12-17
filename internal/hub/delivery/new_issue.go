package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
)

// Errors of a new issue. After each of them the page asks no more with the same id.
var (
	// ErrNewRepo is returned when the project has got another repository than the card shows.
	ErrNewRepo = errors.New("the project has another repository now, so no issue was opened: ask the chief again")
	// ErrOpened is returned for a card whose issue is there already.
	ErrOpened = errors.New("the issue of this card was opened before, so no second one was")
	// ErrOpening is returned for a card while another page waits for its issue.
	ErrOpening = errors.New("another page has just asked for this issue, so this one has opened none")
	// ErrNobodyKnows is returned when GitHub did not say what it has done, and the issue is not there a while later.
	ErrNobodyKnows = errors.New("GitHub did not say whether it has opened this issue, and it is not among the newest ones: look there before you ask again")
	// ErrOnlyOpened is returned when the issue is there and could not start.
	ErrOnlyOpened = errors.New("the issue is open at GitHub, but the project has got another repository meanwhile, so nothing started")
)

// NewIssueTime is how long an issue may take to show at GitHub. After that nobody knows whether it was opened.
const NewIssueTime = time.Minute

// opening is how long GitHub may take for one answer about a new issue.
const opening = 20 * time.Second

// NewIssue is an issue that the owner wants to have opened and started.
type NewIssue struct {
	Project string
	// Repo is the repository that was on the screen, as owner/name.
	Repo string
	// Title and Body are what the owner has read. The delivery gets exactly these.
	Title, Body string
	// Offer is the card of the chief. One card opens one issue.
	Offer string
	// Browser is the name of the paired browser.
	Browser string
	// ChangeID is the id of this request. The same one again opens nothing.
	ChangeID string
	// Chief says that the chief asks, and not a browser. No rule merges what it starts.
	Chief bool
}

func (n NewIssue) change() store.Change {
	sum := sha256.New()
	for _, part := range []string{n.Project, strings.ToLower(n.Repo), n.Offer, n.Title, n.Body} {
		_, _ = fmt.Fprintf(sum, "%d\n%s\n", len(part), part) // a hash takes all
	}
	return store.Change{ID: n.ChangeID, Request: "open " + hex.EncodeToString(sum.Sum(nil))}
}

// Mark ends the text of an issue that the Hub opens. GitHub does not show it. It has the id of the change, by which the
// Hub finds the issue when the answer of GitHub was lost.
func Mark(changeID string) string { return "<!-- constellation " + changeID + " -->" }

var marked = regexp.MustCompile(`(\r?\n){0,2}<!-- constellation [0-9A-HJKMNP-TV-Z]{26} -->\s*$`)

// unmarked is the text of an issue without the mark, which is nothing for an agent. So an issue that the Hub has
// opened can start later with the words that the owner approved.
func unmarked(body string) string { return marked.ReplaceAllString(body, "") }

func (n NewIssue) marked() string {
	if n.Body == "" {
		return Mark(n.ChangeID)
	}
	return n.Body + "\n\n" + Mark(n.ChangeID)
}

// Open opens an issue at GitHub and starts a delivery of it. It asks GitHub only once for each id. While
// the outcome is not known, it returns ErrUnsure, and the same request again looks whether the issue is there.
func (d *Desk) Open(ctx context.Context, n NewIssue) (store.Delivery, error) {
	if n.ChangeID == "" || n.Browser == "" || n.Offer == "" || strings.TrimSpace(n.Title) == "" {
		return store.Delivery{}, errors.New("a new issue needs an id, a browser, an offer and a title")
	}
	d.starting.Lock()
	defer d.starting.Unlock()
	c := n.change()
	if made, done, err := d.made(ctx, c); done || err != nil {
		return made, err
	}
	number, err := d.open(ctx, n, c)
	if err != nil {
		return store.Delivery{}, err
	}
	made, _, err := d.Engine.Admit(ctx, store.Approval{Key: "browser:" + n.ChangeID, By: d.Engine.Owner, Browser: n.Browser, Change: c,
		Project: n.Project, Repo: n.Repo, Issue: number, Title: n.Title, Body: n.Body, Steered: n.Chief})
	if errors.Is(err, store.ErrWrongRepo) {
		return store.Delivery{}, ErrOnlyOpened
	}
	return made, unsure(c, err) // the issue is there, so the same request again can still start it
}

// open returns the number of the issue, which it opens when this was not asked before.
func (d *Desk) open(ctx context.Context, n NewIssue, c store.Change) (int, error) {
	asked, err := d.Engine.Store.NewIssues(ctx, n.Offer, n.ChangeID)
	if err != nil {
		return 0, unsure(c, err)
	}
	if i := slices.IndexFunc(asked, func(a store.NewIssue) bool { return a.Change.ID == n.ChangeID }); i >= 0 {
		switch a := asked[i]; {
		case a.Change.Request != c.Request:
			return 0, store.ErrOtherChange
		case a.Refused != "":
			return 0, errors.New(a.Refused)
		default:
			number, err := d.find(ctx, a)
			if errors.Is(err, ErrNobodyKnows) {
				return 0, err
			}
			return number, unsure(c, err)
		}
	}
	p, err := d.Engine.Store.Project(ctx, n.Project, 0)
	if err != nil {
		return 0, err
	}
	if repo := repourl.GitHub(p.Spec.Repo); repo == "" || !strings.EqualFold(repo, n.Repo) {
		return 0, ErrNewRepo
	}
	// An older request of the same card, whose outcome nobody knew, may have opened it after all.
	for _, a := range asked {
		if a.Refused != "" {
			continue
		}
		switch _, err := d.find(ctx, a); {
		case err == nil:
			return 0, ErrOpened
		case errors.Is(err, errNotThere):
			return 0, ErrOpening
		case !errors.Is(err, ErrNobodyKnows):
			return 0, fmt.Errorf("the Hub cannot see whether this issue is there already: %w", err)
		}
	}
	sent := false
	ctx, cancel := context.WithTimeout(ctx, opening)
	defer cancel()
	number, err := d.GitHub.NewIssue(ctx, n.Repo, n.Title, n.marked(), func() error {
		err := d.Engine.Store.AskNewIssue(ctx, store.NewIssue{Change: c, Offer: n.Offer, Project: n.Project, Repo: n.Repo, Browser: n.Browser})
		sent = err == nil
		return err
	})
	// What has become of it is stored also when the time is over.
	keep := context.WithoutCancel(ctx)
	if h, ok := errors.AsType[*Hindrance](err); ok && sent {
		if err := d.Engine.Store.EndNewIssue(keep, n.ChangeID, 0, h.Why); err != nil {
			return 0, unsure(c, err)
		}
	}
	switch _, refused := errors.AsType[*Hindrance](err); {
	case err == nil:
		return number, unsure(c, d.Engine.Store.EndNewIssue(keep, n.ChangeID, number, ""))
	case sent && !refused:
		return 0, unsure(c, err)
	}
	return 0, err
}

// errNotThere is for an issue that is not there, and may still come.
var errNotThere = errors.New("GitHub does not show the new issue yet")

// find returns the number of an issue that was asked for before. It looks at GitHub when the answer was lost.
func (d *Desk) find(ctx context.Context, a store.NewIssue) (int, error) {
	if a.Number != 0 {
		return a.Number, nil
	}
	ctx, cancel := context.WithTimeout(ctx, opening)
	defer cancel()
	late := d.Engine.Clock.Now().Sub(a.At) >= NewIssueTime // from before the look
	number, err := d.GitHub.MarkedIssue(ctx, a.Repo, Mark(a.Change.ID))
	switch {
	case err != nil:
		return 0, err
	case number == 0 && late:
		return 0, ErrNobodyKnows
	case number == 0:
		return 0, errNotThere
	}
	return number, d.Engine.Store.EndNewIssue(context.WithoutCancel(ctx), a.Change.ID, number, "")
}
