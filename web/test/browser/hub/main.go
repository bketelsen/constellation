// Command hub is a Hub for the test of the web app in a browser. Its deliveries do what the lines
// on standard input say, so that the test needs no agent and no GitHub. It answers each line with
// one when it is done. The test stops it with a closed input.
package main

import (
	"bufio"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/logbuf"
	"github.com/bketelsen/constellation/internal/hub/push"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/mcp"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

type scripted struct {
	dir, address string
	db           *store.Store
	logger       *slog.Logger
	stop         func() error
	runner       string
	tasks        map[int]*task // those that run, by the number of the issue
	issues       *issues
	looks        *delivery.Looks
	chief        *chief
}

// chief plays a runner for the chief, with the program that the test speaks for.
type chief struct {
	token string
	stop  func() // nil without a connection
	// Each takes effect when a question is there.
	says chan string
	ends chan ending
}

type ending struct {
	answer hubclient.ChiefAnswer
	calls  []toolCall
	err    error
}

func (c *chief) answer(ctx context.Context, _ runner.ChiefTurn, say func(string), call mcp.Call) (hubclient.ChiefAnswer, error) {
	for {
		select {
		case <-ctx.Done():
			return hubclient.ChiefAnswer{}, ctx.Err()
		case text := <-c.says:
			say(text)
		case end := <-c.ends:
			if strings.Contains(end.answer.Text, "[[issue/") { // it has to read them first
				_, _ = call(ctx, "issues", nil)
			}
			for _, c := range end.calls {
				if text, failed := call(ctx, c.Name, c.Args); failed {
					end.answer.Text = c.Name + " failed: " + text
				}
			}
			return end.answer, end.err
		}
	}
}

func (c *chief) connect(ctx context.Context, address string) {
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		// It ends with an error only for a bad address.
		_ = hubclient.Chief{URL: "http://" + address, Token: c.token, Clock: clock.Real{}, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil)), Answer: c.answer}.Run(ctx)
	}()
	c.stop = func() { cancel(); <-ended; c.stop = nil }
}

// issues plays the open issues at GitHub.
type issues struct {
	mu    sync.Mutex
	all   []delivery.OpenIssue
	pulls []delivery.OpenPull
	lost  bool // the answer for the next new issue
}

func (i *issues) NewIssue(_ context.Context, _, title, body string, asked func() error) (int, error) {
	if err := asked(); err != nil {
		return 0, err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	number := 100 + len(i.all)
	i.all = append(i.all, delivery.OpenIssue{Number: number, Title: title, Body: body, By: "the App", CreatedAt: time.Now()})
	if i.lost {
		i.lost = false
		return 0, errors.New("the connection was lost")
	}
	return number, nil
}

func (i *issues) EditIssue(_ context.Context, _ string, number int, title, body string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	at := i.index(number)
	if at < 0 {
		return &delivery.Hindrance{Why: "GitHub has no such issue"}
	}
	i.all[at].Title, i.all[at].Body = title, body
	if i.lost {
		i.lost = false
		return errors.New("the connection was lost")
	}
	return nil
}

func (i *issues) MarkedIssue(_ context.Context, _, mark string) (int, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, o := range i.all {
		if strings.HasSuffix(o.Body, mark) {
			return o.Number, nil
		}
	}
	return 0, nil
}

func (i *issues) OpenPulls(context.Context, string) ([]delivery.OpenPull, bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.pulls), false, nil
}

func (i *issues) pull(number int, title, by string, closed, passed bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.pulls = slices.DeleteFunc(i.pulls, func(p delivery.OpenPull) bool { return p.Number == number })
	if !closed {
		p := delivery.OpenPull{Number: number, Title: title, By: by, CreatedAt: time.Now(), Review: delivery.ReviewNeeded, Checks: delivery.ChecksFailed}
		if passed {
			p.Checks = delivery.ChecksPassed
		}
		i.pulls = append(i.pulls, p)
	}
}

// repositories says which ones are private: those whose name says so.
type repositories struct{ delivery.GitHub }

func (repositories) Private(_ context.Context, repo string) (bool, error) {
	return strings.Contains(repo, "private"), nil
}

// merges has the engine for the rules, and merges the pull requests above.
type merges struct {
	*delivery.Engine
	at *issues
}

