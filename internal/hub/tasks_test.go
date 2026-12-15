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

func (f *fixture) post(token, body string) (int, string) {
	f.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, f.url+"/v1/tasks", strings.NewReader(body))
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

func TestStartTask(t *testing.T) {
	f := start(t, hub.Limits{})
	want := spec("acme", "web")
	raw, err := json.Marshal(want)
	f.ok(err)
	client, body := f.client("laptop"), string(raw)
	want.Project.Branch = "main" // the default

	status, answer := f.post(client, body)
	var created struct{ ID string }
	if err := json.Unmarshal([]byte(answer), &created); err != nil || status != http.StatusCreated {
		t.Fatalf("status %d: %s", status, answer)
	}
	if task := f.task(created.ID); !reflect.DeepEqual(task.Spec, want) {
		t.Errorf("the task is %+v, want %+v", task.Spec, want)
	}
	f.untilState(created.ID, events.TaskStateQueued, "no runner connected")

	change := func(old, new string) string {
		if strings.Count(body, old) != 1 {
			t.Fatalf("%q is not once in %s", old, body)
		}
		return strings.Replace(body, old, new, 1)
	}
	prompt := func(text string, n int) string { return change("Fix it.", strings.Repeat(text, n)) }
	for name, tc := range map[string]struct {
		token, body string
		status      int
		text        string
	}{
		"no token":          {"", body, 401, "token"},
		"wrong token":       {client + "x", body, 401, "token"},
		"runner's token":    {f.register("box", 1, store.Trust{}).token, body, 403, "cannot use this endpoint"},
		"empty body":        {client, "", 400, "not a TaskSpec"},
		"not JSON":          {client, "prompt=x", 400, "not a TaskSpec"},
		"two documents":     {client, body + body, 400, "not a TaskSpec"},
		"a missing field":   {client, change(`"agentId":"coder",`, ""), 400, "agentId"},
		"an unknown field":  {client, change(`"agentId"`, `"priority":"high","agentId"`), 400, "priority"},
		"a repeated field":  {client, change(`"agentId"`, `"agentId":"x","agentId"`), 400, "agentId"},
		"a wrong project":   {client, change(`"owner":"acme"`, `"owner":"Acme/x"`), 400, "owner"},
		"too large":         {client, prompt("x", runnerproto.MaxMessageBytes), 413, "too large"},
		"too large escaped": {client, prompt("<", runnerproto.MaxMessageBytes/2), 413, "too large for a lease offer"},
	} {
		t.Run(name, func(t *testing.T) {
			if status, answer := f.post(tc.token, tc.body); status != tc.status || !strings.Contains(answer, tc.text) {
				t.Errorf("status %d: %.200s\nwant %d with %q", status, answer, tc.status, tc.text)
			}
		})
	}
	snap, err := f.db.Snapshot(context.Background())
	f.ok(err)
	if len(snap.Tasks) != 1 {
		t.Errorf("%d tasks, want only the first", len(snap.Tasks))
	}
}
