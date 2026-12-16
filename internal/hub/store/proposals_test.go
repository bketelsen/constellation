package store_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

// start is the time of the clock in open.
var start = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// asks saves a spec that must wait, and returns the proposal.
func asks(t *testing.T, s *store.Store, spec project.ProjectSpec, author string) api.ProjectProposal {
	t.Helper()
	v, created, err := s.ApplyProject(ctx, spec, author, "because")
	waits, ok := errors.AsType[*store.WaitsError](err)
	if !ok || created || v.Version != 0 {
		t.Fatalf("version %d, created %t, %v", v.Version, created, err)
	}
	return waits.Proposal
}

func withHosts(hosts ...project.Host) project.ProjectSpec {
	spec := taskSpec.Project
	spec.Sandbox = &project.Sandbox{Hosts: hosts}
	return spec
}

func waitingIDs(t *testing.T, s *store.Store) (ids []events.Ulid) {
	t.Helper()
	all, err := s.WaitingProposals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		ids = append(ids, p.ID)
	}
	return ids
}

func current(t *testing.T, s *store.Store) api.ProjectVersion {
	t.Helper()
	v, err := s.Project(ctx, "web", 0)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func decide(s *store.Store, p api.ProjectProposal, approve bool) error {
	return s.DecideProposal(ctx, string(p.ID), approve, store.Machine, "")
}

// A change that weakens a project changes nothing until it is approved, and then is the version
// that its client asked for.
func TestAWeakeningWaits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s := open(t, path)
	task, err := create(s)
	if err != nil {
		t.Fatal(err)
	}
	before := current(t, s)
	p := asks(t, s, withHosts("evil.example"), "agent")
	if p.BaseVersion != 1 || p.Author != "agent" || p.Reason != "because" || len(p.Weakens) != 1 || p.Weakens[0].Field != "sandbox.hosts" {
		t.Errorf("the proposal is %+v", p)
	}
	if got := current(t, s); !reflect.DeepEqual(got, before) {
		t.Errorf("the project is now %+v", got)
	}
	entries, err := s.EventsAfter(ctx, 0, []string{store.ProjectStream("web")}, 10)
	if err != nil || len(entries) != 2 {
		t.Fatalf("%d events, %v", len(entries), err)
	}
	var said events.ProjectProposed
	if err := wire.Events.Decode(entries[1].Event.Data, &said); err != nil || said.ProposalID != p.ID || said.Kind != events.ProjectProposedKindWeaken || !strings.Contains(said.Diff, "evil.example") {
		t.Errorf("the event is %+v, %v", said, err)
	}

	// A script that asks for the same again gets the same one.
	if again := asks(t, s, withHosts("evil.example"), "agent"); again.ID != p.ID {
		t.Errorf("the same change is asked for twice: %s and %s", p.ID, again.ID)
	}
	if err := decide(s, p, true); err != nil {
		t.Fatal(err)
	}
	got := current(t, s)
	if got.Version != 2 || got.Author != "agent" || got.Reason != "because" || got.Spec.Sandbox == nil || got.Spec.Sandbox.Hosts[0] != "evil.example" {
		t.Errorf("the project is now %+v", got)
	}
	if follows, err := s.Task(ctx, task.ID); err != nil || follows.Spec.ProjectVersion != 2 {
		t.Errorf("the queued task has version %d, %v", follows.Spec.ProjectVersion, err)
	}
	page, err := s.Proposal(ctx, string(p.ID))
	if err != nil || page.State != api.ProjectProposalPageStateApproved || *page.DecidedBy != "the Hub's machine" || *page.Version != 2 {
		t.Errorf("the decided one is %+v, %v", page, err)
	}
	if err := decide(s, p, false); !errors.Is(err, store.ErrDecided) {
		t.Errorf("a second decision: %v", err)
	}
	if ids := waitingIDs(t, s); ids != nil {
		t.Errorf("%v still wait", ids)
	}

	// The way back is open without anybody.
	if _, created, err := s.ApplyProject(ctx, withHosts(), "agent", ""); err != nil || !created {
		t.Errorf("a stronger project: %t, %v", created, err)
	}

	// The database itself keeps what was shown and what was decided.
	waits := asks(t, s, withHosts("a.example"), "agent")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	for change, want := range map[string]string{
		"UPDATE project_proposals SET spec = '{}' WHERE id = '" + string(waits.ID) + "'":      "never changes",
		"UPDATE project_proposals SET base_version = 9 WHERE id = '" + string(waits.ID) + "'": "never changes",
		"UPDATE project_proposals SET outcome = 'rejected' WHERE id = '" + string(p.ID) + "'": "decided once",
		"DELETE FROM project_proposals": "is kept",
	} {
		if _, err := db.ExecContext(ctx, change); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", change, err)
		}
	}
}