func (m merges) Look(_ context.Context, _ string, number int) (delivery.Candidate, error) {
	m.at.mu.Lock()
	defer m.at.mu.Unlock()
	for _, p := range m.at.pulls {
		if p.Number == number {
			c := delivery.Candidate{Title: p.Title, By: p.By, State: delivery.PullOpen, Base: "main", Head: strings.Repeat("a", 40), Files: 3, Additions: 120, Removed: 8, Checks: p.Checks, Level: "L2"}
			if p.Checks == delivery.ChecksFailed {
				c.Hindrance = "a check has failed"
			}
			return c, nil
		}
	}
	return delivery.Candidate{State: delivery.PullMerged, Hindrance: "it is merged already"}, nil
}

func (m merges) MergeTapped(_ context.Context, _ string, number int, _, _, _ string) error {
	m.at.pull(number, "", "", true, false)
	return nil
}

func (i *issues) OpenIssues(context.Context, string) ([]delivery.OpenIssue, bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.all), false, nil
}

func (i *issues) IssuesToRead(ctx context.Context, repo string) ([]delivery.OpenIssue, bool, error) {
	return i.OpenIssues(ctx, repo)
}

func (i *issues) BaseChecks(context.Context, string, string) (delivery.BaseChecks, error) {
	return delivery.BaseChecks{}, nil
}

func (i *issues) OpenIssue(_ context.Context, _ string, number int) (delivery.OpenIssue, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if at := i.index(number); at >= 0 {
		return i.all[at], nil
	}
	return delivery.OpenIssue{}, delivery.ErrNoIssue
}

func (i *issues) index(number int) int {
	return slices.IndexFunc(i.all, func(o delivery.OpenIssue) bool { return o.Number == number })
}

func (i *issues) set(number int, title, body string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	o := delivery.OpenIssue{Number: number, Title: title, Body: body, By: "bob", CreatedAt: time.Now()}
	if at := i.index(number); at >= 0 {
		i.all[at] = o
		return
	}
	i.all = append(i.all, o)
}

type task struct {
	id, lease string
	seq       int
}

func main() {
	if err := run(context.Background(), os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dir string) error {
	s := &scripted{dir: dir, address: "127.0.0.1:0", tasks: map[int]*task{}, issues: &issues{}, chief: &chief{says: make(chan string), ends: make(chan ending)}}
	if err := s.start(ctx); err != nil {
		return err
	}
	if err := s.project(ctx, "web", "acme/web", false); err != nil {
		return err
	}
	runnerID, _, err := auth.NewRunner(ctx, s.db, "test", store.Trust{Isolation: project.RunnerIsolationSandbox})
	if err != nil {
		return err
	}
	s.runner = runnerID
	if _, s.chief.token, err = auth.NewRunner(ctx, s.db, "chief", store.Trust{Isolation: project.RunnerIsolationSandbox, Chief: true}); err != nil {
		return err
	}
	code, err := auth.NewPairing(ctx, s.db, "test", time.Now())
	if err != nil {
		return err
	}
	operate, err := auth.NewChief(ctx, s.db, "chief")
	if err != nil {
		return err
	}
	fmt.Printf("{\"url\":%q,\"code\":%q,\"chief\":%q}\n", "http://"+s.address, code, operate)
	for lines := bufio.NewScanner(os.Stdin); lines.Scan(); fmt.Println("{}") {
		c, err := parse(lines.Bytes())
		if err == nil {
			err = s.do(ctx, c)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", lines.Text(), err)
		}
	}
	if s.chief.stop != nil {
		s.chief.stop()
	}
	return s.stop()
}

func (s *scripted) do(ctx context.Context, c command) error {
	switch {
	case c.Stop:
		return s.stop()
	case c.Start:
		return s.start(ctx)
	case c.Revoke:
		return s.db.Revoke(ctx, auth.Browser, "test")
	case c.Log != "":
		s.logger.Info(c.Log)
		return nil
	case c.Prune != "":
		_, err := s.db.RemoveTranscript(ctx, c.Prune, 1000)
		return err
	case c.Propose != "":
		return s.propose(ctx, c.Propose, c.Prepare, c.Reason)
	case c.Issue != nil:
		s.issues.set(c.Issue.Number, c.Issue.Title, c.Issue.Body)
		return nil
	case c.Lose:
		s.issues.mu.Lock()
		s.issues.lost = true
		s.issues.mu.Unlock()
		return nil
	case c.Pull != nil:
		s.issues.pull(c.Pull.Number, c.Pull.Title, c.Pull.By, c.Pull.Closed, c.Pull.Passed)
		return nil
	case c.Project != nil:
		return s.project(ctx, c.Project.Name, c.Project.Repo, c.Project.Broken)
	case c.Refine != nil:
		return s.refine(ctx, c.Refine.Asks, c.Refine.Title, c.Refine.Text, c.Refine.Fail)
	case c.Look != nil:
		var r runner.StepResult
		if err := wire.Runner.Decode(c.Look, &r); err != nil {
			return err
		}
		return s.look(ctx, &r)
	case c.Task != nil:
		return s.work(ctx, c)
	case c.Chief != nil:
		switch q := c.Chief; {
		case q.Runner != nil && *q.Runner:
			s.chief.connect(ctx, s.address)
		case q.Runner != nil:
			s.chief.stop()
		case q.Say != "":
			s.chief.says <- q.Say
		case q.Fail != "":
			end := ending{err: errors.New(q.Fail)}
			if q.Used {
				end.answer.LimitedUntil = time.Now().Add(3 * time.Hour)
			}
			s.chief.ends <- end
		default:
			for _, c := range q.Calls {
				for name, v := range c.Args {
					c.Args[name] = s.named(ctx, v)
				}
			}
			s.chief.ends <- ending{answer: hubclient.ChiefAnswer{Text: q.Done, Usage: events.Usage{Input: 7, Output: 5}}, calls: q.Calls}
		}
		return nil
	case c.Try != nil:
		return s.try(ctx, c.Try.Issue, c.Try.Refused, c.Try.Waits)
	}
	return s.deliver(ctx, c.Delivery.Issue, c.Delivery.Title, events.DeliveryStateState(c.Delivery.State), c.Delivery.Reason)
}

// named puts the id of a delivery in place of #17 and the like, also in a list.
func (s *scripted) named(ctx context.Context, v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = s.named(ctx, v[i])
		}
	case string:
		var issue int
		if _, err := fmt.Sscanf(v, "#%d", &issue); err == nil {
			if d, err := s.admit(ctx, issue, ""); err == nil {
				return d.ID
			}
		}
	}
	return v
}

