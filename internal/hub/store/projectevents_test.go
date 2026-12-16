package store_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

// changes returns the project.changed events of a project, in order.
func changes(t *testing.T, s *store.Store, id string) (out []events.ProjectChanged) {
	t.Helper()
	entries, err := s.EventsAfter(ctx, 0, []string{store.ProjectStream(id)}, 100)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range entries {
		var c events.ProjectChanged
		if e.Event.Type == events.EventTypeProjectProposed {
			continue
		}
		if e.Event.Type != events.EventTypeProjectChanged || e.Event.Seq != i+1 {
			t.Fatalf("event %d is %+v", i, e.Event)
		}
		if err := wire.Events.Decode(e.Event.Data, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// The first version has all of the spec as its difference, a second one only
// what changed, and a spec that changes nothing writes no event.
func TestApplyProjectWritesAnEvent(t *testing.T) {
	s := open(t, t.TempDir()+"/hub.db")
	spec := taskSpec.Project
	if _, _, err := s.ApplyProject(ctx, spec, "laptop", "first"); err != nil {
		t.Fatal(err)
	}
	got := changes(t, s, "web")
	const first = "--- /dev/null\n+++ version 1\n@@ -0,0 +1,4 @@\n+branch: main\n+owner: acme\n+project: web\n+repo: https://example.com/r.git\n"
	if len(got) != 1 || got[0] != (events.ProjectChanged{ProjectID: "web", Version: 1, Author: "laptop", Reason: "first", Diff: first}) {
		t.Fatalf("after the first version: %+v", got)
	}

	if _, created, err := s.ApplyProject(ctx, spec, "phone", "again"); err != nil || created {
		t.Fatal(created, err)
	}
	if got := changes(t, s, "web"); len(got) != 1 {
		t.Fatalf("an unchanged spec wrote %+v", got[1:])
	}

	spec.Branch = "next"
	if _, _, err := save(s, spec, "phone", ""); err != nil {
		t.Fatal(err)
	}
	got = changes(t, s, "web")
	const second = "--- version 1\n+++ version 2\n@@ -1,4 +1,4 @@\n-branch: main\n+branch: next\n owner: acme\n project: web\n repo: https://example.com/r.git\n"
	// The reason of the event is never empty, as its schema asks.
	if len(got) != 2 || got[1] != (events.ProjectChanged{ProjectID: "web", Version: 2, Author: "phone", Reason: "no reason given", Diff: second}) {
		t.Fatalf("after the second version: %+v", got)
	}
}

// A refused spec makes no version and no event.
func TestRefusedProjectWritesNoEvent(t *testing.T) {
	s := open(t, t.TempDir()+"/hub.db")
	if _, _, err := s.ApplyProject(ctx, taskSpec.Project, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	other := taskSpec.Project
	other.Owner = "someone"
	if _, _, err := s.ApplyProject(ctx, other, "laptop", ""); err == nil {
		t.Fatal("no error")
	}
	if got := changes(t, s, "web"); len(got) != 1 {
		t.Errorf("events: %+v", got)
	}
}

// A difference above the limit of an event is cut at the end of a line, with a
// mark, and the event is still valid.
func TestLongDiffIsCut(t *testing.T) {
	s := open(t, t.TempDir()+"/hub.db")
	spec := taskSpec.Project
	var hosts []project.Host
	for i := range 100 {
		label := strings.Repeat("a", 58)
		hosts = append(hosts, project.Host(fmt.Sprintf("h%03d%s.%s.%s.%s.com", i, label[:50], label, label, label)))
	}
	prepare := strings.Repeat("x", 10000)
	spec.Sandbox = &project.Sandbox{Prepare: &prepare, Hosts: hosts}
	if _, _, err := save(s, spec, "laptop", "big"); err != nil {
		t.Fatal(err)
	}
	got := changes(t, s, "web")
	if len(got) != 1 {
		t.Fatalf("events: %d", len(got))
	}
	d := got[0].Diff
	if len(d) > store.MaxDiffBytes {
		t.Errorf("the diff has %d bytes, the most is %d", len(d), store.MaxDiffBytes)
	}
	lines := strings.Split(strings.TrimSuffix(d, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, `\ diff cut here: `) || !strings.HasPrefix(lines[len(lines)-2], "+") || len(lines[len(lines)-2]) < 3 {
		t.Errorf("the diff ends with %q", lines[len(lines)-2:])
	}
	if !strings.HasPrefix(d, "--- /dev/null\n+++ version 1\n@@ -0,0 +1,") {
		t.Errorf("the diff starts with %.80q", d)
	}
}
