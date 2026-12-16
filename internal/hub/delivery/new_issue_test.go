package delivery_test

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// opener is a page with a card of the chief for a new issue.
type opener struct {
	*world
	gh   *shelf
	desk *delivery.Desk
}

func newOpener(t *testing.T) *opener {
	w, gh := newWorld(t), &shelf{down: map[string]bool{}}
	return &opener{w, gh, &delivery.Desk{Engine: w.engine, GitHub: gh}}
}

func (o *opener) id() string {
	return ulid.MustNew(ulid.Timestamp(o.clock.Now()), rand.Reader).String()
}

func (o *opener) card() delivery.NewIssue {
	return delivery.NewIssue{Project: "web", Repo: "acme/web", Title: "Close the menu", Body: "It stays open.", Offer: o.id(), Browser: "phone", ChangeID: o.id()}
}

// has wants so many issues at GitHub and so many deliveries.
func (o *opener) has(issues, deliveries int) {
	o.t.Helper()
	if got := [2]int{len(o.gh.opened), len(o.open())}; got != [2]int{issues, deliveries} {
		o.t.Errorf("%d issues and %d deliveries, want %d and %d", got[0], got[1], issues, deliveries)
	}
}

var errLost = errors.New("the connection was lost")

// The delivery gets exactly the words of the owner, GitHub also the mark. The same request again does nothing, and
// neither does another page with the same card.
func TestTheOwnerOpensAnIssue(t *testing.T) {
	o := newOpener(t)
	n := o.card()
	n.Body = "    It stays open.\n"
	d, err := o.desk.Open(ctx, n)
	o.ok(err)
	if a := d.Approval; a.By != owner || a.Title != n.Title || a.Body != n.Body || a.Repo != "acme/web" || a.Issue != 40 || a.Browser != "" {
		t.Errorf("%+v", a)
	}
	if got := o.gh.opened[0]; got.Title != n.Title || got.Body != "    It stays open.\n\n\n<!-- constellation "+n.ChangeID+" -->" {
		t.Errorf("%+v", got)
	}
	_, err = o.engine.Cancel(ctx, d.ID, "")
	o.ok(err)
	o.gh.down["acme/web"] = true
	if again, err := o.desk.Open(ctx, n); err != nil || again.ID != d.ID {
		t.Errorf("the same request again: %s, %v", again.ID, err)
	}
	other := n
	other.Title = "Another"
	if _, err := o.desk.Open(ctx, other); !errors.Is(err, store.ErrOtherChange) {
		t.Errorf("other words with the same id: %v", err)
	}
	other.ChangeID = o.id()
	if _, err := o.desk.Open(ctx, other); !errors.Is(err, delivery.ErrOpened) {
		t.Errorf("the same card again: %v", err)
	}
	o.has(1, 0)
}

// What cannot be asked for, or what GitHub refuses, leaves nothing, and the same card can be tapped again.
func TestNoIssueIsOpened(t *testing.T) {
	o := newOpener(t)
	o.project("local", "file:///srv/repo")
	for name, c := range map[string]struct {
		edit func(*delivery.NewIssue)
		want error
	}{
		"no id":           {func(n *delivery.NewIssue) { n.ChangeID = "" }, nil},
		"no browser":      {func(n *delivery.NewIssue) { n.Browser = "" }, nil},
		"no card":         {func(n *delivery.NewIssue) { n.Offer = "" }, nil},
		"no title":        {func(n *delivery.NewIssue) { n.Title = " " }, nil},
		"another repo":    {func(n *delivery.NewIssue) { n.Repo = "acme/old" }, delivery.ErrNewRepo},
		"no project":      {func(n *delivery.NewIssue) { n.Project = "x" }, store.ErrNoProject},
		"not at GitHub":   {func(n *delivery.NewIssue) { n.Project, n.Repo = "local", "" }, delivery.ErrNewRepo},
		"an id of before": {func(n *delivery.NewIssue) { n.ChangeID = ulid.MustNew(1, rand.Reader).String() }, store.ErrChangeTime},
	} {
		n := o.card()
		c.edit(&n)
		if _, err := o.desk.Open(ctx, n); err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	n := o.card()
	o.gh.down["acme/web"] = true
	if _, err := o.desk.Open(ctx, n); !errors.Is(err, errDown) || errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("without GitHub: %v", err)
	}
	o.gh.down["acme/web"] = false
	o.gh.next = func(func() int) (int, error) { return 0, &delivery.Hindrance{Why: "no"} }
	for range 2 {
		if _, err := o.desk.Open(ctx, n); err == nil || err.Error() != "no" {
			t.Errorf("GitHub refuses it: %v", err)
		}
	}
	o.has(0, 0)
	n.ChangeID = o.id()
	_, err := o.desk.Open(ctx, n)
	o.ok(err)
	o.has(1, 1)
}