// propose asks for one more host, as an agent does with a client's token.
func (s *scripted) propose(ctx context.Context, host, script, reason string) error {
	v, err := s.db.Project(ctx, "web", 0)
	if err != nil {
		return err
	}
	hosts := []project.Host{project.Host(host)}
	if v.Spec.Sandbox != nil {
		hosts = append(hosts, v.Spec.Sandbox.Hosts...)
	}
	v.Spec.Sandbox = &project.Sandbox{Hosts: hosts}
	if script != "" {
		v.Spec.Sandbox.Prepare = &script
	}
	if _, _, err = s.db.ApplyProject(ctx, v.Spec, "agent", reason); errors.As(err, new(*store.WaitsError)) {
		return nil
	}
	return fmt.Errorf("it does not wait: %w", err)
}

// project makes a project, or gives it another repository. All have the same issues.
func (s *scripted) project(ctx context.Context, name, repo string, broken bool) error {
	p := project.ProjectSpec{Project: project.Name(name), Owner: "acme", Repo: "https://github.com/" + repo + ".git"}
	_, _, err := s.db.ApplyProject(ctx, p, "test", "")
	if waits, ok := errors.AsType[*store.WaitsError](err); ok {
		err = s.db.DecideProposal(ctx, string(waits.Proposal.ID), true, store.Machine, "")
	}
	if err != nil || !broken {
		return err
	}
	db, err := sql.Open("sqlite", filepath.Join(s.dir, "hub.db"))
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "DROP TRIGGER project_versions_no_update; UPDATE project_versions SET spec = 'x' WHERE project_id = ?", name)
	return errors.Join(err, db.Close())
}

// admit makes the delivery of an issue, or returns the one that it has.
func (s *scripted) admit(ctx context.Context, issue int, title string) (store.Delivery, error) {
	d, _, err := s.db.Admit(ctx, store.Approval{Key: fmt.Sprint(issue), By: "ann", Project: "web", Repo: "acme/web", Issue: issue, Title: title, Body: "Text"}, time.Now().Add(time.Hour))
	return d, err
}

