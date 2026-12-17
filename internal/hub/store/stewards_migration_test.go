package store

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
)

// The migration makes the table of the taps anew. What waited and what was decided stay as they were.
func TestStewardsMigration(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := clock.NewFake(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	path := filepath.Join(t.TempDir(), "hub.db")
	all := migrations
	defer func() { migrations = all }()
	migrations = all[:slices.Index(all, stewardsSQL)]
	old, err := Open(t.Context(), path, now)
	check(err)
	for _, row := range []string{
		`('a', 'merge', 'acme/web', 'main', 12, 'fix: x', 'abc', NULL, NULL, 'chief', 5, NULL, NULL, NULL, NULL)`,
		`('b', 'rule', 'acme/web', 'main', NULL, '', NULL, '', 3, 'chief', 6, 'done', 'phone', 7, 'c')`,
	} {
		_, err := old.write.ExecContext(t.Context(), "INSERT INTO taps (id, kind, repo, base, pull, title, head, up_to, seen, author, created_at, outcome, decided_by, decided_at, change_id) VALUES "+row)
		check(err)
	}
	check(old.Close())
	migrations = all
	db, err := Open(t.Context(), path, now)
	check(err)
	defer db.Close() //nolint:errcheck // the test is over
	got, err := db.Taps(t.Context(), time.Time{})
	check(err)
	want := []Tap{
		{ID: "a", Kind: "merge", Repo: "acme/web", Base: "main", Pull: 12, Title: "fix: x", Head: "abc", Author: "chief", CreatedAt: time.UnixMilli(5).UTC()},
		{ID: "b", Kind: "rule", Repo: "acme/web", Base: "main", Seen: 3, Author: "chief", CreatedAt: time.UnixMilli(6).UTC(), Outcome: "done", By: "phone", DecidedAt: time.UnixMilli(7).UTC(), changeID: "c"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	for what, query := range map[string]string{
		"change what was asked for": "UPDATE taps SET head = 'other' WHERE id = 'a'",
		"decide twice":              "UPDATE taps SET decided_by = 'x' WHERE id = 'b'",
		"remove a decision":         "DELETE FROM taps WHERE id = 'b'",
		"ask for the same twice":    "INSERT INTO taps (id, kind, repo, base, pull, title, head, author, created_at) VALUES ('d', 'merge', 'Acme/Web', 'next', 12, '', 'x', 'chief', 8)",
	} {
		if _, err := db.write.ExecContext(t.Context(), query); err == nil {
			t.Errorf("the database lets somebody %s", what)
		}
	}
}
