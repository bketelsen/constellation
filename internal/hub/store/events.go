package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

// A runner stamps the events of its task's stream, so the Hub reports the
// task's state on a stream of its own. One writer per stream keeps seq exact.
const (
	taskStream  = "task/"
	stateStream = "task-state/"
)

// TaskStreams returns the streams of a task: the runner's events, and the
// task.state events of the Hub.
func TaskStreams(taskID string) []string { return []string{taskStream + taskID, stateStream + taskID} }

// Entry is an event with its place in the whole log.
type Entry struct {
	Pos   int64
	Event events.Event
}

// Append writes an event of the Hub and stamps its id, seq and ts. The streams
// task/... belong to the runners.
func (s *Store) Append(ctx context.Context, stream string, typ events.EventType, data any) (events.Event, error) {
	var ev events.Event
	if strings.HasPrefix(stream, taskStream) {
		return ev, fmt.Errorf("stream %s: only its runner writes it", stream)
	}
	err := s.tx(ctx, func(tx *tx) (err error) {
		ev, err = s.append(ctx, tx, stream, typ, data)
		return err
	})
	return ev, err
}

func (s *Store) append(ctx context.Context, tx *tx, stream string, typ events.EventType, data any) (events.Event, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return events.Event{}, err
	}
	last, err := lastSeq(ctx, tx, stream)
	if err != nil {
		return events.Event{}, err
	}
	ev := events.Event{ID: events.Ulid(ulid.Make().String()), Seq: last + 1, Stream: stream, TS: s.clock.Now().UTC(), Type: typ, Data: raw}
	// The log holds only events that its readers accept.
	if raw, err = json.Marshal(ev); err != nil {
		return events.Event{}, err
	}
	if err := wire.Events.Decode(raw, &ev); err != nil {
		return events.Event{}, err
	}
	return ev, insert(ctx, tx, &ev, s.clock.Now().UnixMilli())
}

func lastSeq(ctx context.Context, tx *tx, stream string) (seq int, err error) {
	err = tx.QueryRowContext(ctx, "SELECT coalesce(max(seq), 0) FROM events WHERE stream = ?", stream).Scan(&seq)
	return seq, err
}

func insert(ctx context.Context, tx *tx, ev *events.Event, receivedAt int64) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO events (id, stream, seq, ts, type, data, received_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		string(ev.ID), ev.Stream, ev.Seq, ev.TS.Format(time.RFC3339Nano), string(ev.Type), string(ev.Data), receivedAt)
	tx.appended = tx.appended || err == nil
	return err
}

// EventsAfter returns up to limit events after a position, in log order, from
// the named streams or, with none, from all. Positions are committed in order,
// so a reader that continues from the last one it saw misses nothing.
func (s *Store) EventsAfter(ctx context.Context, pos int64, streams []string, limit int) ([]Entry, error) {
	query := "SELECT pos, id, stream, seq, ts, type, data FROM events WHERE pos > ?"
	args := []any{pos}
	if len(streams) > 0 {
		query += " AND stream IN (?" + strings.Repeat(", ?", len(streams)-1) + ")"
		for _, stream := range streams {
			args = append(args, stream)
		}
	}
	rows, err := s.read.QueryContext(ctx, query+" ORDER BY pos LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var out []Entry
	for rows.Next() {
		var e Entry
		var ts, data string
		if err := rows.Scan(&e.Pos, &e.Event.ID, &e.Event.Stream, &e.Event.Seq, &ts, &e.Event.Type, &data); err != nil {
			return nil, err
		}
		if e.Event.TS, err = time.Parse(time.RFC3339Nano, ts); err != nil {
			return nil, err
		}
		e.Event.Data = json.RawMessage(data)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Position returns the place of an event id in the log, and false for an id
// that the log does not have.
func (s *Store) Position(ctx context.Context, id string) (pos int64, ok bool, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT pos FROM events WHERE id = ?", id).Scan(&pos)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return pos, err == nil, err
}

// LastEventID returns the id of the newest event in the log, and false while
// the log is empty.
func (s *Store) LastEventID(ctx context.Context) (id string, ok bool, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT id FROM events ORDER BY pos DESC LIMIT 1").Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}
