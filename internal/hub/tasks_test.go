package hub_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

func (f *fixture) request(method, path, token, body string) (int, string) {
	f.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, f.url+path, strings.NewReader(body))
	f.ok(err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	f.ok(err)
	defer resp.Body.Close() //nolint:errcheck // read to its end
	answer, err := io.ReadAll(resp.Body)
	f.ok(err)
	return resp.StatusCode, string(answer)
}

// once replaces the one occurrence of a text in a body.
func (f *fixture) once(body, old, new string) string {
	f.t.Helper()
	if strings.Count(body, old) != 1 {
		f.t.Fatalf("%q is not once in %s", old, body)
	}
	return strings.Replace(body, old, new, 1)
}

type badRequest struct {
	token, body string
	status      int
	text        string
}

func (f *fixture) refuses(path string, requests map[string]badRequest) {
	f.t.Helper()
	for name, tc := range requests {
		if status, answer := f.request(http.MethodPost, path, tc.token, tc.body); status != tc.status || !strings.Contains(answer, tc.text) {
			f.t.Errorf("%s: status %d: %.200s\nwant %d with %q", name, status, answer, tc.status, tc.text)
		}
	}
}

func TestStartTask(t *testing.T) {
	f := start(t, hub.Limits{})
	want := spec("acme", "web")
	f.apply(want.Project)
	raw, err := json.Marshal(newTask(want))
	f.ok(err)
	client, body := f.client("laptop"), string(raw)
	want.Project.Branch = "main" // the default

	status, answer := f.request(http.MethodPost, "/v1/tasks", client, body)
	var created struct{ ID string }
	if err := json.Unmarshal([]byte(answer), &created); err != nil || status != http.StatusCreated {
		t.Fatalf("status %d: %s", status, answer)
	}
	if task := f.task(created.ID); !reflect.DeepEqual(task.Spec, want) {
		t.Errorf("the task is %+v, want %+v", task.Spec, want)
	}
	f.untilState(created.ID, events.TaskStateQueued, "no runner connected")

	prompt := func(text string, n int) string { return f.once(body, "Fix it.", strings.Repeat(text, n)) }
	f.refuses("/v1/tasks", map[string]badRequest{
		"no token":           {"", body, 401, "token"},
		"wrong token":        {client + "x", body, 401, "token"},
		"runner's token":     {f.register("box", 1, store.Trust{}).token, body, 403, "cannot use this endpoint"},
		"empty body":         {client, "", 400, "the body is invalid"},
		"not JSON":           {client, "prompt=x", 400, "the body is invalid"},
		"two documents":      {client, body + body, 400, "the body is invalid"},
		"a missing field":    {client, f.once(body, `"agentId":"coder",`, ""), 400, "agentId"},
		"an unknown field":   {client, f.once(body, `"agentId"`, `"priority":"high","agentId"`), 400, "priority"},
		"a repeated field":   {client, f.once(body, `"agentId"`, `"agentId":"x","agentId"`), 400, "agentId"},
		"its own version":    {client, f.once(body, `"agentId"`, `"projectVersion":1,"agentId"`), 400, "projectVersion"},
		"an invalid project": {client, f.once(body, `"web"`, `"Web/x"`), 400, "project"},
		"an unknown project": {client, f.once(body, `"web"`, `"nothing"`), 404, "no project nothing"},
		"too large":          {client, prompt("x", runnerproto.MaxMessageBytes), 413, "too large"},
		"too large escaped":  {client, prompt("<", runnerproto.MaxMessageBytes/2), 413, "too large for a lease offer"},
	})
	snap, err := f.db.Snapshot(context.Background())
	f.ok(err)
	if len(snap.Tasks) != 1 {
		t.Errorf("%d tasks, want only the first", len(snap.Tasks))
	}
}

