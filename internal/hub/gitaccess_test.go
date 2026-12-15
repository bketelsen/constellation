package hub_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// access asks for access to the repository of a lease.
func (f *fixture) access(token string, lease events.Ulid, push bool) (int, string) {
	f.t.Helper()
	body := fmt.Sprintf(`{"leaseId":%q,"push":%t}`, lease, push)
	req, err := http.NewRequestWithContext(f.t.Context(), http.MethodPost, f.url+runnerproto.GitAccessPath, strings.NewReader(body))
	f.ok(err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	f.ok(err)
	defer resp.Body.Close() //nolint:errcheck // it was only read
	raw, err := io.ReadAll(resp.Body)
	f.ok(err)
	return resp.StatusCode, string(raw)
}

// deliver queues a step of a delivery whose issue was approved in acme/web.
func (f *fixture) deliver(kind runner.StepKind, issue int) string {
	f.t.Helper()
	s := spec("acme", "web")
	s.Project.Repo = "https://github.com/acme/web.git"
	f.apply(s.Project)
	d, _, err := f.db.Admit(context.Background(), store.Approval{Key: fmt.Sprint(issue), By: "me", Project: "web", Repo: "acme/web", Issue: issue, Title: "T"}, f.clock.Now())
	f.ok(err)
	n := newTask(s)
	d.WaitsFor, d.State, d.Until, d.Trying = events.DeliveryStateWaitsForTask, events.DeliveryStateStateCoding, f.clock.Now().Add(1<<40), []string{"v"}
	d, err = f.db.SaveDelivery(context.Background(), store.DeliveryChange{Delivery: d, Task: &store.DeliveryTask{Task: n,
		Step: runner.Step{DeliveryID: events.Ulid(d.ID), Kind: kind, Base: "main", Branch: "b"}}})
	f.ok(err)
	f.hub.Wake()
	return d.TaskID
}

// Only the runner that holds the lease of a step gets access, only for as long as it
// holds it, and only a coder can push. No log has the token.
func TestGitAccess(t *testing.T) {
	const secret = "ghs_secret"
	var asked []string
	var broken error
	f := start(t, hub.Limits{Global: 9, Owner: 9, Project: 9}, func(cfg *hub.Config) {
		cfg.GitAccess = func(_ context.Context, repo string, push bool) (runner.GitAccess, error) {
			asked = append(asked, fmt.Sprint(repo, " ", push))
			return runner.GitAccess{Url: "https://github.com/acme/web.git", Token: secret, AuthorName: "a", AuthorEmail: "a@b"}, broken
		}
	})
	m, other := f.connected("box", 4), f.register("other", 1, store.Trust{})
	coderTask := f.deliver(runner.StepKindCode, 1)
	coder := m.accept(coderTask).LeaseID
	reviewer := m.accept(f.deliver(runner.StepKindReview, 2)).LeaseID
	plain := m.accept(f.create(spec("acme", "api"))).LeaseID

	want := func(what, token string, lease events.Ulid, push bool, status int, text string) {
		t.Helper()
		got, body := f.access(token, lease, push)
		if got != status || !strings.Contains(body, text) {
			t.Errorf("%s: %d %s, want %d %s", what, got, body, status, text)
		}
		if status != http.StatusOK && strings.Contains(body, secret) {
			t.Errorf("%s: the answer has the token", what)
		}
	}
	want("a coder reads", m.token, coder, false, 200, secret)
	want("a coder pushes", m.token, coder, true, 200, secret)
	want("a reviewer reads", m.token, reviewer, false, 200, secret)
	if got := strings.Join(asked, ", "); got != "acme/web false, acme/web true, acme/web false" {
		t.Errorf("asked for %s", got)
	}
	_, body := f.access(m.token, coder, false)
	var access runner.GitAccess
	if err := wire.Runner.Decode([]byte(body), &access); err != nil || access.Token != secret {
		t.Errorf("%+v, %v", access, err)
	}
	asked = nil
	want("a reviewer pushes", m.token, reviewer, true, 403, "needs no such access")
	want("a task that is no step", m.token, plain, false, 403, "needs no such access")
	want("another runner", other.token, coder, false, 409, "does not hold this lease")
	want("no lease", m.token, newID(), false, 409, "does not hold this lease")
	want("a client", f.client("cli"), coder, false, 403, "")
	want("nobody", "", coder, false, 401, "")
	want("no id", m.token, "x", false, 400, "invalid")

	f.ok(f.hub.CancelTask(t.Context(), coderTask))
	want("a cancelled step", m.token, coder, true, 409, "is cancelled")
	expect[runner.TaskCancel](m)
	m.end(reviewer, runner.TaskDoneStatusDone, "done")
	want("a step that is done", m.token, reviewer, false, 409, "does not hold this lease")
	if len(asked) > 0 {
		t.Errorf("it got tokens for %s", asked)
	}

	again := m.accept(f.deliver(runner.StepKindReview, 3)).LeaseID
	broken = errors.New("GitHub answers 503")
	want("GitHub is down", m.token, again, false, 502, "ask GitHub")
	if strings.Contains(f.log.String(), secret) {
		t.Error("the log has the token")
	}
}

func TestGitAccessWithoutDeliveries(t *testing.T) {
	f := start(t, hub.Limits{Global: 1, Owner: 1, Project: 1})
	m := f.connected("box", 1)
	lease := m.accept(f.deliver(runner.StepKindCode, 1)).LeaseID
	if got, body := f.access(m.token, lease, false); got != http.StatusNotFound {
		t.Errorf("%d %s", got, body)
	}
}
