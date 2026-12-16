package delivery_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// issues plays the labels at GitHub.
type issues struct {
	all     map[string][]delivery.Issue // by repository
	down    map[string]bool
	refused []string
	looks   int
	looked  func()
}

func (i *issues) Labelled(_ context.Context, repo, label string) ([]delivery.Issue, error) {
	i.looks++
	if i.looked != nil {
		i.looked()
	}
	if label != "go" {
		return nil, fmt.Errorf("asked for the label %s", label)
	}
	if i.down[repo] {
		return nil, errDown
	}
	return i.all[repo], nil
}

func (i *issues) Refuse(_ context.Context, repo string, issue int, label, why string) error {
	if i.down["refuse"] {
		return errDown
	}
	i.refused = append(i.refused, fmt.Sprintf("%s#%d %s: %s", repo, issue, label, why))
	i.all[repo] = slices.DeleteFunc(i.all[repo], func(x delivery.Issue) bool { return x.Number == issue })
	return nil
}

func (w *world) project(name, repo string) {
	w.t.Helper()
	_, _, err := w.db.ApplyProject(ctx, project.ProjectSpec{Project: project.Name(name), Owner: "acme", Repo: repo, Branch: "trunk"}, "test", "test")
	w.ok(err)
}

func (w *world) open() (out []string) {
	w.t.Helper()
	ids, err := w.db.DeliveriesToMove(ctx)
	w.ok(err)
	for _, id := range ids {
		a := w.get(id).Approval
		out = append(out, fmt.Sprintf("%s#%d %s", a.Repo, a.Issue, a.Title))
	}
	return out
}

func labelled(n int, by, changedBy string) delivery.Issue {
	return delivery.Issue{Number: n, Title: "Fix it", Body: "Please.", Key: fmt.Sprintf("github:%d", n), By: by, ChangedBy: changedBy}
}

func TestALabelStartsADelivery(t *testing.T) {
	w := newWorld(t)
	w.project("api", "git@github.com:Acme/API.git")
	w.project("local", "file:///srv/repo")
	gh := &issues{down: map[string]bool{"acme/api": true}, all: map[string][]delivery.Issue{
		"acme/web": {labelled(1, "ANN", ""), labelled(2, "bob", ""), labelled(3, owner+"[bot]", ""), labelled(4, owner, "bob"), labelled(5, "", "")},
		"acme/api": {labelled(6, owner, "")}}}
	gh.all["acme/web"][0].By = strings.ToUpper(owner)
	in := &delivery.Intake{Engine: w.engine, Issues: gh, Label: "go"}
	in.Pass(ctx)
	in.Pass(ctx)
	if got := w.open(); !slices.Equal(got, []string{"acme/web#1 Fix it"}) {
		t.Errorf("deliveries %q, want only the one of the owner", got)
	}
	if len(gh.refused) != 1 || !strings.HasPrefix(gh.refused[0], "acme/web#4 go: ") || !strings.Contains(gh.refused[0], "bob changed this issue") {
		t.Errorf("refused %q", gh.refused)
	}
	gh.down = nil
	in.Pass(ctx)
	if got := w.open(); !slices.Equal(got, []string{"acme/web#1 Fix it", "acme/api#6 Fix it"}) {
		t.Errorf("deliveries %q after GitHub is back", got)
	}

	// A new intake, as after a restart, starts nothing again, also when the issue has
	// changed and its delivery has ended.
	first, err := w.db.DeliveriesToMove(ctx)
	w.ok(err)
	_, err = w.engine.Cancel(ctx, first[0], "")
	w.ok(err)
	gh.all["acme/web"][0].ChangedBy = "bob"
	in = &delivery.Intake{Engine: w.engine, Issues: gh, Label: "go"}
	in.Pass(ctx)
	if got := w.open(); !slices.Equal(got, []string{"acme/api#6 Fix it"}) || len(gh.refused) != 1 {
		t.Errorf("deliveries %q, refused %q", got, gh.refused)
	}
	// The owner sets the label again.
	gh.all["acme/web"][0] = delivery.Issue{Number: 1, Title: "Fix it well", Key: "github:new", By: owner, Level: "L2"}
	in.Pass(ctx)
	if got := w.open(); !slices.Equal(got, []string{"acme/api#6 Fix it", "acme/web#1 Fix it well"}) {
		t.Errorf("deliveries %q after a new label", got)
	}
	ids, err := w.db.DeliveriesToMove(ctx)
	w.ok(err)
	level := ""
	for _, id := range ids {
		if d := w.get(id); d.Approval.Title == "Fix it well" {
			level = d.Level
		}
	}
	if level != "L2" {
		t.Errorf("the level of the issue is %q at its delivery", level)
	}
}