func (s *scripted) deliver(ctx context.Context, issue int, title string, state events.DeliveryStateState, reason string) error {
	d, err := s.admit(ctx, issue, title)
	if err != nil {
		return err
	}
	d.State, d.Reason, d.Round = state, cmp.Or(reason, string(state)), 1
	d.WaitsFor, d.TaskID, d.Until, d.Resume = events.DeliveryStateWaitsForEvent, "", time.Now().Add(time.Hour), ""
	switch state {
	case events.DeliveryStateStateReady, events.DeliveryStateStateNeedsOwner:
		d.WaitsFor, d.Until, d.Resume = events.DeliveryStateWaitsForOwner, time.Time{}, events.DeliveryStateStateCoding
		d.Pull, d.Head = issue+100, strings.Repeat("a", 40)
	case events.DeliveryStateStateMerged, events.DeliveryStateStateClosed, events.DeliveryStateStateCancelled:
		d.WaitsFor, d.Until = events.DeliveryStateWaitsForNothing, time.Time{}
	}
	_, err = s.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: d})
	return err
}

// try stores what the engine stores when a rule takes up a commit, and when it asks GitHub for the merge.
func (s *scripted) try(ctx context.Context, issue int, refused string, waits bool) error {
	d, err := s.admit(ctx, issue, "")
	if err != nil {
		return err
	}
	rule, err := s.db.MergeRule(ctx, d.Approval.Repo, d.Base)
	if err != nil || rule == nil {
		return errors.Join(err, store.ErrNoRule)
	}
	t := store.MergeTry{Head: d.Head, Rule: *rule}
	if d, err = s.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Try: &t}); err != nil || waits {
		return err
	}
	if err := s.db.AskMerge(ctx, d.ID, d.Head); err != nil || refused == "" {
		return err
	}
	t.Refused = refused
	_, err = s.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Try: &t})
	return err
}

// refine ends the round of the refinement that goes on, with questions, a draft or a failure.
func (s *scripted) refine(ctx context.Context, asks, title, text, fail string) error {
	tasks, err := s.db.OpenTasks(ctx)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Spec.Step == nil || t.Spec.Step.Kind != runner.StepKindRefine {
			continue
		}
		until := time.Now().Add(time.Hour)
		offer, err := s.db.Lease(ctx, t.ID, t.Spec.ProjectVersion, s.runner, until)
		if err != nil {
			return err
		}
		if _, err := s.db.Accept(ctx, s.runner, string(offer.LeaseID), until); err != nil {
			return err
		}
		done := &runner.TaskDone{LeaseID: offer.LeaseID, Status: runner.TaskDoneStatusDone, Artifacts: []string{}}
		switch {
		case fail != "":
			done.Status, done.Summary = runner.TaskDoneStatusFailed, fail
		case asks != "":
			done.Result = &runner.StepResult{Kind: runner.StepKindRefine, Blocked: &asks}
		default:
			done.Result = &runner.StepResult{Kind: runner.StepKindRefine, Title: &title, Body: &text}
		}
		return s.db.Finish(ctx, s.runner, done)
	}
	return errors.New("no agent refines an issue")
}

// look lets the next look of a steward begin and return this.
func (s *scripted) look(ctx context.Context, r *runner.StepResult) error {
	s.looks.Pass(ctx)
	tasks, err := s.db.OpenTasks(ctx)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Spec.Step == nil || t.Spec.Step.Kind != runner.StepKindLook {
			continue
		}
		until := time.Now().Add(time.Hour)
		offer, err := s.db.Lease(ctx, t.ID, t.Spec.ProjectVersion, s.runner, until)
		if err != nil {
			return err
		}
		if _, err := s.db.Accept(ctx, s.runner, string(offer.LeaseID), until); err != nil {
			return err
		}
		event := events.Event{ID: events.Ulid(ulid.Make().String()), Seq: 1, Stream: "task/" + t.ID, TS: time.Now().UTC(), Type: events.EventTypeTurnStarted, Data: fmt.Appendf(nil, `{"agentId":"steward","taskId":%q}`, t.ID)}
		if err := s.db.AppendTaskEvents(ctx, s.runner, string(offer.LeaseID), []events.Event{event}); err != nil {
			return err
		}
		r.Head = new(runner.Commit(strings.Repeat("a", 40)))
		if err := s.db.Finish(ctx, s.runner, &runner.TaskDone{LeaseID: offer.LeaseID, Status: runner.TaskDoneStatusDone, Artifacts: []string{}, Result: r}); err != nil {
			return err
		}
		s.looks.Pass(ctx)
		return nil
	}
	return errors.New("no steward looks")
}