func TestListAndCancelTasks(t *testing.T) {
	f := start(t, hub.Limits{Global: 1})
	m := f.connected("a", 2)
	client := f.client("laptop")
	running := f.create(spec("acme", "web"))
	waiting := f.create(spec("acme", "web"))
	lease := m.accept(running).LeaseID
	f.untilState(waiting, events.TaskStateQueued, "global slot full") // its reason comes after the lease of the other one

	type summary struct {
		ID, State, Project, Reason string
		Cancelling                 bool
	}
	list := func() (out []summary) {
		f.t.Helper()
		status, answer := f.request(http.MethodGet, "/v1/tasks", client, "")
		var body struct{ Tasks []summary }
		if err := json.Unmarshal([]byte(answer), &body); err != nil || status != http.StatusOK {
			f.t.Fatalf("status %d: %s", status, answer)
		}
		return body.Tasks
	}
	if got := list(); len(got) != 2 || got[0].ID != running || got[0].State != "running" && got[0].State != "leased" || got[1].ID != waiting || got[1].State != "queued" || got[1].Project != "web" || got[1].Reason == "" {
		t.Errorf("the list is %+v, want the running task and then the waiting one", got)
	}

	// A queued task ends at once and leaves the list.
	status, answer := f.request(http.MethodPost, "/v1/tasks/"+waiting+"/cancel", client, "")
	if status != http.StatusOK || !strings.Contains(answer, `"state":"cancelled"`) || !strings.Contains(answer, `"cancelling":false`) {
		t.Errorf("cancel of a queued task: %d %s", status, answer)
	}
	if got := list(); len(got) != 1 || got[0].ID != running {
		t.Errorf("the list is %+v, want only the running task", got)
	}

	// A running task keeps its state until its runner stops it.
	status, answer = f.request(http.MethodPost, "/v1/tasks/"+running+"/cancel", client, "")
	if status != http.StatusOK || !strings.Contains(answer, `"cancelling":true`) || strings.Contains(answer, `"state":"cancelled"`) {
		t.Errorf("cancel of a running task: %d %s", status, answer)
	}
	expect[runner.TaskCancel](m)
	m.end(lease, runner.TaskDoneStatusCancelled, "")
	f.untilState(running, events.TaskStateCancelled, "")
	if got := list(); len(got) != 0 {
		t.Errorf("the list is %+v, want none", got)
	}

	// A task that has ended or does not exist is refused.
	runnerToken := f.register("box", 1, store.Trust{}).token
	for name, tc := range map[string]struct {
		id, token string
		status    int
		text      string
	}{
		"an ended task":   {waiting, client, 409, "already ended"},
		"an unknown task": {string(newID()), client, 404, "does not have this task"},
		"no token":        {waiting, "", 401, "token"},
		"runner's token":  {waiting, runnerToken, 403, "cannot use this endpoint"},
	} {
		if status, answer := f.request(http.MethodPost, "/v1/tasks/"+tc.id+"/cancel", tc.token, ""); status != tc.status || !strings.Contains(answer, tc.text) {
			t.Errorf("%s: %d %s, want %d with %q", name, status, answer, tc.status, tc.text)
		}
	}
	if status, _ := f.request(http.MethodGet, "/v1/tasks", runnerToken, ""); status != http.StatusForbidden {
		t.Errorf("list with a runner's token: %d", status)
	}
	if status, _ := f.request(http.MethodGet, "/v1/tasks", "", ""); status != http.StatusUnauthorized {
		t.Errorf("list without a token: %d", status)
	}
}

// A step of a delivery is not cancelled alone, because the delivery would start it again.
func TestCancelOfADeliveryStep(t *testing.T) {
	f := start(t, hub.Limits{Global: 1})
	client := f.client("laptop")
	step := f.deliver(runner.StepKindCode, 7)
	status, answer := f.request(http.MethodPost, "/v1/tasks/"+step+"/cancel", client, "")
	if status != http.StatusConflict || !strings.Contains(answer, "hub delivery cancel") {
		t.Errorf("cancel of a step: %d %s", status, answer)
	}
	if got := f.task(step); got.State == events.TaskStateCancelled || got.Cancelling {
		t.Errorf("the step was cancelled: %+v", got)
	}
	if status, answer := f.request(http.MethodGet, "/v1/tasks", client, ""); status != http.StatusOK || !strings.Contains(answer, step) {
		t.Errorf("the list has no step: %d %s", status, answer)
	}
}