// An approval is for the change as it was shown, against the version that it was shown against.
func TestAnApprovalIsForWhatWasShown(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	if _, _, err := s.ApplyProject(ctx, taskSpec.Project, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	first := asks(t, s, withHosts("a.example"), "agent")
	replaced := asks(t, s, withHosts("a.example", "b.example"), "agent")
	other := asks(t, s, withHosts("c.example"), "phone")
	if ids := waitingIDs(t, s); len(ids) != 2 {
		t.Fatalf("%v wait, want one of each client", ids)
	}
	if err := decide(s, first, true); !errors.Is(err, store.ErrNoProposal) {
		t.Errorf("one that its client has replaced: %v", err)
	}
	if err := decide(s, replaced, true); err != nil {
		t.Fatal(err)
	}
	// The other one was shown against version 1. On version 2 it would take a host away that
	// nobody has seen there.
	for _, approve := range []bool{true, false} {
		if err := decide(s, other, approve); !errors.Is(err, store.ErrOutdated) {
			t.Errorf("one for an older version, approve %t: %v", approve, err)
		}
	}
	if page, err := s.Proposal(ctx, string(other.ID)); err != nil || page.State != api.ProjectProposalPageStateOutdated {
		t.Errorf("its page is %+v, %v", page, err)
	}
	if got := current(t, s); got.Version != 2 || len(got.Spec.Sandbox.Hosts) != 2 {
		t.Errorf("the project is %+v", got)
	}

	// A harmless version makes it outdated as well, and so does the spec as it is take it back.
	again := asks(t, s, withHosts("a.example", "b.example", "c.example"), "phone")
	limited := withHosts("a.example", "b.example")
	limited.Limits = &project.Limits{Slots: new(2)}
	if _, created, err := s.ApplyProject(ctx, limited, "laptop", ""); err != nil || !created {
		t.Fatal(created, err)
	}
	if err := decide(s, again, true); !errors.Is(err, store.ErrOutdated) {
		t.Errorf("after a harmless version: %v", err)
	}
	// Also when its own client saved that version.
	own := asks(t, s, withHosts("a.example", "b.example", "c.example"), "phone")
	limited.Limits = &project.Limits{Slots: new(3)}
	if _, created, err := s.ApplyProject(ctx, limited, "phone", ""); err != nil || !created {
		t.Fatal(created, err)
	}
	if err := decide(s, own, true); !errors.Is(err, store.ErrOutdated) || waitingIDs(t, s) != nil {
		t.Errorf("after a harmless version of the same client: %v, %v wait", err, waitingIDs(t, s))
	}
	mine := asks(t, s, withHosts("d.example"), "phone")
	if _, created, err := s.ApplyProject(ctx, limited, "phone", ""); err != nil || created {
		t.Fatal(created, err)
	}
	if err := decide(s, mine, true); !errors.Is(err, store.ErrNoProposal) {
		t.Errorf("one that was taken back: %v", err)
	}
}

// The first version of a project waits too, when it asks for more than names and a repository.
// Of two that make the same project, only one can win.
func TestANewProjectWaits(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	onHost := taskSpec.Project
	onHost.Runner = &project.Runner{Isolation: project.RunnerIsolationHost}
	p := asks(t, s, onHost, "agent")
	theirs := onHost
	theirs.Owner = "other"
	q := asks(t, s, theirs, "phone")
	if _, err := s.Project(ctx, "web", 0); !errors.Is(err, store.ErrNoProject) {
		t.Errorf("the project is there: %v", err)
	}
	page, err := s.Proposal(ctx, string(p.ID))
	if err != nil || p.BaseVersion != 0 || page.State != api.ProjectProposalPageStateOpen || !strings.HasPrefix(page.Diff, "--- /dev/null\n") || !strings.Contains(page.Diff, "+  isolation: host\n") {
		t.Errorf("%+v, %v", page, err)
	}
	if err := decide(s, p, true); err != nil {
		t.Fatal(err)
	}
	if err := decide(s, q, true); !errors.Is(err, store.ErrOutdated) {
		t.Errorf("another owner takes it: %v", err)
	}
	if got := current(t, s); got.Version != 1 || got.Spec.Owner != "acme" || got.Spec.Runner.Isolation != project.RunnerIsolationHost {
		t.Errorf("the project is %+v", got)
	}
}

// The gates and the rules of a project are for its repository, so a second project for the same one
// is no way around them, however its address is written.
func TestASecondProjectOfARepositoryWaits(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	spec := project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git", Gates: []project.Gate{{Name: new("test"), Run: new("make test")}}}
	if _, created, err := s.ApplyProject(ctx, spec, "laptop", ""); err != nil || !created {
		t.Fatal(created, err)
	}
	second := project.ProjectSpec{Project: "loose", Owner: "acme", Repo: "git@github.com:Acme/Web", Branch: "next"}
	p := asks(t, s, second, "agent")
	if len(p.Weakens) != 1 || p.Weakens[0].Field != "repo" || !strings.HasSuffix(p.Weakens[0].Why, ": web") {
		t.Errorf("it weakens %+v", p.Weakens)
	}
	second.Project, second.Repo = "docs", "https://github.com/acme/docs"
	if _, created, err := s.ApplyProject(ctx, second, "agent", ""); err != nil || !created {
		t.Errorf("another repository: %t, %v", created, err)
	}
	// The reason stays also when the first project has gone to another repository.
	spec.Repo = "https://github.com/acme/new.git"
	if err := decide(s, asks(t, s, spec, "laptop"), true); err != nil {
		t.Fatal(err)
	}
	if page, err := s.Proposal(ctx, string(p.ID)); err != nil || len(page.Proposal.Weakens) != 1 || page.Proposal.Weakens[0].Field != "repo" {
		t.Errorf("%+v, %v", page.Proposal.Weakens, err)
	}
	if err := decide(s, p, true); err != nil {
		t.Error(err)
	}
	// Once it is there, what does not weaken it needs nobody.
	loose := project.ProjectSpec{Project: "loose", Owner: "acme", Repo: "git@github.com:Acme/Web", Branch: "next", Limits: &project.Limits{Slots: new(1)}}
	if _, created, err := s.ApplyProject(ctx, loose, "agent", ""); err != nil || !created {
		t.Errorf("a later change: %t, %v", created, err)
	}
}

// A merge rule stays when its project goes. Who comes next has to pass the owner, who sees the rule.
func TestAProjectComesToAMergeRule(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	rule := func(upTo string) {
		t.Helper()
		if err := s.SetMergeRule(ctx, store.MergeRule{Repo: "acme/web", Base: "main", UpTo: upTo, Browser: "phone"}, store.Change{}); err != nil {
			t.Fatal(err)
		}
	}
	applies := func(spec project.ProjectSpec) {
		t.Helper()
		if _, created, err := s.ApplyProject(ctx, spec, "agent", ""); err != nil || !created {
			t.Errorf("%s at %s %s: %t, %v", spec.Project, spec.Repo, spec.Branch, created, err)
		}
	}
	why := func(p api.ProjectProposal) (fields string) {
		for _, w := range p.Weakens {
			fields += w.Field + " "
			if strings.Contains(w.Why, "a merge rule holds there: the Hub merges into main up to L3") {
				fields += "with the rule "
			}
		}
		return fields
	}
	web := project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}
	applies(web)
	rule("L3")
	web.Repo = "https://github.com/acme/new.git"
	away := asks(t, s, web, "laptop")
	if err := decide(s, away, true); err != nil || why(away) != "repo " {
		t.Fatalf("%q, %v", why(away), err)
	}
	if r, err := s.MergeRule(ctx, "acme/new", "main"); err != nil || r != nil {
		t.Errorf("the rule has gone along: %v, %v", r, err)
	}

	loose := project.ProjectSpec{Project: "loose", Owner: "acme", Repo: "git@github.com:Acme/Web"}
	if got := why(asks(t, s, loose, "agent")); got != "branch with the rule " {
		t.Errorf("a new project: %q", got)
	}
	loose.Branch = "next" // where no rule is
	applies(loose)
	loose.Branch = "main"
	if got := why(asks(t, s, loose, "agent")); got != "branch branch with the rule " {
		t.Errorf("another branch: %q", got)
	}
	web.Repo = "https://github.com/acme/web.git"
	if got := why(asks(t, s, web, "laptop")); got != "repo branch with the rule " {
		t.Errorf("back again: %q", got)
	}
	rule("")
	if got := why(asks(t, s, web, "laptop")); got != "repo " {
		t.Errorf("without the rule: %q", got)
	}
}

