package store

import (
	"context"
	"database/sql"
	_ "embed"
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

// kindExpr is the key of the events_kind index: the first name of a stream, with its "/".
const kindExpr = "substr(stream, 1, instr(stream, '/'))"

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
	return ev, insert(ctx, tx, &ev)
}

func lastSeq(ctx context.Context, tx *tx, stream string) (seq int, err error) {
	err = tx.QueryRowContext(ctx, "SELECT coalesce(max(seq), 0) FROM events WHERE stream = ?", stream).Scan(&seq)
	return seq, err
}

func insert(ctx context.Context, tx *tx, ev *events.Event) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO events (id, stream, seq, ts, type, data) VALUES (?, ?, ?, ?, ?, ?)",
		string(ev.ID), ev.Stream, ev.Seq, ev.TS.Format(time.RFC3339Nano), string(ev.Type), string(ev.Data))
	tx.appended = tx.appended || err == nil
	return err
}

// EventsAfter returns up to limit events after a position, in log order, from
// the named streams or, with none, from all. Positions are committed in order,
// so a reader that continues from the last one it saw misses nothing.
func (s *Store) EventsAfter(ctx context.Context, pos int64, streams []string, limit int) ([]Entry, error) {
	where, args := afterWhere(pos, streams)
	return s.entries(ctx, where, args, limit)
}

// afterWhere is the condition of EventsAfter: the filter is part of the query,
// so the database skips the other streams and not the Hub.
func afterWhere(pos int64, streams []string) (string, []any) {
	where, args := "pos > ?", []any{pos}
	var names, ranges []string
	for _, stream := range streams {
		if kind, ok := strings.CutSuffix(stream, "/*"); ok && kind != "" && !strings.Contains(kind, "*") {
			// Every stream that starts with "kind/". LIKE would give % and _ a
			// meaning, so this is an equality on the kinds index, or, for a
			// kind with a "/" in it, a range on the stream index ("0" is the
			// character after "/").
			if !strings.Contains(kind, "/") {
				ranges = append(ranges, kindExpr+" = ?")
				args = append(args, kind+"/")
			} else {
				ranges = append(ranges, "(stream >= ? AND stream < ?)")
				args = append(args, kind+"/", kind+"0")
			}
			continue
		}
		names = append(names, stream)
	}
	if len(names) > 0 {
		ranges = append(ranges, "stream IN (?"+repeat(len(names)-1)+")")
		for _, n := range names {
			args = append(args, n)
		}
	}
	if len(ranges) > 0 {
		where += " AND (" + strings.Join(ranges, " OR ") + ")"
	}
	return where, args
}

// LastPos returns the place of the newest event, 0 for an empty log.
func (s *Store) LastPos(ctx context.Context) (pos int64, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT coalesce(max(pos), 0) FROM events").Scan(&pos)
	return pos, err
}

// repeat returns n more placeholders.
func repeat(n int) string { return strings.Repeat(", ?", n) }

func (s *Store) entries(ctx context.Context, where string, args []any, limit int) ([]Entry, error) {
	rows, err := s.read.QueryContext(ctx, "SELECT pos, id, stream, seq, ts, type, data FROM events WHERE "+where+" ORDER BY pos LIMIT ?", append(args, limit)...)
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

//go:embed names.sql
var namesSQL string

//go:embed kinds.sql
var kindsSQL string
