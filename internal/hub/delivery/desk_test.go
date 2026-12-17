package delivery_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// shelf plays the open issues at GitHub.
type shelf struct {
	all   map[string]delivery.OpenIssue // by owner/name#number
	down  map[string]bool
	slow  map[string]bool // never answers
	reads int
	read  func() // during a read

	// What was opened, with the number and the whole text, and what becomes of the next request for one.
	opened []delivery.OpenIssue
	next   func(open func() int) (int, error)
	looks  int
	// How often an issue was changed, and what becomes of the next change.
	edits int
	edit  func(edit func()) error
}

func (s *shelf) NewIssue(_ context.Context, repo, title, body string, asked func() error) (int, error) {
	if s.down[repo] {
		return 0, errDown
	}
	if err := asked(); err != nil {
		return 0, err
	}
	open := func() int {
		s.opened = append(s.opened, delivery.OpenIssue{Number: 40 + len(s.opened), Title: title, Body: body})
		return s.opened[len(s.opened)-1].Number
	}
	if next := s.next; next != nil {
		s.next = nil
		return next(open)
	}
	return open(), nil
}

func (s *shelf) EditIssue(_ context.Context, repo string, number int, title, body string) error {
	s.edits++
	edit := func() {
		name := fmt.Sprintf("%s#%d", repo, number)
		i := s.all[name]
		i.Title, i.Body = title, body
		s.all[name] = i
	}
	if next := s.edit; next != nil {
		s.edit = nil
		return next(edit)
	}
	edit()
	return nil
}

func (s *shelf) MarkedIssue(_ context.Context, repo, mark string) (int, error) {
	s.looks++
	if s.down[repo] {
		return 0, errDown
	}
	for _, i := range s.opened {
		if strings.HasSuffix(i.Body, mark) {
			return i.Number, nil
		}
	}
	return 0, nil
}

func (s *shelf) OpenIssues(ctx context.Context, repo string) (issues []delivery.OpenIssue, more bool, err error) {
	if s.slow[repo] {
		<-ctx.Done()
		return nil, false, ctx.Err()
	}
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

// What a broken project has stored, in SQL.
const (
	fromNewerHub = "json_set(spec, '$.future', 1)"
	noSpec       = "'x'"
)

// broken makes a project unreadable.
func (w *world) broken(project, spec string) {
	w.t.Helper()
	db, err := sql.Open("sqlite", w.path)
	w.ok(err)
	_, err = db.ExecContext(ctx, "DROP TRIGGER IF EXISTS project_versions_no_update; UPDATE project_versions SET spec = "+spec+" WHERE project_id = ?", project)
	w.ok(errors.Join(err, db.Close()))
	if _, err := w.db.Project(ctx, project, 0); err == nil {
		w.t.Fatal("the project can be read")
	}
}

// Whatever is wrong with one project, the others are there, each in its place.
func TestTheIssuesBesideABadProject(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		for _, name := range []string{"a", "b", "c", "z"} {
			w.project(name, "https://github.com/acme/"+name+".git")
		}
		w.broken("b", fromNewerHub)
		gh := &shelf{down: map[string]bool{"acme/a": true}, slow: map[string]bool{"acme/c": true}, all: map[string]delivery.OpenIssue{"acme/web#7": {Number: 7}, "acme/z#8": {Number: 8}}}
		desk := &delivery.Desk{Engine: w.engine, GitHub: gh}
		began := time.Now()
		all, err := desk.Issues(ctx)
		w.ok(err)
		if took := time.Since(began); took > 9*time.Second { // the page waits 10 s
			t.Errorf("the answer took %s", took)
		}
		var got []string
		for _, p := range all {
			got = append(got, fmt.Sprintf("%s %s %d %t", p.Project, p.Repo, len(p.Issues), p.Err != nil))
		}
		if want := []string{"a acme/a 0 true", "b  0 true", "c acme/c 0 true", "web acme/web 1 false", "z acme/z 1 false"}; !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
		if !errors.Is(all[0].Err, errDown) || !errors.Is(all[2].Err, context.DeadlineExceeded) {
			t.Errorf("%v, %v", all[0].Err, all[2].Err)
		}
		// Nor does it stop a start, or the order.
		var started []string
		for _, s := range []delivery.Start{{Project: "web", Number: 7}, {Project: "z", Number: 8}} {
			repo, issue, err := desk.Issue(ctx, s.Project, s.Number)
			w.ok(err)
			s.Digest, s.Browser, s.ChangeID = issue.Digest(repo), "phone", ulid.MustNew(ulid.Timestamp(w.clock.Now()), rand.Reader).String()
			d, err := desk.Start(ctx, s)
			w.ok(err)
			started = append(started, d.ID)
		}
		_, err = w.engine.First(ctx, started[1], "")
		w.ok(err)
		home, err := w.db.Home(ctx, 0)
		w.ok(err)
		if len(home.Deliveries) != 2 || string(home.Deliveries[0].ID) != started[1] || string(home.Deliveries[1].ID) != started[0] {
			t.Errorf("%+v", home.Deliveries)
		}
	})
}

