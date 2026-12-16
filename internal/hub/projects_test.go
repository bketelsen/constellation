package hub_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

// saved reads a version through the API.
func (f *fixture) saved(token, path string) api.ProjectVersion {
	f.t.Helper()
	status, answer := f.request(http.MethodGet, path, token, "")
	if status != http.StatusOK {
		f.t.Fatalf("GET %s: status %d: %s", path, status, answer)
	}
	var v api.ProjectVersion
	f.ok(wire.API.Decode([]byte(answer), &v))
	return v
}

// Each change of a spec is a new version, an unchanged spec is none, and an
// invalid one is refused with the schema's error and writes nothing.
func TestApplyProject(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	const body = `{"reason":"first","spec":{"project":"web","owner":"acme","repo":"https://example.com/r.git","runner":{"labels":["gpu"]}}}`
	apply := func(body string, want int) api.ProjectVersion {
		t.Helper()
		status, answer := f.request(http.MethodPost, "/v1/projects", client, body)
		if status != want {
			t.Fatalf("status %d, want %d: %s", status, want, answer)
		}
		var v api.ProjectVersion
		f.ok(wire.API.Decode([]byte(answer), &v))
		return v
	}
	first := apply(body, http.StatusCreated)
	if first.Version != 1 || first.Author != "laptop" || first.Reason != "first" || !first.CreatedAt.Equal(f.clock.Now()) ||
		first.Spec.Branch != "main" || first.Spec.Runner.Isolation != project.RunnerIsolationSandbox {
		t.Errorf("first version is %+v", first)
	}
	// The same in other words: another reason, another order, a default spelled out.
	same := `{"spec":{"runner":{"isolation":"sandbox","labels":["gpu"]},"repo":"https://example.com/r.git","branch":"main","owner":"acme","project":"web"},"reason":"again"}`
	if again := apply(same, http.StatusOK); !reflect.DeepEqual(again, first) {
		t.Errorf("an unchanged spec gives %+v, want %+v", again, first)
	}
	f.clock.Advance(beat)
	second := apply(f.once(body, `"gpu"`, `"gpu","tool:podman"`), http.StatusCreated)
	if second.Version != 2 || !second.CreatedAt.Equal(f.clock.Now()) {
		t.Errorf("second version is %+v", second)
	}

	f.refuses("/v1/projects", map[string]badRequest{
		"no token":          {"", body, 401, "token"},
		"runner's token":    {f.register("box", 1, store.Trust{}).token, body, 403, "cannot use this endpoint"},
		"not JSON":          {client, "project: web", 400, "the body is invalid"},
		"a bad label":       {client, f.once(body, `"gpu"`, `"Tool: podman"`), 400, "/spec/runner/labels/0"},
		"an unknown field":  {client, f.once(body, `"labels"`, `"lables"`), 400, "lables"},
		"a missing field":   {client, f.once(body, `"owner":"acme",`, ""), 400, "owner"},
		"a secret's value":  {client, f.once(body, `"owner"`, `"secrets":{"NPM_TOKEN":"x"},"owner"`), 400, "/spec/secrets"},
		"its own author":    {client, f.once(body, `"reason"`, `"author":"x","reason"`), 400, "author"},
		"a credential":      {client, f.once(body, "https://", "https://user:hunter2@"), 400, "must have no credential"},
		"another owner":     {client, f.once(body, `"acme"`, `"other"`), 409, "another owner"},
		"too large":         {client, f.once(body, "first", strings.Repeat("x", 2*store.MaxProjectBytes)), 413, "too large"},
		"a spec too large":  {client, f.once(body, "r.git", strings.Repeat("x", store.MaxProjectBytes)), 413, "spec is too large"},
		"a reason too long": {client, f.once(body, "first", strings.Repeat("x", 1001)), 400, "/reason"},
	})
	for path, want := range map[string]api.ProjectVersion{
		"/v1/projects/web":           second,
		"/v1/projects/web?version=1": first,
		"/v1/projects/web?version=2": second,
	} {
		if got := f.saved(client, path); !reflect.DeepEqual(got, want) {
			t.Errorf("%s is %+v, want %+v", path, got, want)
		}
	}
	for path, want := range map[string]int{
		"/v1/projects/web?version=3": 404, "/v1/projects/api": 404, "/v1/projects/web?version=0": 400, "/v1/projects/web?version=": 400,
	} {
		if status, answer := f.request(http.MethodGet, path, client, ""); status != want {
			t.Errorf("%s: status %d, want %d: %s", path, status, want, answer)
		}
	}
	if status, _ := f.request(http.MethodGet, "/v1/projects/web", "", ""); status != http.StatusUnauthorized {
		t.Errorf("without a token: status %d", status)
	}
}