// A project that cannot be read starts nothing, stops no other one, and still has its repository:
// a label there says not which of two projects it is for.
func TestLabelsBesideAnUnreadableProject(t *testing.T) {
	w := newWorld(t)
	w.project("same", "git@github.com:Acme/Web.git")
	w.project("api", "https://github.com/acme/api.git")
	w.broken("same", fromNewerHub)
	gh := &issues{all: map[string][]delivery.Issue{"acme/web": {labelled(1, owner, "")}, "acme/api": {labelled(2, owner, "")}}}
	(&delivery.Intake{Engine: w.engine, Issues: gh, Label: "go"}).Pass(ctx)
	if got := w.open(); !slices.Equal(got, []string{"acme/api#2 Fix it"}) {
		t.Errorf("deliveries %q", got)
	}
}

// A refusal that fails is tried again, and nothing starts meanwhile.
func TestARefusalThatFails(t *testing.T) {
	w := newWorld(t)
	gh := &issues{down: map[string]bool{"refuse": true}, all: map[string][]delivery.Issue{"acme/web": {labelled(4, owner, "bob"), labelled(5, owner, "")}}}
	in := &delivery.Intake{Engine: w.engine, Issues: gh, Label: "go"}
	in.Pass(ctx)
	gh.down = nil
	in.Pass(ctx)
	if got := w.open(); !slices.Equal(got, []string{"acme/web#5 Fix it"}) || len(gh.refused) != 1 {
		t.Errorf("deliveries %q, refused %q", got, gh.refused)
	}
}

// With two projects for one repository, nobody can say which one an issue belongs to.
func TestTwoProjectsOfOneRepository(t *testing.T) {
	w := newWorld(t)
	w.project("web2", "https://github.com/ACME/web")
	gh := &issues{all: map[string][]delivery.Issue{"acme/web": {labelled(1, owner, "")}}}
	(&delivery.Intake{Engine: w.engine, Issues: gh, Label: "go"}).Pass(ctx)
	if got := w.open(); len(got) != 0 || gh.looks != 0 {
		t.Errorf("deliveries %q", got)
	}
}

func TestTheIntakeLooksAgain(t *testing.T) {
	w := newWorld(t)
	run, stop := context.WithCancel(ctx)
	defer stop()
	looks := make(chan bool)
	gh := &issues{looked: func() { looks <- true }}
	ended := make(chan error, 1)
	go func() { ended <- (&delivery.Intake{Engine: w.engine, Issues: gh, Label: "go"}).Run(run) }()
	<-looks
	for again := true; again; { // the intake may not wait for the clock yet
		w.clock.Advance(time.Minute)
		select {
		case <-looks:
			again = false
		default:
		}
	}
	stop()
	for {
		select {
		case <-looks:
			continue
		case err := <-ended:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
			return
		}
	}
}

// The owner may take the ready label away. When somebody else does, the owner hears of it.
func TestWhoTakesTheLabelAway(t *testing.T) {
	for by, want := range map[string]string{"": "", strings.ToUpper(owner): "", "github-actions[bot]": "github-actions[bot] took", "bob": "bob took", owner + "[bot]": owner + "[bot] took"} {
		w := newWorld(t)
		id := w.admit()
		w.run(id, ready)
		w.gh.pulls[0].Ready, w.gh.pulls[0].HiddenBy = false, by
		w.clock.Advance(time.Minute)
		w.pass()
		d := w.get(id)
		if want == "" {
			if d.State != ready || w.gh.pulls[0].Ready {
				t.Errorf("taken away by %q: %s, %s", by, d.State, d.Reason)
			}
			continue
		}
		if d.State != needsOwner || !strings.HasPrefix(d.Reason, want) {
			t.Errorf("taken away by %q: %s, %s", by, d.State, d.Reason)
		}
		_, err := w.engine.Retry(ctx, id, "", "")
		w.ok(err)
		if w.run(id, ready); !w.gh.pulls[0].Ready {
			t.Error("the label does not come back")
		}
		w.wantKinds(code, review)
	}
}
