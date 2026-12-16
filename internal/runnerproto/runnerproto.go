// Package runnerproto frames the messages of schema/runner.schema.json for both
// ends of the runner connection, the Hub and the runner's Hub client.
package runnerproto

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

const (
	// Path is where the Hub serves runner connections.
	Path = "/v1/runner"
	// GitAccessPath is where a runner asks for access to the repository of a step.
	GitAccessPath = Path + "/git-access"
	// ChiefPath is where a runner asks for the questions for the chief, and answers them.
	ChiefPath = Path + "/chief"
	// SubprotocolV1 is the first WebSocket subprotocol version.
	SubprotocolV1 = string(runner.SubprotocolConstellationRunnerV1)
	// SubprotocolV2 resends a still-leased offer after a reconnect; its runner
	// ignores a lease.offer for a lease id it already took on that connection.
	SubprotocolV2 = string(runner.SubprotocolConstellationRunnerV2)
	// MaxMessageBytes is the largest message either side sends or reads.
	MaxMessageBytes = 4 << 20
)

// Subprotocols are the versions both ends offer, newest first. The Hub serves
// them in this preference order and a runner offers them all, so a new runner
// falls back to an old v1 Hub.
var Subprotocols = []string{SubprotocolV2, SubprotocolV1}

// ErrTooLarge is returned for a message above MaxMessageBytes.
var ErrTooLarge = errors.New("message too large")

// validID matches the Ulid pattern of schema/events.schema.json.
var validID = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)

// ValidID reports whether id is a ULID that the wire schema accepts.
func ValidID(id events.Ulid) bool { return validID.MatchString(string(id)) }

// tags maps each payload type to its message type.
var tags = func() map[reflect.Type]runner.MessageType {
	m := map[reflect.Type]runner.MessageType{}
	for tag, newData := range runner.DataTypes {
		m[reflect.TypeOf(newData()).Elem()] = runner.MessageType(tag)
	}
	return m
}()

// Encode frames a payload such as runner.LeaseAccept. It checks the frame
// against the schema, so a bad value fails here and not at the other end.
func Encode(data any) ([]byte, error) {
	return EncodeWithID(data, events.Ulid(ulid.Make().String()))
}

// EncodeWithID is Encode with a caller-chosen frame id. Tests that inject a
// clock pass a deterministic id instead of reading the real clock.
func EncodeWithID(data any, id events.Ulid) ([]byte, error) {
	if !ValidID(id) {
		return nil, fmt.Errorf("frame id %q is not a ULID", id)
	}
	tag, ok := tags[reflect.TypeOf(data)]
	if !ok {
		return nil, fmt.Errorf("%T is not a runner message", data)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	frame, err := json.Marshal(runner.Message{Type: tag, ID: id, Data: raw})
	if err != nil {
		return nil, err
	}
	if len(frame) > MaxMessageBytes {
		return nil, fmt.Errorf("%w: %s of %d bytes", ErrTooLarge, tag, len(frame))
	}
	var check runner.Message
	if err := wire.Runner.Decode(frame, &check); err != nil {
		return nil, err
	}
	return frame, nil
}

// Decode validates a frame and returns a pointer to its payload, for example
// *runner.Hello.
func Decode(frame []byte) (any, error) {
	var msg runner.Message
	if err := wire.Runner.Decode(frame, &msg); err != nil {
		return nil, err
	}
	data := runner.DataTypes[string(msg.Type)]()
	if err := wire.Runner.Decode(msg.Data, data); err != nil {
		return nil, err
	}
	return data, nil
}
