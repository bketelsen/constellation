package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/events"
)

//go:embed orders.sql
var ordersSQL string

// Errors of an order that the chief makes, and of putting the old one back.
var (
	ErrOrderedBefore = errors.New("this answer has changed the order already, and one answer can do that only once")
	ErrNotMoving     = errors.New("only deliveries that are open and do not wait for the owner have a place in the order")
	ErrNoOrder       = errors.New("the Hub does not have this change of the order")
	ErrOrderStays    = errors.New("the old order cannot come back: the order was changed again since, its deliveries have ended, or it was changed more than a day ago")
)

// ChiefOrder is an order of the work that the chief made.
type ChiefOrder struct {
	TurnID string
	At     time.Time
	// Deliveries are those that it put before all others, in this order.
	Deliveries []string
	// Undo says whether the old order can come back now.
	Undo   bool
	Undone time.Time // zero when it has not come back

	moves []chiefMove
}

// OrderChief puts deliveries before all others, in this order, for a run of the chief. A turn does that
// once: the same order again, such as of a call whose answer was lost, finds it made. changed is false when they come first
// already. goOn is as in SayChief.
func (s *Store) OrderChief(ctx context.Context, runnerID, runID string, ids []string) (changed, goOn bool, err error) {
	err = s.chief(ctx, func(tx *tx, now int64) error {
		t, found, err := chiefRun(ctx, tx, runnerID, runID)
		if err != nil || !found {
			return err
		}
		goOn = true
		switch made, err := chiefOrders(ctx, tx, now, "WHERE turn_id = ?", t.ID); {
		case err != nil:
			return err
		case len(made) > 0 && slices.Equal(made[0].Deliveries, ids):
			changed = true
			return nil
		case len(made) > 0:
			return ErrOrderedBefore
		}
		open, err := places(ctx, tx)
		if err != nil {
			return err
		}
		var moving []string
		for _, d := range open {
			if d.waitsFor != events.DeliveryStateWaitsForOwner {
				moving = append(moving, d.id)
			}
		}
		moves := make([]chiefMove, len(ids))
		for i, id := range ids {
			at := slices.IndexFunc(open, func(p place) bool { return p.id == id })
			if at < 0 || !slices.Contains(moving, id) || slices.Contains(ids[:i], id) {
				return fmt.Errorf("%w: %s has none, or is there twice", ErrNotMoving, id)
			}
			moves[i] = chiefMove{ID: id, Before: open[at].place, After: open[0].place - int64(len(ids)-i)}
		}
		if slices.Equal(moving[:len(ids)], ids) {
			return nil
		}
		for _, m := range moves {
			if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET place = ? WHERE id = ?", m.After, m.ID); err != nil {
				return err
			}
		}
		changed = true
		_, err = tx.ExecContext(ctx, "INSERT INTO chief_orders (turn_id, at, moves) VALUES (?, ?, ?)", t.ID, now, formatMoves(moves))
		return err
	})
	return changed, goOn, err
}

// UndoChiefOrder puts the order back that was there before the chief changed it. Once it is back, the
// same request changes nothing.
func (s *Store) UndoChiefOrder(ctx context.Context, turnID, browser string) (o ChiefOrder, undone bool, err error) {
	err = s.chief(ctx, func(tx *tx, now int64) error {
		made, err := chiefOrders(ctx, tx, now, "WHERE turn_id = ?", turnID)
		switch {
		case err != nil:
			return err
		case len(made) == 0:
			return ErrNoOrder
		case !made[0].Undone.IsZero():
			o = made[0]
			return nil
		case !made[0].Undo:
			return ErrOrderStays
		}
		o = made[0]
		for _, m := range made[0].moves {
			if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET place = ? WHERE id = ?", m.Before, m.ID); err != nil {
				return err
			}
		}
		undone, o.Undo, o.Undone = true, false, time.UnixMilli(now).UTC()
		_, err = tx.ExecContext(ctx, "UPDATE chief_orders SET undone_at = ?, undone_by = ? WHERE turn_id = ?", now, browser, turnID)
		return err
	})
	return o, undone, err
}

// ChiefOrders returns the orders of the last turns, the newest first.
func (s *Store) ChiefOrders(ctx context.Context, turns int) ([]ChiefOrder, error) {
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // a read has nothing to undo
	return chiefOrders(ctx, tx, s.clock.Now().UnixMilli(), "WHERE turn_id IN (SELECT id FROM chief_turns ORDER BY ord DESC LIMIT ?)", turns)
}

func chiefOrders(ctx context.Context, db querier, now int64, where string, args ...any) (all []ChiefOrder, err error) {
	rows, err := db.QueryContext(ctx, "SELECT o.turn_id, o.at, o.moves, o.undone_at FROM chief_orders o JOIN chief_turns t ON t.id = o.turn_id "+where+" ORDER BY t.ord DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var o ChiefOrder
		var at, undone int64
		var moves string
		if err := rows.Scan(&o.TurnID, &at, &moves, &undone); err != nil {
			return nil, err
		}
		if o.moves, err = parseMoves(moves); err != nil {
			return nil, err
		}
		for _, m := range o.moves {
			o.Deliveries = append(o.Deliveries, m.ID)
		}
		o.At = time.UnixMilli(at).UTC()
		if undone != 0 {
			o.Undone = time.UnixMilli(undone).UTC()
		}
		all = append(all, o)
	}
	if err := rows.Err(); err != nil || len(all) == 0 {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	open, err := places(ctx, db)
	for i, o := range all {
		all[i].Undo = o.Undone.IsZero() && now-o.At.UnixMilli() < Day.Milliseconds() && stands(o.moves, open)
	}
	return all, err
}

// stands says whether an order is still the one that the chief made: the deliveries that it moved and
// that are open have their places, and no other one was put before them.
func stands(moves []chiefMove, open []place) bool {
	left := false
	for i, p := range open {
		at := slices.IndexFunc(moves, func(m chiefMove) bool { return m.ID == p.id })
		switch {
		case at < 0 && slices.ContainsFunc(open[i+1:], func(p place) bool {
			return slices.ContainsFunc(moves, func(m chiefMove) bool { return m.ID == p.id })
		}):
			return false
		case at >= 0 && moves[at].After != p.place:
			return false
		case at >= 0:
			left = true
		}
	}
	return left
}

type place struct {
	id       string
	place    int64
	waitsFor events.DeliveryStateWaitsFor
}

// places returns the open deliveries in their order.
func places(ctx context.Context, db querier) (all []place, err error) {
	rows, err := db.QueryContext(ctx, "SELECT id, place, waits_for FROM deliveries WHERE waits_for <> 'nothing' ORDER BY place, ord")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var p place
		if err := rows.Scan(&p.id, &p.place, &p.waitsFor); err != nil {
			return nil, err
		}
		all = append(all, p)
	}
	return all, rows.Err()
}

// DeliveryOfIssue returns the newest delivery of an issue that is open or was started since a time, "" when there is none.
func (s *Store) DeliveryOfIssue(ctx context.Context, project string, issue int, since time.Time) (id string, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT id FROM deliveries WHERE project_id = ? AND issue = ? AND (waits_for <> 'nothing' OR created_at >= ?) ORDER BY ord DESC LIMIT 1",
		project, issue, since.UnixMilli()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return id, err
}
