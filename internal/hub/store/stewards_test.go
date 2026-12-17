package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

// The text of a tap and its decision are there together or not at all, so a Hub that stops between them leaves no card that can be
// rejected after it was done.
func TestANotebookAndItsTap(t *testing.T) {
	now := clock.NewFake(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "hub.db"), now)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	if err := db.SaveSteward(t.Context(), "apps", false, nil, nil, "chief", Change{}); err != nil {
		t.Fatal(err)
	}
	tap, err := db.AskTap(t.Context(), Tap{Kind: api.TapKindNotebook, Steward: "apps", Text: "Small.", Author: "chief"}, Change{})
	if err != nil {
		t.Fatal(err)
	}
	look := func(version int64, outcome string) {
		t.Helper()
		s, err := db.Steward(t.Context(), "apps")
		if err != nil || s.Notebook.Version != version {
			t.Errorf("the notebook has version %d, want %d: %v", s.Notebook.Version, version, err)
		}
		if got, err := db.Tap(t.Context(), tap.ID); err != nil || string(got.Outcome) != outcome {
			t.Errorf("the tap is %q, want %q: %v", got.Outcome, outcome, err)
		}
	}
	if _, err := db.write.ExecContext(t.Context(), "CREATE TRIGGER stop BEFORE UPDATE ON taps BEGIN SELECT RAISE(ABORT, 'the Hub stops'); END"); err != nil {
		t.Fatal(err)
	}
	if err := db.DecideTap(t.Context(), tap.ID, true, "phone", "c"); err == nil {
		t.Error("nothing has stopped it")
	}
	look(0, "")
	if _, err := db.write.ExecContext(t.Context(), "DROP TRIGGER stop"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.DecideTap(t.Context(), tap.ID, true, "phone", "c"); err != nil {
			t.Error(err)
		}
	}
	look(1, "done")
	if err := db.DecideTap(t.Context(), tap.ID, false, "laptop", "d"); !errors.Is(err, ErrTapDecided) {
		t.Errorf("put away after it was done: %v", err)
	}
}
