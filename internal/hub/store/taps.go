package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

//go:embed taps.sql
var tapsSQL string

// maxTaps is how many can wait at a time, so that a chief that was misled cannot bury the owner.
const maxTaps = 20

var (
	// ErrNoTap is returned for one that the store does not have, also because the chief has replaced it.
	ErrNoTap = errors.New("this does not wait any more: the chief has asked for something else instead")
	// ErrTapDecided is returned for a second decision.
	ErrTapDecided = errors.New("this was decided already")
	// ErrManyTaps is returned when too many wait.
	ErrManyTaps = fmt.Errorf("%d requests wait for the owner already", maxTaps)
)

// Tap is what the chief has asked for and only the owner can let happen.
type Tap struct {
	ID         string
	Kind       api.TapKind
	Repo, Base string
	// Pull, Title and Head are of a merge: the pull request, and the only commit that gets merged.
	Pull        int
	Title, Head string
	// UpTo and Seen are of a rule: what the Hub may merge, "" for nothing, and how often the rule had changed.
	UpTo string
	Seen int64
	// Steward and Text are of a notebook: whose it is, and the whole new text, which was made from the version Seen.
	Steward, Text string
	Author        string
	CreatedAt     time.Time
	// Outcome is "" while it waits, and By the browser that decided.
	Outcome, By string
	DecidedAt   time.Time
	changeID    string
}

func taps(ctx context.Context, q querier, where string, args ...any) (all []Tap, err error) {
	rows, err := q.QueryContext(ctx, `SELECT id, kind, repo, base, coalesce(pull, 0), title, coalesce(head, ''), coalesce(up_to, ''), coalesce(seen, 0), coalesce(steward, ''), coalesce(text, ''), author, created_at,
		coalesce(outcome, ''), coalesce(decided_by, ''), decided_at, coalesce(change_id, '') FROM taps `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var t Tap
		var created int64
		var decided sql.NullInt64
		if err := rows.Scan(&t.ID, &t.Kind, &t.Repo, &t.Base, &t.Pull, &t.Title, &t.Head, &t.UpTo, &t.Seen, &t.Steward, &t.Text, &t.Author, &created, &t.Outcome, &t.By, &decided, &t.changeID); err != nil {
			return nil, err
		}
		t.CreatedAt = time.UnixMilli(created).UTC()
		if decided.Valid {
			t.DecidedAt = time.UnixMilli(decided.Int64).UTC()
		}
		all = append(all, t)
	}
	return all, rows.Err()
}

const waitingTaps = "WHERE outcome IS NULL ORDER BY created_at, id"

// Taps returns those that wait, and those that were decided after since, oldest first.
func (s *Store) Taps(ctx context.Context, since time.Time) ([]Tap, error) {
	return taps(ctx, s.read, "WHERE outcome IS NULL OR decided_at > ? ORDER BY created_at, id", since.UnixMilli())
}

// WaitingTaps returns those that wait for the owner, oldest first.
func (s *Store) WaitingTaps(ctx context.Context) ([]Tap, error) {
	return taps(ctx, s.read, waitingTaps)
}

// Tap returns one.
func (s *Store) Tap(ctx context.Context, id string) (Tap, error) { return tap(ctx, s.read, id) }

func tap(ctx context.Context, q querier, id string) (Tap, error) {
	all, err := taps(ctx, q, "WHERE id = ?", id)
	if err != nil || len(all) == 1 {
		return append(all, Tap{})[0], err
	}
	return Tap{}, ErrNoTap
}

