package delivery_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// shelf plays the open issues at GitHub.
type shelf struct {
	mu    sync.Mutex
	all   map[string]delivery.OpenIssue // by owner/name#number
	down  map[string]bool
	reads int
	read  func() // during a read
}

func (s *shelf) set(name string, i delivery.OpenIssue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all[name] = i
}

func (s *shelf) OpenIssues(_ context.Context, repo string) (issues []delivery.OpenIssue, more bool, err error) {
	if s.down[repo] {
		return nil, false, errDown
	}
	for name, i := range s.all {
		if strings.HasPrefix(name, repo+"#") {
			issues = append(issues, i)
		}
	}
	return issues, repo == "acme/api", nil
}

func (s *shelf) OpenIssue(_ context.Context, repo string, number int) (delivery.OpenIssue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.read != nil {
		s.read()
	}
	if s.down[repo] {
		return delivery.OpenIssue{}, errDown
	}
	if i, ok := s.all[fmt.Sprintf("%s#%d", repo, number)]; ok {
		return i, nil
	}
	return delivery.OpenIssue{}, delivery.ErrNoIssue
}

func TestTheIssuesOfAllProjects(t *testing.T) {
	w := newWorld(t)
	w.project("api", "git@github.com:Acme/API.git")
	w.project("local", "file:///srv/repo")
	gh := &shelf{down: map[string]bool{"acme/web": true}, all: map[string]delivery.OpenIssue{"acme/api#6": {Number: 6, Title: "Six"}}}
	all, err := (&delivery.Desk{Engine: w.engine, GitHub: gh}).Issues(ctx)
	w.ok(err)
	if len(all) != 2 || all[0].Project != "api" || all[0].Repo != "acme/api" || !all[0].More || len(all[0].Issues) != 1 || all[1].Project != "web" || !errors.Is(all[1].Err, errDown) {
		t.Errorf("%+v", all)
	}
}

// A start is an approval by the owner, of the text that was on the screen, and happens once.
func TestTheOwnerStartsAnIssue(t *testing.T) {
	w := newWorld(t)
	w.project("local", "file:///srv/repo")
	read := delivery.OpenIssue{Number: 7, Title: "Fix it", Body: "Please.", Level: "L2"}
	gh := &shelf{down: map[string]bool{}, all: map[string]delivery.OpenIssue{"acme/web#7": read}}
	desk := &delivery.Desk{Engine: w.engine, GitHub: gh}
	newID := func() string { return ulid.MustNew(ulid.Timestamp(w.clock.Now()), rand.Reader).String() }
	ask := func(edit func(*delivery.Start)) (store.Delivery, error) {
		s := delivery.Start{Project: "web", Number: 7, Digest: read.Digest(), Browser: "phone", ChangeID: newID()}
		edit(&s)
		return desk.Start(ctx, s)
	}
	for name, c := range map[string]struct {
		edit func(*delivery.Start)
		want error
	}{
		"no id":           {func(s *delivery.Start) { s.ChangeID = "" }, nil},
		"no browser":      {func(s *delivery.Start) { s.Browser = "" }, nil},
		"another text":    {func(s *delivery.Start) { s.Digest = delivery.OpenIssue{Title: "Fix it", Body: "Please"}.Digest() }, delivery.ErrIssueChanged},
		"no digest":       {func(s *delivery.Start) { s.Digest = "" }, delivery.ErrIssueChanged},
		"a closed issue":  {func(s *delivery.Start) { s.Number = 8 }, delivery.ErrNoIssue},
		"no project":      {func(s *delivery.Start) { s.Project = "x" }, store.ErrNoProject},
		"not at GitHub":   {func(s *delivery.Start) { s.Project = "local" }, delivery.ErrNoIssue},
		"an id of before": {func(s *delivery.Start) { s.ChangeID = ulid.MustNew(1, rand.Reader).String() }, store.ErrChangeTime},
	} {
		if _, err := ask(c.edit); err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	gh.down["acme/web"] = true
	if _, err := ask(func(*delivery.Start) {}); !errors.Is(err, errDown) || errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("without GitHub: %v", err)
	}
	gh.down["acme/web"] = false
	if got := w.open(); len(got) != 0 {
		t.Fatalf("deliveries %q after refused starts", got)
	}

	id := newID()
	same := func(s *delivery.Start) { s.ChangeID = id }
	d, err := ask(same)
	w.ok(err)
	if a := d.Approval; a.By != owner || a.Title != "Fix it" || a.Body != "Please." || a.Repo != "acme/web" || a.Issue != 7 || d.Level != "L2" {
		t.Errorf("%+v", d)
	}
	db, err := sql.Open("sqlite", w.path)
	w.ok(err)
	defer db.Close() //nolint:errcheck // it was only read
	var browser string
	w.ok(db.QueryRow("SELECT browser FROM delivery_approvals WHERE delivery_id = ?", d.ID).Scan(&browser))
	if browser != "phone" {
		t.Errorf("approved in %q", browser)
	}
	// Another start finds the open delivery.
	other, err := ask(func(*delivery.Start) {})
	if err != nil || other.ID != d.ID {
		t.Errorf("a second start: %s, %v", other.ID, err)
	}
	// The same request again starts nothing, also when the delivery has ended, the issue has
	// another text and GitHub is gone.
	_, err = w.engine.Cancel(ctx, d.ID, "")
	w.ok(err)
	gh.down["acme/web"], gh.reads = true, 0
	if again, err := ask(same); err != nil || again.ID != d.ID || gh.reads != 0 {
		t.Errorf("the same start again: %s, %v, %d reads", again.ID, err, gh.reads)
	}
	if _, err := ask(func(s *delivery.Start) { s.ChangeID, s.Number = id, 9 }); !errors.Is(err, store.ErrOtherChange) {
		t.Errorf("another issue with the same id: %v", err)
	}
	gone, leave := context.WithCancel(ctx)
	leave()
	if _, err := desk.Start(gone, delivery.Start{Project: "web", Number: 7, Digest: read.Digest(), Browser: "phone", ChangeID: id}); !errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("a lookup that fails: %v", err)
	}
	// The same request comes again while the first one is at GitHub, and the issue changes then.
	// The second one hears that it has started.
	gh.down["acme/web"] = false
	w.clock.Advance(time.Minute)
	twice := delivery.Start{Project: "web", Number: 7, Digest: read.Digest(), Browser: "phone", ChangeID: newID()}
	second := make(chan error, 1)
	gh.read = func() {
		gh.read = nil
		go func() {
			_, err := desk.Start(ctx, twice)
			second <- err
		}()
	}
	one, err := desk.Start(ctx, twice)
	w.ok(err)
	gh.set("acme/web#7", delivery.OpenIssue{Number: 7, Title: "Another"})
	w.ok(<-second)
	gh.set("acme/web#7", read)
	_, err = w.engine.Cancel(ctx, one.ID, "")
	w.ok(err)

	// A new one starts it again.
	w.clock.Advance(time.Minute)
	if next, err := ask(func(*delivery.Start) {}); err != nil || next.ID == d.ID {
		t.Errorf("a new start after the end: %s, %v", next.ID, err)
	}
}
