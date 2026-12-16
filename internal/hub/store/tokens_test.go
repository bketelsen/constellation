package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// The migration keeps the tokens of a database of the version before. The Hub of that version, which
// still runs, goes on with them beside it, and does not take an updater's token for a client's.
func TestUpdatersMigration(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := clock.NewFake(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	path := filepath.Join(t.TempDir(), "hub.db")
	all := migrations
	defer func() { migrations = all }()
	migrations = all[:slices.Index(all, updatersSQL)]
	old, err := Open(ctx, path, now)
	check(err)
	defer old.Close() //nolint:errcheck // the test is over
	migrations = all
	client, machine := Token{ID: "c1", Kind: "client", Name: "box", Hash: []byte("c")}, Token{ID: "r1", Kind: "runner", Name: "box", Hash: []byte("r")}
	check(old.AddToken(ctx, client, nil))
	check(old.AddToken(ctx, machine, &Trust{Isolation: project.RunnerIsolationSandbox}))

	fresh, err := Open(ctx, path, now)
	check(err)
	defer fresh.Close() //nolint:errcheck // the test is over
	check(fresh.AddToken(ctx, Token{ID: "u1", Kind: KindUpdater, Name: "box", Hash: []byte("u")}, nil))
	later := Token{ID: "c2", Kind: "client", Name: "later", Hash: []byte("l")}
	check(old.AddToken(ctx, later, nil)) // the older Hub still writes
	for _, want := range []Token{client, machine, later, {ID: "u1", Kind: KindUpdater, Name: "box", Hash: []byte("u")}} {
		got, err := fresh.Token(ctx, want.ID)
		if err != nil || got.Kind != want.Kind || got.Name != want.Name || string(got.Hash) != string(want.Hash) || got.Revoked {
			t.Errorf("%s is %+v, %v", want.ID, got, err)
		}
	}

	// What the query of the version before reads.
	var n int
	check(old.read.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM tokens WHERE id = 'u1') + (SELECT count(*) FROM browsers WHERE id = 'u1')").Scan(&n))
	if n != 0 {
		t.Error("the older Hub finds the updater's token")
	}

	check(fresh.Revoke(ctx, KindUpdater, "box"))
	for id, want := range map[string]bool{"u1": true, "c1": false, "r1": false} {
		if got, err := fresh.Token(ctx, id); err != nil || got.Revoked != want {
			t.Errorf("%s is revoked: %v, %v", id, got.Revoked, err)
		}
	}
	if err := fresh.Revoke(ctx, KindUpdater, "box"); !errors.Is(err, ErrNoToken) {
		t.Errorf("revoked twice: %v", err)
	}
}
