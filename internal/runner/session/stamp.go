package session

import (
	"crypto/rand"
	"fmt"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/pkg/schema/events"
)

// stamper turns the event bodies of one stream into events: it adds the id,
// the position and the stream. It is not safe for concurrent use.
type stamper struct {
	stream  string
	seq     int
	now     func() time.Time
	last    uint64 // the newest id's time in milliseconds
	entropy *ulid.MonotonicEntropy
}

func newStamper(taskID string, lastSeq int, now func() time.Time) *stamper {
	return &stamper{stream: "task/" + taskID, seq: lastSeq, now: now, entropy: ulid.Monotonic(rand.Reader, 0)}
}

// stamp gives each event an id that sorts after the one before it, also
// within a millisecond and when the clock goes back.
func (s *stamper) stamp(body events.Body) (events.Event, error) {
	s.last = max(s.last, ulid.Timestamp(s.now()))
	id, err := ulid.New(s.last, s.entropy)
	if err != nil {
		return events.Event{}, fmt.Errorf("new event id: %w", err)
	}
	s.seq++
	return events.Event{
		ID: events.Ulid(id.String()), Seq: s.seq, Stream: s.stream,
		TS: body.TS, Type: body.Type, Data: body.Data,
	}, nil
}
