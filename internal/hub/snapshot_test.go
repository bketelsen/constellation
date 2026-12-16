package hub_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/snapshot"
	"github.com/bketelsen/constellation/pkg/wire"
)

func (f *fixture) snapshot(token string) (int, []byte) {
	f.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, f.url+"/v1/snapshot", nil)
	f.ok(err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	f.ok(err)
	defer resp.Body.Close() //nolint:errcheck // the test is over
	body, err := io.ReadAll(resp.Body)
	f.ok(err)
	return resp.StatusCode, body
}

func TestSnapshot(t *testing.T) {
	f := start(t, hub.Limits{Global: 1})
	token := f.client("laptop")
	code, body := f.snapshot(token)
	if code != http.StatusOK {
		t.Fatalf("empty snapshot: status %d", code)
	}
	var empty snapshot.Snapshot
	if err := wire.Snapshot.Decode(body, &empty); err != nil {
		t.Fatalf("empty snapshot: %v", err)
	}
	if empty.Cursor != nil || len(empty.Tasks) != 0 {
		t.Errorf("empty snapshot is %+v, want null cursor and no tasks", empty)
	}

	m := f.connected("a", 1)
	running := f.create(spec("acme", "web"))
	lease := m.accept(running).LeaseID
	queued := f.create(spec("acme", "api"))
	f.untilState(queued, events.TaskStateQueued, "global slot full")
	ended := f.create(spec("acme", "docs"))
	f.ok(f.hub.CancelTask(context.Background(), ended))
	f.untilState(ended, events.TaskStateCancelled, "")
	m.quiet()

	code, body = f.snapshot(token)
	if code != http.StatusOK {
		t.Fatalf("snapshot: status %d", code)
	}
	var snap snapshot.Snapshot
	if err := wire.Snapshot.Decode(body, &snap); err != nil {
		t.Fatalf("snapshot does not match the contract: %v\n%s", err, body)
	}
	entries, err := f.db.EventsAfter(context.Background(), 0, nil, 100)
	f.ok(err)
	last := string(entries[len(entries)-1].Event.ID)
	cursor, isString := snap.Cursor.(string)
	if !isString || cursor != last {
		t.Errorf("cursor is %#v, want %q", snap.Cursor, last)
	}
	if len(snap.Tasks) != 2 {
		t.Fatalf("snapshot has %d tasks, want the 2 open ones: %+v", len(snap.Tasks), snap.Tasks)
	}
	first, second := snap.Tasks[0], snap.Tasks[1]
	if string(first.ID) != running || first.State != events.TaskStateRunning || first.Project != project.Name("web") ||
		first.Owner != project.Name("acme") || first.AgentID != "coder" || first.Attempts != 1 ||
		first.Artifacts == nil || first.CreatedAt.IsZero() {
		t.Errorf("running task in snapshot is %+v", first)
	}
	if string(second.ID) != queued || second.State != events.TaskStateQueued || second.Reason != "global slot full" ||
		second.Project != project.Name("api") {
		t.Errorf("queued task in snapshot is %+v", second)
	}
	for _, task := range snap.Tasks {
		if string(task.ID) == ended {
			t.Error("a cancelled task is in the snapshot")
		}
	}

	// The cursor resumes the stream after the events the snapshot already covers.
	newSpec := spec("acme", "other")
	newSpec.Project.Repo = "https://example.com/other.git"
	f.apply(newSpec.Project)
	stream := f.listen(token, cursor, "")
	if got := stream.event(); got.Stream != "project/other" || got.Type != events.EventTypeProjectChanged {
		t.Errorf("event after the snapshot is %+v, want the project's first version", got)
	}
	next := f.create(newSpec)
	if got := stream.event(); got.Stream != "task-state/"+next || got.Type != events.EventTypeTaskState {
		t.Errorf("event after the snapshot is %+v, want the new task's queued state", got)
	}
	m.finish(lease, "ok")
}

func TestSnapshotNeedsAClientToken(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	runner := f.register("a", 1, store.Trust{})
	revoked := f.client("old")
	f.ok(f.db.Revoke(context.Background(), auth.Client, "old"))
	for name, tc := range map[string]struct {
		token string
		want  int
	}{
		"missing":        {"", http.StatusUnauthorized},
		"wrong kind":     {runner.token, http.StatusForbidden},
		"revoked client": {revoked, http.StatusUnauthorized},
		"good client":    {client, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := f.snapshot(tc.token)
			if code != tc.want {
				t.Errorf("status %d, want %d: %s", code, tc.want, strings.TrimSpace(string(body)))
			}
		})
	}
}
