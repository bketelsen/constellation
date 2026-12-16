package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"

	"github.com/oklog/ulid/v2"
)

//go:embed changes.sql
var changesSQL string

//go:embed approvals.sql
var approvalsSQL string

//go:embed order.sql
var orderSQL string

// changeAge is how far the time in the id of a change can be from the Hub's. An id is kept for
// longer than it is taken, so none is forgotten and then done again.
const (
	changeAge  = 24 * time.Hour
	changeKept = 3 * changeAge
)

// Errors of a change with an id.
var (
	ErrChangeTime  = errors.New("the id of this change is from more than a day ago or ahead, by the Hub's clock: look what has become of it, and ask anew")
	ErrOtherChange = errors.New("the id of this change was used for another one")
)

// Change is the id that a page gave to something that it asks for. The zero value has none.
type Change struct {
	ID string
	// Request is what is asked for, in any form that is the same when it is asked again.
	Request string
}

// ChangeMade says whether a change was made, and of which delivery or project proposal.
func (s *Store) ChangeMade(ctx context.Context, c Change) (subject string, done bool, err error) {
	return s.changeMade(ctx, s.read, c)
}

func (s *Store) changeMade(ctx context.Context, q rowQuerier, c Change) (subject string, done bool, err error) {
	if c.ID == "" {
		return "", false, nil
	}
	id, err := ulid.ParseStrict(c.ID)
	if err != nil {
		return "", false, err
	}
	var request string
	err = q.QueryRowContext(ctx, "SELECT request, delivery_id FROM changes WHERE id = ?", c.ID).Scan(&request, &subject)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if off := s.clock.Now().Sub(id.Timestamp()).Abs(); off > changeAge {
			return "", false, ErrChangeTime
		}
		return "", false, nil
	case err != nil:
		return "", false, err
	case request != c.Request:
		return "", false, ErrOtherChange
	}
	return subject, true, nil
}

// keepChange stores the id with what it changes, in the same transaction, and removes old ones.
// The column delivery_id has the proposal when that is what changes.
func (s *Store) keepChange(ctx context.Context, tx *tx, c Change, subject string) error {
	if c.ID == "" {
		return nil
	}
	now := s.clock.Now()
	if _, err := tx.ExecContext(ctx, "DELETE FROM changes WHERE at <= ?", now.Add(-changeKept).UnixMilli()); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO changes (id, request, delivery_id, at) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING", c.ID, c.Request, subject, now.UnixMilli())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	return ErrOtherChange // another change came in between
}