// The answer of GitHub gets lost after it has opened the issue. The same request finds it, also after a restart
// of the Hub, and once GitHub shows it.
func TestALostAnswerOpensNoSecondIssue(t *testing.T) {
	o := newOpener(t)
	n := o.card()
	o.gh.next = func(open func() int) (int, error) { open(); return 0, errLost }
	if _, err := o.desk.Open(ctx, n); !errors.Is(err, delivery.ErrUnsure) || !errors.Is(err, errLost) {
		t.Errorf("%v", err)
	}
	o.has(1, 0)
	hidden := o.gh.opened
	o.gh.opened = nil // GitHub does not show it yet
	if _, err := o.desk.Open(ctx, n); !errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("before GitHub shows it: %v", err)
	}
	second := n
	second.ChangeID = o.id()
	if _, err := o.desk.Open(ctx, second); !errors.Is(err, delivery.ErrOpening) {
		t.Errorf("another page meanwhile: %v", err)
	}
	o.gh.down["acme/web"] = true
	o.clock.Advance(2 * delivery.NewIssueTime)
	if _, err := o.desk.Open(ctx, n); !errors.Is(err, delivery.ErrUnsure) || !errors.Is(err, errDown) {
		t.Errorf("without GitHub nobody knows that it is not there: %v", err)
	}
	if _, err := o.desk.Open(ctx, second); !errors.Is(err, errDown) || errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("another page without GitHub: %v", err)
	}
	o.gh.down["acme/web"], o.gh.opened = false, hidden
	o.desk = &delivery.Desk{Engine: o.engine, GitHub: o.gh} // the Hub was started again
	d, err := o.desk.Open(ctx, n)
	o.ok(err)
	if d.Approval.Issue != 40 || d.Approval.Body != n.Body {
		t.Errorf("%+v", d.Approval)
	}
	o.has(1, 1)
}

// When the issue does not come, the owner can ask anew. If it comes after all, the Hub sees it before it opens another one.
func TestAnIssueThatDoesNotCome(t *testing.T) {
	o := newOpener(t)
	n := o.card()
	lose := func(func() int) (int, error) { return 0, errLost }
	o.gh.next = lose
	_, err := o.desk.Open(ctx, n)
	if !errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("%v", err)
	}
	o.clock.Advance(delivery.NewIssueTime)
	for range 2 {
		if _, err := o.desk.Open(ctx, n); !errors.Is(err, delivery.ErrNobodyKnows) {
			t.Errorf("after the time: %v", err)
		}
	}
	first := n
	n.ChangeID, o.gh.next = o.id(), lose
	if _, err := o.desk.Open(ctx, n); !errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("the second one: %v", err)
	}
	o.has(0, 0)
	o.clock.Advance(delivery.NewIssueTime)
	o.gh.opened = []delivery.OpenIssue{{Number: 40, Title: first.Title, Body: delivery.Mark(first.ChangeID)}}
	n.ChangeID = o.id()
	if _, err := o.desk.Open(ctx, n); !errors.Is(err, delivery.ErrOpened) {
		t.Errorf("the first one has come: %v", err)
	}
	o.has(1, 0)
}

// The issue is there, and the delivery could not start. The same request starts it, but not in another repository.
func TestAnOpenedIssueThatDidNotStart(t *testing.T) {
	o := newOpener(t)
	n := o.card()
	gone, leave := context.WithCancel(ctx)
	o.gh.next = func(open func() int) (int, error) { defer leave(); return open(), nil }
	if _, err := o.desk.Open(gone, n); !errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("%v", err)
	}
	o.has(1, 0)
	d, err := o.desk.Open(ctx, n)
	if err != nil || o.gh.looks != 0 {
		t.Errorf("%v, after %d looks", err, o.gh.looks)
	}
	o.has(1, 1)

	_, err = o.engine.Cancel(ctx, d.ID, "")
	o.ok(err)
	n = o.card()
	o.gh.next = func(open func() int) (int, error) {
		o.project("web", "https://github.com/acme/new.git")
		return open(), nil
	}
	for range 2 {
		if _, err := o.desk.Open(ctx, n); !errors.Is(err, delivery.ErrOnlyOpened) {
			t.Errorf("another repository meanwhile: %v", err)
		}
	}
	o.has(2, 0)
}

// An issue that was opened and not started can start later, from its page or by the label. The agents then get the
// words that the owner approved, without the mark.
func TestAnOpenedIssueStartsLater(t *testing.T) {
	o := newOpener(t)
	for at, body := range []string{"", "Text", "    Text\n", "Text\r\n\r\nMore", "<!-- constellation x -->", delivery.Mark("01JF8Z5Y0Q4M3V7K2N6P9R1T3W") + " is the mark"} {
		n := o.card()
		n.Body = body
		o.gh.next = func(open func() int) (int, error) { open(); return 0, errLost }
		if _, err := o.desk.Open(ctx, n); !errors.Is(err, delivery.ErrUnsure) {
			t.Errorf("%v", err)
		}
		issue := o.gh.opened[at]
		o.gh.all = map[string]delivery.OpenIssue{"acme/web#7": {Number: 7, Title: issue.Title, Body: issue.Body}}
		repo, shown, err := o.desk.Issue(ctx, "web", 7)
		o.ok(err)
		d, err := o.desk.Start(ctx, delivery.Start{Project: "web", Number: 7, Digest: shown.Digest(repo), Browser: "phone", ChangeID: o.id()})
		o.ok(err)
		if shown.Body != body || d.Approval.Body != body {
			t.Errorf("%q: the page shows %q, and the delivery has %q", body, shown.Body, d.Approval.Body)
		}
		_, err = o.engine.Cancel(ctx, d.ID, "")
		o.ok(err)

		byLabel := labelled(8+at, owner, "")
		byLabel.Body = issue.Body
		(&delivery.Intake{Engine: o.engine, Issues: &issues{all: map[string][]delivery.Issue{"acme/web": {byLabel}}}, Label: "go"}).Pass(ctx)
		ids, err := o.db.DeliveriesToMove(ctx)
		o.ok(err)
		if len(ids) != 1 {
			t.Fatalf("%q: the label started %d deliveries", body, len(ids))
		}
		d, err = o.db.Delivery(ctx, ids[0])
		o.ok(err)
		if d.Approval.Body != body {
			t.Errorf("%q: by the label the delivery has %q", body, d.Approval.Body)
		}
		_, err = o.engine.Cancel(ctx, d.ID, "")
		o.ok(err)
	}
}
