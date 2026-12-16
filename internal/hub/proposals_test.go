package hub_test

import (
	"crypto/rand"
	"io"
	"net/http"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

// A client's token asks for a change that weakens a project, and only a paired browser approves it.
// The task that waited for it then starts.
func TestOnlyTheOwnerWeakensAProject(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers, matched)
	client, m := f.client("agent"), f.register("box", 1, store.Trust{Isolation: project.RunnerIsolationHost})
	phone := f.pair("phone")
	m.connect()
	task := f.create(spec("acme", "web"))
	f.untilState(task, events.TaskStateQueued, "the project needs a runner registered as sandbox")

	const body = `{"reason":"faster","spec":{"project":"web","owner":"acme","repo":"https://example.com/r.git","runner":{"isolation":"host"}}}`
	status, answer := f.request(http.MethodPost, "/v1/projects", client, body)
	var waits api.ProjectProposal
	if status != http.StatusAccepted || wire.API.Decode([]byte(answer), &waits) != nil || len(waits.Weakens) != 1 || waits.Weakens[0].Field != "runner.isolation" {
		t.Fatalf("status %d: %s", status, answer)
	}
	path := "/v1/project-proposals/" + string(waits.ID)
	decision := func() string {
		return `{"changeId":"` + ulid.MustNew(ulid.Timestamp(f.clock.Now()), rand.Reader).String() + `"}`
	}

	// Reading is for both. Deciding is for a paired browser, with the session that it has now.
	for _, token := range []string{client, m.token, ""} {
		for _, what := range []string{"/approve", "/reject"} {
			if status, _ := f.request(http.MethodPost, path+what, token, decision()); status != http.StatusForbidden && (token != "" || status != http.StatusUnauthorized) {
				t.Errorf("%s with %.10q: %d", what, token, status)
			}
		}
	}
	if status, _ := f.request(http.MethodGet, path, client, ""); status != http.StatusOK {
		t.Errorf("a client reads: %d", status)
	}
	old := f.pair("old")
	f.ok(f.db.Revoke(t.Context(), auth.Browser, "old"))
	if got := f.fromPage(http.MethodPost, path+"/approve", decision(), with(old)).StatusCode; got != http.StatusUnauthorized {
		t.Errorf("a revoked browser: %d", got)
	}
	if got := f.fromPage(http.MethodPost, path+"/approve", `{}`, with(phone)).StatusCode; got != http.StatusBadRequest {
		t.Errorf("without an id: %d", got)
	}
	if got := f.saved(client, "/v1/projects/web"); got.Version != 1 {
		t.Fatalf("version %d before the approval", got.Version)
	}

	var home api.Home
	raw, err := io.ReadAll(f.fromPage(http.MethodGet, "/v1/home", "", with(phone)).Body)
	f.ok(err)
	f.ok(wire.API.Decode(raw, &home))
	if len(home.Proposals) != 1 || home.Proposals[0].ID != waits.ID {
		t.Errorf("home has %+v", home.Proposals)
	}

	// The same request again, after its answer was lost, gets the same answer.
	yes := decision()
	for range 2 {
		resp := f.fromPage(http.MethodPost, path+"/approve", yes, with(phone))
		raw, err := io.ReadAll(resp.Body)
		f.ok(err)
		var page api.ProjectProposalPage
		if resp.StatusCode != http.StatusOK || wire.API.Decode(raw, &page) != nil || page.State != api.ProjectProposalPageStateApproved || *page.DecidedBy != "phone" || *page.Version != 2 {
			t.Fatalf("status %d: %s", resp.StatusCode, raw)
		}
	}
	if got := m.accept(task); got.Spec.ProjectVersion != 2 {
		t.Errorf("the task has version %d", got.Spec.ProjectVersion)
	}
	for id, want := range map[string]int{string(waits.ID): http.StatusConflict, task: http.StatusConflict} {
		if got := f.fromPage(http.MethodPost, "/v1/project-proposals/"+id+"/reject", decision(), with(phone)).StatusCode; got != want {
			t.Errorf("a late reject of %s: %d", id, got)
		}
	}
	if status, _ := f.request(http.MethodGet, "/v1/project-proposals/"+task, client, ""); status != http.StatusNotFound {
		t.Errorf("one that is not there: %d", status)
	}
}
