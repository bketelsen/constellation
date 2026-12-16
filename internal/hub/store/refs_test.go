package store

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
)

// A turn from before the references and the calls of tools is still there with its answer, and has none.
func TestRefsMigration(t *testing.T) {
	now := clock.NewFake(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	path := filepath.Join(t.TempDir(), "hub.db")
	all := migrations
	defer func() { migrations = all }()
	migrations = all[:slices.Index(all, refsSQL)]
	old, err := Open(t.Context(), path, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.write.ExecContext(t.Context(), `INSERT INTO chief_turns (id, at, browser, question, fresh, state, answer, ended_at)
		VALUES ('t', ?1, 'phone', 'What needs me?', 0, 'done', 'Nothing.', ?1)`, now.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	migrations = all
	fresh, err := Open(t.Context(), path, now)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close() //nolint:errcheck // the test is over
	turns, err := fresh.ChiefTurns(t.Context(), 1)
	if err != nil || len(turns) != 1 || turns[0].Answer != "Nothing." || turns[0].Calls != 0 || len(turns[0].Refs.All)+len(turns[0].Refs.NeedsYou) != 0 {
		t.Errorf("%+v, %v", turns, err)
	}
}