// The project gets another repository while the page is open, or while the Hub asks GitHub, and
// that one has an issue with the same number and words.
func TestAStartStaysInItsRepository(t *testing.T) {
	w := newWorld(t)
	gh := &shelf{all: map[string]delivery.OpenIssue{"acme/web#7": {Number: 7, Title: "Fix it"}, "acme/new#7": {Number: 7, Title: "Fix it"}, "acme/newer#7": {Number: 7, Title: "Fix it"}}}
	desk := &delivery.Desk{Engine: w.engine, GitHub: gh}
	ask := func(digest string) error {
		_, err := desk.Start(ctx, delivery.Start{Project: "web", Number: 7, Digest: digest, Browser: "phone", ChangeID: ulid.MustNew(ulid.Timestamp(w.clock.Now()), rand.Reader).String()})
		return err
	}
	read := func() string {
		repo, issue, err := desk.Issue(ctx, "web", 7)
		w.ok(err)
		return issue.Digest(repo)
	}
	old := read()
	// A page from before an update of the Hub sends a digest without the repository. No words make
	// one of these from it.
	if (delivery.OpenIssue{Title: "Fix it", Body: "Please."}).Digest("acme/new") == fmt.Sprintf("%x", sha256.Sum256([]byte("acme/new\nFix it\nPlease."))) {
		t.Error("a digest of before can be one of now")
	}
	w.project("web", "https://github.com/acme/new.git")
	if err := ask(old); !errors.Is(err, delivery.ErrIssueChanged) {
		t.Errorf("the issue of the old repository: %v", err)
	}
	now := read()
	gh.read = func() { w.project("web", "https://github.com/acme/newer.git") }
	if err := ask(now); !errors.Is(err, delivery.ErrIssueChanged) {
		t.Errorf("another repository during the start: %v", err)
	}
	if got := w.open(); len(got) != 0 {
		t.Errorf("started %q", got)
	}
	// Another spelling of the same repository is no other one.
	gh.read = nil
	now = read()
	w.project("web", "git@github.com:Acme/Newer.git")
	w.ok(ask(now))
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
		s := delivery.Start{Project: "web", Number: 7, Digest: read.Digest("acme/web"), Browser: "phone", ChangeID: newID()}
		edit(&s)
		return desk.Start(ctx, s)
	}
	for name, c := range map[string]struct {
		edit func(*delivery.Start)
		want error
	}{
		"no id":      {func(s *delivery.Start) { s.ChangeID = "" }, nil},
		"no browser": {func(s *delivery.Start) { s.Browser = "" }, nil},
		"another text": {func(s *delivery.Start) {
			s.Digest = delivery.OpenIssue{Title: "Fix it", Body: "Please"}.Digest("acme/web")
		}, delivery.ErrIssueChanged},
		"another repo":    {func(s *delivery.Start) { s.Digest = read.Digest("acme/old") }, delivery.ErrIssueChanged},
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
	if _, err := desk.Start(gone, delivery.Start{Project: "web", Number: 7, Digest: read.Digest("acme/web"), Browser: "phone", ChangeID: id}); !errors.Is(err, delivery.ErrUnsure) {
		t.Errorf("a lookup that fails: %v", err)
	}
	// The same request starts it while this one is at GitHub, and then the issue changes. This one
	// must not say that nothing has started. Each desk has a lock of its own.
	gh.down["acme/web"] = false
	w.clock.Advance(time.Minute)
	twice := delivery.Start{Project: "web", Number: 7, Digest: read.Digest("acme/web"), Browser: "phone", ChangeID: newID()}
	var one store.Delivery
	gh.read = func() {
		gh.read = nil
		one, err = (&delivery.Desk{Engine: w.engine, GitHub: gh}).Start(ctx, twice)
		w.ok(err)
		gh.all["acme/web#7"] = delivery.OpenIssue{Number: 7, Title: "Another"}
	}
	if late, err := desk.Start(ctx, twice); err != nil || late.ID != one.ID {
		t.Errorf("the same start, whose issue has changed since: %s, %v", late.ID, err)
	}
	gh.all["acme/web#7"] = read
	_, err = w.engine.Cancel(ctx, one.ID, "")
	w.ok(err)

	// A new one starts it again.
	w.clock.Advance(time.Minute)
	if next, err := ask(func(*delivery.Start) {}); err != nil || next.ID == d.ID {
		t.Errorf("a new start after the end: %s, %v", next.ID, err)
	}
}
