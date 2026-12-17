package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// ErrNoToken is returned for a token id or name the store does not have.
var ErrNoToken = errors.New("no such token")

// Kinds of token with a table of their own, because tokens takes only the two that it began with.
const (
	// KindUpdater is the kind of a token that opens only the drain.
	KindUpdater = "updater"
	// KindChief is the kind of the token with which the chief's service operates the Hub.
	KindChief = "chief"
)

var tokenTables = map[string]string{KindUpdater: "updaters", KindChief: "chiefs"}

// The updaters' tokens have a table of their own: tokens takes only clients and runners, and a Hub of
// the version before, which can still run, must not take one of these for a client's.
const updatersSQL = `
CREATE TABLE updaters (
  id         TEXT PRIMARY KEY,
  name       TEXT NOT NULL,
  hash       BLOB NOT NULL, -- SHA-256; the token itself is never stored
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
) STRICT;
CREATE UNIQUE INDEX updaters_name ON updaters (name) WHERE revoked_at IS NULL;`

// The token of the chief's service has one for the same reason.
const chiefsSQL = `
CREATE TABLE chiefs (
  id         TEXT PRIMARY KEY,
  name       TEXT NOT NULL,
  hash       BLOB NOT NULL,
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
) STRICT;
CREATE UNIQUE INDEX chiefs_name ON chiefs (name) WHERE revoked_at IS NULL;
`

// Token is the stored side of a token: its hash, never the token.
type Token struct {
	ID, Kind, Name string
	Hash           []byte
	Revoked        bool
}

// Trust is what the Hub believes about a runner because a person registered it
// so. A runner's hello cannot change it.
type Trust struct {
	Isolation project.RunnerIsolation
	// Owners and Projects are an allow-list; empty allows all.
	Owners, Projects []string
	// MaxSlots lowers what the runner's hello offers; 0 does not.
	MaxSlots int
	// Chief lets it run the chief, which sees text of every project.
	Chief bool
}

// AddToken stores a new token and, for a runner, its trust.
func (s *Store) AddToken(ctx context.Context, t Token, trust *Trust) error {
	return s.tx(ctx, func(tx *tx) error {
		if table, ok := tokenTables[t.Kind]; ok {
			_, err := update(ctx, tx, "INSERT INTO "+table+" (id, name, hash, created_at) VALUES (?, ?, ?, ?)", t.ID, t.Name, t.Hash, s.clock.Now().UnixMilli())
			return err
		}
		_, err := update(ctx, tx, "INSERT INTO tokens (id, kind, name, hash, created_at) VALUES (?, ?, ?, ?, ?)", t.ID, t.Kind, t.Name, t.Hash, s.clock.Now().UnixMilli())
		if err != nil || trust == nil {
			return err
		}
		_, err = update(ctx, tx, "INSERT INTO runners (id, isolation, allow_owners, allow_projects, max_slots) VALUES (?, ?, ?, ?, ?)",
			t.ID, string(trust.Isolation), formatList(trust.Owners), formatList(trust.Projects), trust.MaxSlots)
		if err == nil && trust.Chief {
			_, err = update(ctx, tx, "UPDATE runners SET chief = 1 WHERE id = ?", t.ID)
		}
		return err
	})
}

// Token returns a token by id, also the session of a browser.
func (s *Store) Token(ctx context.Context, id string) (Token, error) {
	t := Token{ID: id}
	err := s.read.QueryRowContext(ctx, `SELECT kind, name, hash, revoked_at IS NOT NULL FROM tokens WHERE id = ?1
		UNION ALL SELECT 'browser', name, hash, revoked_at IS NOT NULL FROM browsers WHERE id = ?1
		UNION ALL SELECT 'updater', name, hash, revoked_at IS NOT NULL FROM updaters WHERE id = ?1
		UNION ALL SELECT 'chief', name, hash, revoked_at IS NOT NULL FROM chiefs WHERE id = ?1`, id).Scan(&t.Kind, &t.Name, &t.Hash, &t.Revoked)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoToken
	}
	return t, err
}

// Revoke ends the token of that kind and name. The name is then free again.
func (s *Store) Revoke(ctx context.Context, kind, name string) error {
	return s.tx(ctx, func(tx *tx) error {
		query := "UPDATE tokens SET revoked_at = ?1 WHERE kind = ?2 AND name = ?3 AND revoked_at IS NULL"
		table := tokenTables[kind]
		if kind == KindBrowser {
			table = "browsers"
		}
		if table != "" {
			query = "UPDATE " + table + " SET revoked_at = ?1 WHERE ?2 <> '' AND name = ?3 AND revoked_at IS NULL"
		}
		ok, err := update(ctx, tx, query, s.clock.Now().UnixMilli(), kind, name)
		if err == nil && !ok {
			err = fmt.Errorf("%w: %s %q", ErrNoToken, kind, name)
		}
		return err
	})
}

// Greet stores what a runner says in its hello and returns its trust.
func (s *Store) Greet(ctx context.Context, hello *runner.Hello) (trust Trust, err error) {
	labels := make([]string, len(hello.Labels))
	for i, l := range hello.Labels {
		labels[i] = string(l)
	}
	err = s.tx(ctx, func(tx *tx) error {
		var owners, projects string
		err := tx.QueryRowContext(ctx, `UPDATE runners SET facts = ?, labels = ?, slots = ?, version = ?, last_seen = ? WHERE id = ?
			RETURNING isolation, allow_owners, allow_projects, max_slots`,
			formatFacts(hello.Facts), formatList(labels), hello.Slots, hello.Version, s.clock.Now().UnixMilli(), string(hello.RunnerID)).
			Scan(&trust.Isolation, &owners, &projects, &trust.MaxSlots)
		if err != nil {
			return err
		}
		if trust.Owners, err = parseList(owners); err != nil {
			return err
		}
		trust.Projects, err = parseList(projects)
		return err
	})
	return trust, err
}
