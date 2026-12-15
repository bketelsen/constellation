package session

import (
	"encoding/json"
	"regexp"
	"testing"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

const taskID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

// checkStamps checks that a stream's events have the contract's form, ULIDs in
// order, no gap in seq and the task's stream.
func checkStamps(t *testing.T, got []events.Event, firstSeq int) {
	t.Helper()
	ulidForm := regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)
	for i, event := range got {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.Events.Decode(raw, new(events.Event)); err != nil {
			t.Errorf("event %d: %v", i, err)
		}
		if !ulidForm.MatchString(string(event.ID)) {
			t.Errorf("event %d: id %q is not a ULID", i, event.ID)
		}
		if i > 0 && event.ID <= got[i-1].ID {
			t.Errorf("event %d: id %s does not sort after %s", i, event.ID, got[i-1].ID)
		}
		if event.Seq != firstSeq+i {
			t.Errorf("event %d: seq %d, want %d", i, event.Seq, firstSeq+i)
		}
		if event.Stream != "task/"+taskID {
			t.Errorf("event %d: stream %q", i, event.Stream)
		}
	}
}

func TestStamp(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := start
	s := newStamper(taskID, 41, func() time.Time { return clock })
	body := events.Body{TS: start, Type: events.EventTypeTextDelta, Data: json.RawMessage(`{"messageId":"m","delta":"d"}`)}
	var got []events.Event
	// Many in one millisecond, then a clock that goes forward, and back an hour.
	for _, step := range []time.Duration{0, time.Millisecond, time.Second, -time.Hour, time.Millisecond} {
		clock = clock.Add(step)
		for range 100 {
			event, err := s.stamp(body)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, event)
		}
	}
	checkStamps(t, got, 42)
	if got[0].TS != start || got[0].Type != body.Type || string(got[0].Data) != string(body.Data) {
		t.Errorf("stamping changed the body: %+v", got[0])
	}
}
