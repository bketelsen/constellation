package runnerproto_test

import (
	"encoding/json"
	"testing"

	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

func TestEncodeWithIDUsesTheGivenFrameID(t *testing.T) {
	const id = events.Ulid("01JF8Z5Y0Q4M3V7K2N6P9R1T3W")
	raw, err := runnerproto.EncodeWithID(runner.Heartbeat{Leases: []events.Ulid{}}, id)
	if err != nil {
		t.Fatalf("EncodeWithID returned %v", err)
	}
	var frame struct {
		ID events.Ulid `json:"id"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	if frame.ID != id {
		t.Errorf("frame id is %s, want %s", frame.ID, id)
	}
	if _, err := runnerproto.Decode(raw); err != nil {
		t.Errorf("Decode refused the frame: %v", err)
	}
	if _, err := runnerproto.EncodeWithID(runner.Heartbeat{Leases: []events.Ulid{}}, "not-a-ulid"); err == nil {
		t.Error("EncodeWithID accepted an invalid frame id")
	}
}
