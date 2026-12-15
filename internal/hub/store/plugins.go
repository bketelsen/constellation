package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/events"
)

// ErrNoPlugin says that the user approved no plugin with the id.
var ErrNoPlugin = errors.New("no approved plugin")

// Plugin is an approval: the user lets the Hub start the plugin of this
// directory, with what this manifest declares.
type Plugin struct {
	ID         string
	Dir        string
	Manifest   []byte // plugin.yaml as the user saw it
	ApprovedAt time.Time
}

// ApprovePlugin stores an approval. It replaces the one of the same id.
func (s *Store) ApprovePlugin(ctx context.Context, p Plugin) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO plugins (id, dir, manifest, approved_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET dir = excluded.dir, manifest = excluded.manifest, approved_at = excluded.approved_at`,
			p.ID, p.Dir, p.Manifest, s.clock.Now().UnixMilli())
		return err
	})
}

// RemovePlugin takes an approval back.
func (s *Store) RemovePlugin(ctx context.Context, id string) error {
	return s.tx(ctx, func(tx *tx) error {
		ok, err := update(ctx, tx, "DELETE FROM plugins WHERE id = ?", id)
		if err == nil && !ok {
			err = fmt.Errorf("%w %s", ErrNoPlugin, id)
		}
		return err
	})
}

// Plugins returns the approvals in the order of their ids.
func (s *Store) Plugins(ctx context.Context) ([]Plugin, error) {
	rows, err := s.read.QueryContext(ctx, "SELECT id, dir, manifest, approved_at FROM plugins ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var out []Plugin
	for rows.Next() {
		p, err := scanPlugin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Plugin returns the approval of an id, or ErrNoPlugin.
func (s *Store) Plugin(ctx context.Context, id string) (Plugin, error) {
	p, err := scanPlugin(s.read.QueryRowContext(ctx, "SELECT id, dir, manifest, approved_at FROM plugins WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		err = fmt.Errorf("%w %s", ErrNoPlugin, id)
	}
	return p, err
}

func scanPlugin(row interface{ Scan(...any) error }) (p Plugin, err error) {
	var at int64
	err = row.Scan(&p.ID, &p.Dir, &p.Manifest, &at)
	p.ApprovedAt = time.UnixMilli(at)
	return p, err
}

// EventsOfTypes returns up to limit events of the types after a position, in log
// order, and the position to go on from, which is past the events of others.
func (s *Store) EventsOfTypes(ctx context.Context, pos int64, types []events.EventType, limit int) ([]Entry, int64, error) {
	end, err := s.End(ctx)
	if err != nil || end <= pos || len(types) == 0 {
		return nil, max(pos, end), err
	}
	args := []any{pos, end}
	for _, typ := range types {
		args = append(args, string(typ))
	}
	out, err := s.entries(ctx, "pos > ? AND pos <= ? AND type IN (?"+repeat(len(types)-1)+")", args, limit)
	if err == nil && len(out) == limit {
		end = out[limit-1].Pos
	}
	return out, end, err
}

// End returns the position of the newest event, or 0.
func (s *Store) End(ctx context.Context) (pos int64, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT coalesce(max(pos), 0) FROM events").Scan(&pos)
	return pos, err
}