// A refused first spec leaves no project behind.
func TestInvalidSpecCreatesNoProject(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	f.refuses("/v1/projects", map[string]badRequest{
		"isolation": {client, `{"spec":{"project":"web","owner":"acme","repo":"r","runner":{"isolation":"none"}}}`, 400, "/spec/runner/isolation"},
	})
	if status, _ := f.request(http.MethodGet, "/v1/projects/web", client, ""); status != http.StatusNotFound {
		t.Errorf("status %d, want 404", status)
	}
}

// An edit of the spec changes no task that has been leased: the running one
// keeps its plan, and so does its next lease after the first one is lost, also when the
// spec changes while the task is back in the queue.
func TestLeasePinsTheProjectVersion(t *testing.T) {
	f := start(t, hub.Limits{}, matched)
	m := f.connected("a", 1)
	s := spec("acme", "web")
	pinned, waiting := f.create(s), ""
	offer := m.accept(pinned)
	waiting = f.create(s)
	f.untilState(waiting, events.TaskStateQueued, "runner slot full")

	s.Project.Repo = "https://example.com/moved.git"
	if v := f.apply(s.Project); v.Version != 2 {
		t.Fatalf("the edit is version %d", v.Version)
	}
	if got := f.task(pinned); got.Spec.ProjectVersion != 1 || !reflect.DeepEqual(got.Spec, offer.Spec) {
		t.Errorf("the running task is now %+v, want %+v", got.Spec, offer.Spec)
	}
	f.clock.Advance(ttl) // the runner was silent, so the Hub takes both away
	f.untilState(pinned, events.TaskStateQueued, "no runner connected")
	s.Project.Repo = "https://example.com/again.git"
	if v := f.apply(s.Project); v.Version != 3 {
		t.Fatalf("the second edit is version %d", v.Version)
	}
	m = f.connected("b", 2)
	again := m.accept(pinned)
	if again.Attempt != 2 || !reflect.DeepEqual(again.Spec, offer.Spec) {
		t.Errorf("attempt %d runs %+v, want attempt 2 with %+v", again.Attempt, again.Spec, offer.Spec)
	}
	// The task that had no lease yet follows the project.
	if got := m.accept(waiting); got.Spec.ProjectVersion != 3 || got.Spec.Project.Repo != s.Project.Repo {
		t.Errorf("the queued task runs %+v", got.Spec)
	}
}

// An edit can make a waiting task fit the runner that is there.
func TestWaitingTaskFollowsItsProject(t *testing.T) {
	f := start(t, hub.Limits{}, matched)
	m := f.connected("a", 1)
	s := spec("acme", "web")
	s.Project.Runner = &project.Runner{Labels: []project.Label{"tool:podman"}}
	task := f.create(s)
	f.untilState(task, events.TaskStateQueued, "no runner with labels tool:podman")
	s.Project.Runner = nil
	f.apply(s.Project)
	if got := m.accept(task); got.Spec.ProjectVersion != 2 || got.Spec.Project.Runner != nil {
		t.Errorf("got %+v", got.Spec)
	}
}

// A client that follows the stream of a project gets each new version as a
// project.changed event, and nothing for a spec that changes nothing.
func TestClientFollowsProjectChanges(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	s := f.listen(client, "", "stream=project/web")
	s.expectComment(": connected")
	const body = `{"reason":"first","spec":{"project":"web","owner":"acme","repo":"https://example.com/r.git"}}`
	for _, step := range []struct {
		body    string
		status  int
		version int // of the event, 0 for none
	}{
		{body, http.StatusCreated, 1},
		{f.once(body, `"first"`, `"again"`), http.StatusOK, 0}, // only the reason differs
		{f.once(body, `"repo"`, `"limits":{"slots":2},"repo"`), http.StatusCreated, 2},
	} {
		if status, answer := f.request(http.MethodPost, "/v1/projects", client, step.body); status != step.status {
			t.Fatalf("status %d, want %d: %s", status, step.status, answer)
		}
		if step.version == 0 {
			continue
		}
		got := s.event()
		var change events.ProjectChanged
		f.ok(wire.Events.Decode(got.Data, &change))
		if got.Stream != "project/web" || got.Type != events.EventTypeProjectChanged || got.Seq != step.version ||
			change.ProjectID != "web" || change.Version != step.version || change.Author != "laptop" || change.Reason != "first" ||
			!strings.Contains(change.Diff, fmt.Sprintf("+++ version %d\n", step.version)) {
			t.Fatalf("version %d: got %+v, %+v", step.version, got, change)
		}
	}
}
