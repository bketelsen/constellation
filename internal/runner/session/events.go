package session

import "github.com/bketelsen/constellation/pkg/schema/events"

// SidecarMayEmit says whether the sidecar may emit an event of this type. The
// session asks before it hands an event on. Every other type is refused, also
// one that the schema gets later: add a type here in the change that makes the
// sidecar emit it, and never one that the Hub or the runner writes itself.
func SidecarMayEmit(t events.EventType) bool {
	switch t {
	case events.EventTypeTurnStarted, events.EventTypeTurnFinished: // the agent's turns
		return true
	case events.EventTypeTextDelta, events.EventTypeThinkingDelta, events.EventTypeMessageCompleted: // the model's output
		return true
	case events.EventTypeToolStarted, events.EventTypeToolOutput, events.EventTypeToolFinished: // the agent's tool calls
		return true
	}
	return false
}
