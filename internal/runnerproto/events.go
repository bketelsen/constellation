package runnerproto

import "github.com/bketelsen/constellation/pkg/schema/events"

// RunnerMayWrite says whether a runner may write an event of this type. The
// Hub's store and the runner's Hub client both ask it. Every other type is
// refused, also one that the schema gets later: add a type here in the change
// that makes a runner produce it, and never one that the Hub writes.
func RunnerMayWrite(t events.EventType) bool {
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
