package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
)

func TestCheck(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"), clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	issue := func(kind, name string) string {
		t.Helper()
		token, err := "", error(nil)
		switch kind {
		case auth.Client:
			token, err = auth.NewClient(ctx, db, name)
		case auth.Updater:
			token, err = auth.NewUpdater(ctx, db, name)
		default:
			_, token, err = auth.NewRunner(ctx, db, name, store.Trust{Isolation: "sandbox"})
		}
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	client, spare, runner := issue(auth.Client, "laptop"), issue(auth.Client, "phone"), issue(auth.Runner, "a")
	oldClient, oldRunner := issue(auth.Client, "old"), issue(auth.Runner, "old")
	updater, oldUpdater := issue(auth.Updater, "laptop"), issue(auth.Updater, "old")
	for _, kind := range []string{auth.Client, auth.Runner, auth.Updater} {
		if err := db.Revoke(ctx, kind, "old"); err != nil {
			t.Fatal(err)
		}
	}
	issue(auth.Client, "old") // the name is free again, the old token stays dead

	id := func(token string) string { return strings.Split(token, "_")[2] }
	bad, wrongKind := auth.ErrUnauthenticated, auth.ErrWrongKind
	for _, tc := range []struct {
		name, header             string
		runnerError, clientError error
	}{
		{"client token", "Bearer " + client, wrongKind, nil},
		{"runner token", "Bearer " + runner, nil, wrongKind},
		{"updater token", "Bearer " + updater, wrongKind, wrongKind},
		{"missing", "", bad, bad},
		{"empty", "Bearer ", bad, bad},
		{"another scheme", "Basic " + client, bad, bad},
		{"not a token", "Bearer hello", bad, bad},
		{"last character wrong", "Bearer " + client[:len(client)-1] + "!", bad, bad},
		{"cut short", "Bearer " + client[:len(client)-1], bad, bad},
		{"secret of another token", "Bearer " + strings.Replace(spare, id(spare), id(client), 1), bad, bad},
		{"unknown id", "Bearer " + strings.Replace(client, id(client), ulid.Make().String(), 1), bad, bad},
		{"kind changed to runner", "Bearer " + strings.Replace(client, "client", "runner", 1), bad, bad},
		{"updater token as a client's", "Bearer " + strings.Replace(updater, "updater", "client", 1), bad, bad},
		{"revoked updater token", "Bearer " + oldUpdater, bad, bad},
		{"revoked client token", "Bearer " + oldClient, bad, bad},
		{"revoked runner token", "Bearer " + oldRunner, bad, bad},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("Authorization", tc.header)
			for kind, want := range map[string]error{auth.Runner: tc.runnerError, auth.Client: tc.clientError} {
				if _, err := auth.Check(ctx, db, r, kind); !errors.Is(err, want) {
					t.Errorf("as a %s: %v, want %v", kind, err, want)
				}
			}
		})
	}

	// The session of a browser is in a cookie, and an updater's token is none.
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "c", Value: updater})
	if _, err := auth.CheckSession(ctx, db, r, "c"); !errors.Is(err, wrongKind) {
		t.Errorf("an updater's token as a session: %v", err)
	}
	if _, err := auth.NewUpdater(ctx, db, "laptop"); err == nil {
		t.Error("two updaters have one name")
	}

	row, err := db.Token(ctx, id(client))
	if err != nil || strings.Contains(client, string(row.Hash)) || len(row.Hash) != 32 {
		t.Errorf("stored %d bytes for a token, %v; want a SHA-256 hash", len(row.Hash), err)
	}
	if err := auth.Active(ctx, db, id(client)); err != nil {
		t.Error(err)
	}
	if err := auth.Active(ctx, db, id(oldClient)); !errors.Is(err, bad) {
		t.Errorf("a revoked token is active: %v", err)
	}
}

func TestNewRunnerNeedsTrust(t *testing.T) {
	for name, trust := range map[string]store.Trust{"no isolation": {}, "unknown isolation": {Isolation: "vm"}, "negative slots": {Isolation: "host", MaxSlots: -1}} {
		if _, _, err := auth.NewRunner(context.Background(), nil, "a", trust); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
}
