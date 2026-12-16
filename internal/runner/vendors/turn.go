package vendors

import (
	"encoding/json"
	"math"
	"strconv"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/events"
)

// turn turns what a program prints into events, and keeps how it ended.
type turn struct {
	task   Task
	cancel func(error)
	schema bool

	began    time.Time
	messages int
	spent    events.Usage
	open     []string // calls that have not ended
	calls    map[string]time.Time

	// boxed is set when the program has said that its own sandbox is on.
	boxed bool

	// soFar is the text of the message that is being written.
	soFar string

	// resets is when the limit ends that the program told of last.
	resets time.Time

	// How it ended: with an answer when complete, and otherwise with one of the others.
	complete bool
	answer   string
	failure  string
	limit    *LimitError
	// refused is why the program was stopped, such as an error of Emit: without the whole
	// record, there is no result.
	refused error
}

func newTurn(task Task, cancel func(error)) *turn {
	return &turn{task: task, cancel: cancel, schema: task.Schema != "", calls: map[string]time.Time{}}
}

// stop ends the program.
func (t *turn) stop(err error) {
	if t.refused == nil {
		t.refused = err
	}
	t.cancel(err)
}

func (t *turn) emit(kind events.EventType, data any) {
	raw, err := json.Marshal(data)
	if err == nil {
		err = t.task.Emit(events.Body{TS: t.task.Clock.Now().UTC(), Type: kind, Data: raw})
	}
	if err != nil {
		t.stop(err)
	}
}

func (t *turn) start() {
	t.began = t.task.Clock.Now()
	t.emit(events.EventTypeTurnStarted, events.TurnStarted{AgentID: t.task.AgentID, TaskID: events.Ulid(t.task.ID)})
}

// finish ends the turn. Every call that was asked for ends too, also one that the end of
// the program cut short.
func (t *turn) finish(aborted bool) {
	for len(t.open) > 0 {
		t.toolFinished(t.open[0], false, "the program ended first")
	}
	t.emit(events.EventTypeTurnFinished, events.TurnFinished{Usage: t.spent, DurationMs: t.since(t.began), Aborted: aborted})
}

func (t *turn) message(text, stopReason string) {
	if text != "" {
		t.emit(events.EventTypeMessageCompleted, events.MessageCompleted{MessageID: t.nextID(), Text: text, StopReason: stopReason})
	}
}

func (t *turn) thought(text string) {
	if text != "" {
		t.emit(events.EventTypeThinkingDelta, events.Delta{MessageID: t.nextID(), Delta: text})
	}
}

// nextID names a message. The programs give one name to several.
func (t *turn) nextID() string {
	t.messages++
	return "message-" + strconv.Itoa(t.messages)
}

func (t *turn) toolStarted(id, name string, args json.RawMessage) {
	if _, known := t.calls[id]; known || id == "" {
		return
	}
	if name == "" {
		name = "unknown"
	}
	t.calls[id] = t.task.Clock.Now()
	t.open = append(t.open, id)
	t.emit(events.EventTypeToolStarted, events.ToolStarted{CallID: id, Name: name, Args: clipArgs(args)})
}

func (t *turn) toolFinished(id string, ok bool, output string) {
	for i, name := range t.open {
		if name == id {
			t.open = append(t.open[:i:i], t.open[i+1:]...)
			status := events.ToolFinishedStatusOk
			if !ok {
				status = events.ToolFinishedStatusError
			}
			t.emit(events.EventTypeToolFinished, events.ToolFinished{CallID: id, Status: status, Summary: clip(output, maxSummary), DurationMs: t.since(t.calls[id])})
			return
		}
	}
}

// usage sets what the turn has used. cost is what it would cost without a plan, in
// dollars, when the program says it.
func (t *turn) usage(input, output, cacheRead, cacheWrite int, cost float64) {
	if math.IsNaN(cost) || cost < 0 || cost > 1e9 {
		cost = 0
	}
	u := events.Usage{Input: count(input), Output: count(output), CacheRead: count(cacheRead), CacheWrite: count(cacheWrite), Cost: cost}
	u.TotalTokens = u.Input + u.Output + u.CacheRead + u.CacheWrite
	t.spent = u
}

// count keeps a wrong number from making the event invalid.
func count(n int) int { return min(max(n, 0), 1<<50) }

// limited ends the turn at a limit.
func (t *turn) limited(text string) {
	now := t.task.Clock.Now()
	t.limit = &LimitError{Until: now.Add(unknownLimit), Text: text}
	if t.resets.After(now) {
		t.limit.Until = t.resets
	}
}

func (t *turn) since(at time.Time) int { return int(max(0, t.task.Clock.Now().Sub(at).Milliseconds())) }