// work does what a runner does for a task: it takes the lease, sends events and ends it.
func (s *scripted) work(ctx context.Context, c command) error {
	t := s.tasks[c.Task.Issue]
	if t == nil {
		d, err := s.admit(ctx, c.Task.Issue, "Title")
		if err != nil {
			return err
		}
		d.State, d.WaitsFor, d.Reason, d.Until = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, "the coder (code)", time.Now().Add(time.Hour)
		d, err = s.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Task: &store.DeliveryTask{
			Task: api.NewTask{Project: "web", AgentID: "coder", Prompt: "Fix.", Model: sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}}},
			Step: runner.Step{DeliveryID: events.Ulid(d.ID), Kind: runner.StepKindCode, Base: "main", Branch: "b"}}})
		if err != nil {
			return err
		}
		offer, err := s.db.Lease(ctx, d.TaskID, 1, s.runner, time.Now().Add(time.Hour))
		if err != nil {
			return err
		}
		if _, err := s.db.Accept(ctx, s.runner, string(offer.LeaseID), time.Now().Add(time.Hour)); err != nil {
			return err
		}
		t = &task{id: d.TaskID, lease: string(offer.LeaseID)}
		s.tasks[c.Task.Issue] = t
	}
	for _, e := range c.Task.Events {
		t.seq++
		ev := events.Event{ID: events.Ulid(ulid.Make().String()), Seq: t.seq, Stream: "task/" + t.id, TS: time.Now().UTC(), Type: events.EventType(e.Type), Data: e.Data}
		if err := s.db.AppendTaskEvents(ctx, s.runner, t.lease, []events.Event{ev}); err != nil {
			return err
		}
	}
	if !c.Task.End {
		return nil
	}
	delete(s.tasks, c.Task.Issue)
	return s.db.Finish(ctx, s.runner, &runner.TaskDone{LeaseID: events.Ulid(t.lease), Status: runner.TaskDoneStatusDone})
}

// deliveries changes what is stored, as the engine does, and leaves out what an engine does then.
type deliveries struct{ db *store.Store }

func (e deliveries) Retry(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.change(ctx, id, store.Change{ID: changeID, Request: "retry " + id + " " + note}, func(d *store.Delivery) error {
		if d.WaitsFor != events.DeliveryStateWaitsForOwner {
			return delivery.ErrNotWaiting
		}
		d.State, d.WaitsFor, d.Reason, d.Round = events.DeliveryStateStateChecking, events.DeliveryStateWaitsForEvent, "asked for: "+note, d.Round+1
		d.Until, d.Resume = time.Now().Add(time.Hour), ""
		return nil
	})
}

func (e deliveries) RetryShown(ctx context.Context, id, note, changeID string, shown time.Time) (store.Delivery, error) {
	// As the engine does it: the same change again is not asked what it has shown.
	if _, done, err := e.db.ChangeMade(ctx, store.Change{ID: changeID, Request: "retry " + id + " " + note}); err != nil || done {
		return store.Delivery{}, err
	}
	if now, err := e.db.DeliverySummary(ctx, id); err != nil || !now.UpdatedAt.Equal(shown) {
		return store.Delivery{}, errors.Join(err, delivery.ErrMovedOn)
	}
	return e.Retry(ctx, id, note, changeID)
}

func (e deliveries) RetryByChief(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.Retry(ctx, id, note, changeID)
}

func (e deliveries) RetryByClient(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.Retry(ctx, id, note, changeID)
}

// Reopen takes up a cancelled or closed delivery again, and leaves out what an engine does for that.
func (e deliveries) Reopen(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.change(ctx, id, store.Change{ID: changeID, Request: "reopen " + id + " " + note}, func(d *store.Delivery) error {
		if d.State != events.DeliveryStateStateCancelled && d.State != events.DeliveryStateStateClosed {
			return delivery.ErrNotEnded
		}
		if note == "" {
			return delivery.ErrNoReopenNote
		}
		d.State, d.WaitsFor, d.Reason, d.Round = events.DeliveryStateStateChecking, events.DeliveryStateWaitsForEvent, "asked for: "+note, d.Round+1
		d.Until, d.Resume = time.Now().Add(time.Hour), ""
		return nil
	})
}

