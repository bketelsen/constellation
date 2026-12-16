package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	_ "embed"
	"errors"
	"time"
)

//go:embed browsers.sql
var browsersSQL string

// KindBrowser is the kind of the token that a paired browser has as its session.
const KindBrowser = "browser"

// AddPairing stores the code for a browser of that name, which works until a time.
func (s *Store) AddPairing(ctx context.Context, id, name string, hash []byte, until time.Time) error {
	return s.tx(ctx, func(tx *tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM pairings WHERE expires_at <= ?", s.clock.Now().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO pairings (id, name, hash, expires_at) VALUES (?, ?, ?, ?)", id, name, hash, until.UnixMilli())
		return err
	})
}

// Pair trades a code for a session, once, and returns the name that the code was made for. The
// session that a browser of this name had before ends. ErrNoToken says that the code is wrong,
// used or too old.
func (s *Store) Pair(ctx context.Context, id string, hash []byte, session Token) (name string, err error) {
	err = s.tx(ctx, func(tx *tx) error {
		now := s.clock.Now().UnixMilli()
		var want []byte
		err := tx.QueryRowContext(ctx, "SELECT name, hash FROM pairings WHERE id = ? AND expires_at > ?", id, now).Scan(&name, &want)
		if errors.Is(err, sql.ErrNoRows) || err == nil && subtle.ConstantTimeCompare(want, hash) != 1 {
			return ErrNoToken
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM pairings WHERE id = ?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE browsers SET revoked_at = ? WHERE name = ? AND revoked_at IS NULL", now, name); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO browsers (id, name, hash, created_at) VALUES (?, ?, ?, ?)", session.ID, name, session.Hash, now)
		return err
	})
	return name, err
}

// SetAddresses keeps where a browser reaches the Hub, such as http://localhost:8484. An empty
// one for the tailnet says that there is none.
func (s *Store) SetAddresses(ctx context.Context, local, tailnet string) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO addresses (id, local, tailnet) VALUES (1, ?, ?)
			ON CONFLICT (id) DO UPDATE SET local = excluded.local, tailnet = excluded.tailnet`, local, tailnet)
		return err
	})
}

// Addresses returns where a browser reaches the Hub. Both are empty when it has never run.
func (s *Store) Addresses(ctx context.Context) (local, tailnet string, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT local, tailnet FROM addresses").Scan(&local, &tailnet)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return local, tailnet, err
}