// All of a large change is there to read, while its event is cut.
func TestNothingIsCutFromWhatIsShown(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	if _, _, err := s.ApplyProject(ctx, taskSpec.Project, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	spec := withHosts("z.example")
	for range 40 {
		spec.Gates = append(spec.Gates, project.Gate{Name: new("g"), Run: new(strings.Repeat("x", 1000))})
	}
	spec.Tools = &project.Tools{Mcp: []string{"last\u202e\r+mcp"}}
	p := asks(t, s, spec, "agent")
	page, err := s.Proposal(ctx, string(p.ID))
	if err != nil || len(page.Diff) <= store.MaxDiffBytes || !strings.HasSuffix(page.Diff, "+tools:\n+  mcp:\n+    - \"last\\u202e\\r+mcp\"\n") {
		t.Errorf("%d bytes, %v, the end is %q", len(page.Diff), err, page.Diff[max(0, len(page.Diff)-80):])
	}
}

// Two names that look the same are not shown the same.
func TestWhatLooksTheSameIsShown(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	if _, _, err := s.ApplyProject(ctx, taskSpec.Project, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	spec := taskSpec.Project
	spec.Branch = "m\u0430\u200din" // a Cyrillic letter, and one without a width
	spec.Tools = &project.Tools{Mcp: []string{"\u0430", `\u0430`}}
	page, err := s.Proposal(ctx, string(asks(t, s, spec, "agent").ID))
	if err != nil || !strings.Contains(page.Diff, "\n+branch: \"m\\u0430\\u200din\"\n") || !strings.Contains(page.Diff, "\n+    - \"\\u0430\"\n+    - \\u0430\n") {
		t.Errorf("%v, %s", err, page.Diff)
	}
	if why := page.Proposal.Weakens[1].Why; !strings.HasSuffix(why, ` "\u0430", "\\u0430"`) {
		t.Error(why)
	}
	if err := decide(s, page.Proposal, true); err != nil || current(t, s).Spec.Branch != spec.Branch {
		t.Errorf("%v, the branch is %q", err, current(t, s).Spec.Branch)
	}
}

// The repository does not change under an open delivery, also when the approval comes later.
func TestAnApprovalKeepsTheRepository(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	spec := project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}
	if _, _, err := s.ApplyProject(ctx, spec, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	spec.Repo = "https://github.com/acme/other.git"
	p := asks(t, s, spec, "agent")
	if _, _, err := s.Admit(ctx, store.Approval{Key: "1", By: "me", Project: "web", Repo: "acme/web", Issue: 7, Title: "a", Body: "b"}, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := decide(s, p, true); !errors.Is(err, store.ErrRepoInUse) {
		t.Errorf("approved with an open delivery: %v", err)
	}
	if again := asks(t, s, spec, "agent"); again.ID != p.ID {
		t.Errorf("the same again is %s, want %s", again.ID, p.ID)
	}
	spec.Repo = "https://github.com/acme/third.git"
	if _, _, err := s.ApplyProject(ctx, spec, "agent", ""); !errors.Is(err, store.ErrRepoInUse) {
		t.Errorf("another repository with an open delivery: %v", err)
	}
}

// A browser decides only while it is paired, and the same request twice decides once.
func TestABrowserDecides(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	if err := s.AddPairing(ctx, "code", "phone", []byte("h"), start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	session := store.Token{ID: "session", Kind: store.KindBrowser, Name: "phone", Hash: []byte("s")}
	if _, err := s.Pair(ctx, "code", []byte("h"), session); err != nil {
		t.Fatal(err)
	}
	p, q := asks(t, s, withHosts("a.example"), "agent"), asks(t, s, withHosts("b.example"), "other")
	client := store.Token{ID: "client", Kind: "client", Name: "cli"}
	id := ulid.MustNew(ulid.Timestamp(start), ulid.DefaultEntropy()).String()
	if err := s.DecideProposal(ctx, string(p.ID), true, store.PairedBrowser(client), id); !errors.Is(err, store.ErrNoToken) {
		t.Errorf("a client approves: %v", err)
	}
	for range 2 {
		if err := s.DecideProposal(ctx, string(p.ID), true, store.PairedBrowser(session), id); err != nil {
			t.Fatal(err)
		}
	}
	if got := current(t, s); got.Version != 1 {
		t.Errorf("version %d", got.Version)
	}
	if err := s.DecideProposal(ctx, string(q.ID), true, store.PairedBrowser(session), id); !errors.Is(err, store.ErrOtherChange) {
		t.Errorf("the id for another change: %v", err)
	}
	wider := asks(t, s, withHosts("a.example", "b.example"), "agent")
	if err := s.Revoke(ctx, store.KindBrowser, "phone"); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideProposal(ctx, string(wider.ID), true, store.PairedBrowser(session), ""); !errors.Is(err, store.ErrNoToken) {
		t.Errorf("a revoked browser approves: %v", err)
	}
	if page, err := s.Proposal(ctx, string(p.ID)); err != nil || *page.DecidedBy != "phone" {
		t.Errorf("%+v, %v", page, err)
	}
}