func (e deliveries) ReopenByChief(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.Reopen(ctx, id, note, changeID)
}

func (e deliveries) ReopenByClient(ctx context.Context, id, note, changeID string) (store.Delivery, error) {
	return e.Reopen(ctx, id, note, changeID)
}

func (e deliveries) Cancel(ctx context.Context, id, changeID string) (store.Delivery, error) {
	return e.change(ctx, id, store.Change{ID: changeID, Request: "cancel " + id}, func(d *store.Delivery) error {
		if d.WaitsFor == events.DeliveryStateWaitsForNothing {
			return delivery.ErrEnded
		}
		d.State, d.WaitsFor, d.Reason, d.TaskID = events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "", ""
		d.Until, d.Resume = time.Time{}, ""
		return nil
	})
}

func (e deliveries) First(ctx context.Context, id, changeID string) (store.Delivery, error) {
	engine := delivery.Engine{Config: delivery.Config{Store: e.db, Wake: func() {}}}
	return engine.First(ctx, id, changeID)
}

func (e deliveries) change(ctx context.Context, id string, c store.Change, f func(*store.Delivery) error) (store.Delivery, error) {
	_, done, err := e.db.ChangeMade(ctx, c)
	if err != nil {
		return store.Delivery{}, err
	}
	d, err := e.db.Delivery(ctx, id)
	if err != nil || done {
		return d, err
	}
	ended := d.WaitsFor == events.DeliveryStateWaitsForNothing
	if err := f(&d); err != nil {
		return d, err
	}
	return e.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Change: c, Reopen: ended && d.WaitsFor != events.DeliveryStateWaitsForNothing})
}

// taken is a push service that takes each message.
type taken struct{}

func (taken) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody, Request: r}, nil
}

// models has another vendor than the chief, whose plan is used up in one of the tests.
var models = map[runner.StepKind][]delivery.Model{runner.StepKindPlan: {{Vendor: "b", Model: sidecar.Model{Kind: sidecar.ModelKindCodex, ID: new("gpt")}}}}

func (s *scripted) start(ctx context.Context) error {
	db, err := store.Open(ctx, filepath.Join(s.dir, "hub.db"), clock.Real{})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", s.address)
	if err != nil {
		return err
	}
	s.db, s.address = db, ln.Addr().String()
	logs := logbuf.New()
	logger := slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, logs), nil))
	s.logger = logger
	// The engine does not run, so a delivery that is started stays as it is.
	desk := &delivery.Desk{Engine: &delivery.Engine{Config: delivery.Config{Store: db, Clock: clock.Real{}, Logger: logger, Owner: "ann", Wake: func() {}, Models: models, GitHub: repositories{}, Limits: delivery.Limits{GitHub: time.Hour}}}, GitHub: s.issues}
	s.looks = &delivery.Looks{Engine: desk.Engine, GitHub: s.issues}
	pulls := delivery.NewPullWatch(db, s.issues, clock.Real{}, logger)
	pulls.Least = time.Millisecond
	// The messages go nowhere: the test gives them to the browser itself.
	browsers, err := push.New(ctx, db, clock.Real{}, taken{})
	if err != nil {
		return err
	}
	h, err := hub.New(ctx, hub.Config{Logs: logs, Store: db, Clock: clock.Real{}, Logger: logger, Pulls: pulls, Push: browsers,
		Match: hub.MatchProject, Chief: "sonnet", Chat: os.Getenv("CHIEF_SOCKET"), Heartbeat: 5 * time.Second, Deliveries: deliveries{db}, Issues: desk, Merges: merges{desk.Engine, s.issues}, Stewards: desk.Engine, Looks: s.looks, Browsers: hub.Browsers{Local: []string{s.address}}})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- h.Run(ctx) }()
	read := make(chan struct{})
	go func() { defer close(read); pulls.Run(ctx) }()
	srv := &http.Server{Handler: h.Handler(), ReadHeaderTimeout: time.Minute}
	go func() { _ = srv.Serve(ln) }() // it ends with an error when it is closed
	s.stop = func() error {
		cancel()
		<-read
		return errors.Join(srv.Close(), <-ended, db.Close())
	}
	return nil
}