// AskTap stores what the chief asks for. It replaces what still waits for the same pull request, branch or notebook,
// unless that is the same. The same request again, by the id of the change, returns what it has made.
func (s *Store) AskTap(ctx context.Context, t Tap, c Change) (asked Tap, err error) {
	err = s.tx(ctx, func(tx *tx) error {
		if id, done, err := s.changeMade(ctx, tx, c); err != nil {
			return err
		} else if done {
			asked, err = tap(ctx, tx, id)
			return err
		}
		waiting, err := taps(ctx, tx, waitingTaps)
		if err != nil {
			return err
		}
		n := len(waiting)
		res, err := tx.ExecContext(ctx, `DELETE FROM taps WHERE outcome IS NULL AND kind = ? AND repo = ? COLLATE NOCASE AND coalesce(pull, 0) = ? AND (kind = 'merge' OR base = ?) AND coalesce(steward, '') = ?
			AND NOT (base = ? AND coalesce(head, '') = ? AND coalesce(up_to, '') = ? AND coalesce(seen, 0) = ? AND coalesce(text, '') = ? AND author = ?)`,
			string(t.Kind), t.Repo, t.Pull, t.Base, t.Steward, t.Base, t.Head, t.UpTo, t.Seen, t.Text, t.Author)
		if err != nil {
			return err
		}
		gone, err := res.RowsAffected()
		if err != nil {
			return err
		}
		same, err := taps(ctx, tx, "WHERE outcome IS NULL AND kind = ? AND repo = ? COLLATE NOCASE AND coalesce(pull, 0) = ? AND (kind = 'merge' OR base = ?) AND coalesce(steward, '') = ?", string(t.Kind), t.Repo, t.Pull, t.Base, t.Steward)
		if err != nil {
			return err
		}
		if len(same) > 0 {
			asked = same[0]
			return s.keepChange(ctx, tx, c, asked.ID)
		}
		if n-int(gone) >= maxTaps {
			return ErrManyTaps
		}
		now := s.clock.Now().UnixMilli()
		asked = t
		asked.ID, asked.CreatedAt = ulid.Make().String(), time.UnixMilli(now).UTC()
		var pull, head, upTo, seen, steward, text any
		switch t.Kind {
		case api.TapKindMerge:
			pull, head = t.Pull, t.Head
		case api.TapKindRule:
			upTo, seen = t.UpTo, t.Seen
		default:
			seen, steward, text = t.Seen, t.Steward, t.Text
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO taps (id, kind, repo, base, pull, title, head, up_to, seen, steward, text, author, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			asked.ID, string(t.Kind), t.Repo, t.Base, pull, t.Title, head, upTo, seen, steward, text, t.Author, now); err != nil {
			return err
		}
		if err := s.keepChange(ctx, tx, c, asked.ID); err != nil {
			return err
		}
		return s.tapChanged(ctx, tx, asked, events.TapStateStateOpen, t.Author)
	})
	return asked, err
}

// TapMayChange says whether one waits. It returns done when this very decision, by the id of the change, was stored before.
func (s *Store) TapMayChange(ctx context.Context, id string, approve bool, changeID string) (t Tap, done bool, err error) {
	return tapMayChange(ctx, s.read, id, approve, changeID)
}

func tapMayChange(ctx context.Context, q querier, id string, approve bool, changeID string) (t Tap, done bool, err error) {
	t, err = tap(ctx, q, id)
	switch {
	case err != nil || t.Outcome == "":
		return t, false, err
	case t.changeID == changeID && (t.Outcome == "done") == approve:
		return t, true, nil
	}
	return t, false, fmt.Errorf("%w: %s by %s", ErrTapDecided, t.Outcome, t.By)
}

// DecideTap stores that the owner has said no, or that what was asked for is done. A notebook gets its text here, so that the decision
// and the text are there together or not at all.
func (s *Store) DecideTap(ctx context.Context, id string, done bool, browser, changeID string) error {
	return s.tx(ctx, func(tx *tx) error {
		t, before, err := tapMayChange(ctx, tx, id, done, changeID)
		if err != nil || before {
			return err
		}
		outcome := events.TapStateStateRejected
		if done {
			outcome = events.TapStateStateDone
			if t.Kind == api.TapKindNotebook {
				if err := s.saveNotebook(ctx, tx, t.Steward, t.Text, t.Seen, browser); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE taps SET outcome = ?, decided_by = ?, decided_at = ?, change_id = ? WHERE id = ?", string(outcome), browser, s.clock.Now().UnixMilli(), changeID, id); err != nil {
			return err
		}
		return s.tapChanged(ctx, tx, t, outcome, browser)
	})
}

func (s *Store) tapChanged(ctx context.Context, tx *tx, t Tap, state events.TapStateState, by string) error {
	data := events.TapState{TapID: events.Ulid(t.ID), Kind: events.TapStateKind(t.Kind), State: state, By: by}
	if t.Repo != "" {
		data.Repo = &t.Repo
	}
	if t.Steward != "" {
		data.Steward = &t.Steward
	}
	if t.Pull > 0 {
		data.Pull = &t.Pull
	}
	_, err := s.append(ctx, tx, "tap/"+t.ID, events.EventTypeTapState, data)
	return err
}
