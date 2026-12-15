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
