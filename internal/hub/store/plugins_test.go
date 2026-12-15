package store_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

func TestPluginApprovals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s := open(t, path)
	for _, p := range []store.Plugin{
		{ID: "guard", Dir: "/old", Manifest: []byte("old")},
		{ID: "chat", Dir: "/chat", Manifest: []byte("id: chat")},
		{ID: "guard", Dir: "/new", Manifest: []byte("id: guard # new\n")},
	} {
		if err := s.ApprovePlugin(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// Another process reads them, such as hubd serve.
	other := open(t, path)
	all, err := other.Plugins(ctx)
	if err != nil || len(all) != 2 || all[0].ID != "chat" || all[1].ID != "guard" {
		t.Fatalf("plugins = %+v, %v", all, err)
	}
	got, err := other.Plugin(ctx, "guard")
	if err != nil || got.Dir != "/new" || string(got.Manifest) != "id: guard # new\n" || got.ApprovedAt.IsZero() {
		t.Errorf("guard = %+v, %v", got, err)
	}
	if err := s.RemovePlugin(ctx, "guard"); err != nil {
		t.Error(err)
	}
	if err := s.RemovePlugin(ctx, "guard"); !errors.Is(err, store.ErrNoPlugin) {
		t.Errorf("removed twice: %v", err)
	}
	if _, err := other.Plugin(ctx, "guard"); !errors.Is(err, store.ErrNoPlugin) {
		t.Errorf("after its removal: %v", err)
	}
}

// A database from before plugins has none approved.
func TestOldDatabaseHasNoPlugins(t *testing.T) {
	if got, err := openOld(t).Plugins(ctx); err != nil || len(got) != 0 {
		t.Errorf("plugins = %v, %v", got, err)
	}
}

// A reader of a few types gets past the events of the others.
func TestEventsOfTypes(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	for range 3 {
		if _, err := appendTo(s, "thread/a"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(ctx, "plugin/x", events.EventTypePluginState, events.PluginState{PluginID: "x", Version: "1", State: events.PluginStateStateReady}); err != nil {
			t.Fatal(err)
		}
	}
	states := []events.EventType{events.EventTypeTaskState}
	for _, tc := range []struct {
		pos   int64
		types []events.EventType
		limit int
		want  []int64
		next  int64
	}{
		{0, states, 2, []int64{1, 3}, 3},
		{3, states, 2, []int64{5}, 6},
		{5, states, 2, nil, 6},
		{6, states, 2, nil, 6},
		{0, nil, 2, nil, 6},
		{1, []events.EventType{events.EventTypeTaskState, events.EventTypePluginState}, 9, []int64{2, 3, 4, 5, 6}, 6},
	} {
		got, next, err := s.EventsOfTypes(ctx, tc.pos, tc.types, tc.limit)
		if err != nil || next != tc.next || len(got) != len(tc.want) {
			t.Errorf("after %d: %v, next %d, %v", tc.pos, got, next, err)
			continue
		}
		for i, e := range got {
			if e.Pos != tc.want[i] {
				t.Errorf("after %d: event %d is at %d, want %d", tc.pos, i, e.Pos, tc.want[i])
			}
		}
	}
}
