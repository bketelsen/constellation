package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"
)

//go:embed drain.sql
var drainSQL string

// The length of a drain that has no length of its own, and the longest one.
const (
	DefaultDrain = time.Hour
	MaxDrain     = 24 * time.Hour
)

// Drain is a drain that is on: the Hub leases no task to a runner until Until.
type Drain struct {
	Reason       string
	Since, Until time.Time
}

// On says whether a drain that was read is on, that is whether it exists and its time has
// not come.
func (d Drain) On(now time.Time) bool { return !d.Until.IsZero() && now.Before(d.Until) }

// StartDrain starts a drain of the given length, 0 for DefaultDrain, and replaces the one
// that is on.
func (s *Store) StartDrain(ctx context.Context, reason string, length time.Duration) (Drain, error) {
	if length == 0 {
		length = DefaultDrain
	}
	if length < 0 || length > MaxDrain {
		return Drain{}, errors.New("a drain lasts at most 24 hours")
	}
	now := s.clock.Now()
	d := Drain{Reason: reason, Since: now.UTC(), Until: now.Add(length).UTC()}
	err := s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO drain (id, reason, since, until) VALUES (1, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET reason = excluded.reason, since = excluded.since, until = excluded.until`,
			d.Reason, d.Since.UnixMilli(), d.Until.UnixMilli())
		return err
	})
	return d, err
}

// EndDrain ends the drain, if one is on.
func (s *Store) EndDrain(ctx context.Context) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM drain")
		return err
	})
}

// Drain returns the drain that is on, and false without one.
func (s *Store) Drain(ctx context.Context) (Drain, bool, error) {
	return drain(ctx, s.read, s.clock.Now())
}

// rowQuerier reads one row, in a transaction or not.
type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// drain reads the drain and says whether it is on at the time now.
func drain(ctx context.Context, q rowQuerier, now time.Time) (Drain, bool, error) {
	var d Drain
	var since, until int64
	err := q.QueryRowContext(ctx, "SELECT reason, since, until FROM drain WHERE id = 1").Scan(&d.Reason, &since, &until)
	if errors.Is(err, sql.ErrNoRows) {
		return Drain{}, false, nil
	}
	if err != nil {
		return Drain{}, false, err
	}
	d.Since, d.Until = time.UnixMilli(since).UTC(), time.UnixMilli(until).UTC()
	return d, d.On(now), nil
}

// Running is the number of tasks that hold a lease.
func (s *Store) Running(ctx context.Context) (int, error) { return running(ctx, s.read) }

func running(ctx context.Context, q rowQuerier) (n int, err error) {
	err = q.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE lease_until IS NOT NULL").Scan(&n)
	return n, err
}
