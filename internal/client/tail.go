package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

const (
	// idle is how long a stream may be silent: three of the Hub's keepalives.
	idle = 45 * time.Second
	// The time between attempts doubles from the first to the last.
	firstRetry, lastRetry = time.Second, 30 * time.Second
	// maxLine is an event of the largest size a runner can send, in which JSON
	// escapes can make six bytes of one.
	maxLine = 6*runnerproto.MaxMessageBytes + 1024
)

// ErrNoTask is returned for a task that the Hub does not have.
var ErrNoTask = errors.New("the Hub has no such task")

// permanent is an error that a new connection would only meet again.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

func checkID(id string) error {
	raw, err := json.Marshal(api.TaskCreated{ID: events.Ulid(id)})
	if err != nil {
		return err
	}
	if wire.API.Decode(raw, new(api.TaskCreated)) != nil {
		return errors.New("this is not the id of a task")
	}
	return nil
}

// Tail gives every event of a task to handle, from the first on and each once,
// and returns the state in which the task ended. A lost connection continues
// after the last event that handle got. An error on the first connection ends
// Tail, as does any error that a new connection would not heal.
func (c *Client) Tail(ctx context.Context, task string, handle func(events.Event) error) (events.TaskState, error) {
	if err := checkID(task); err != nil {
		return "", err
	}
	t := tail{c: c, task: task, handle: handle}
	for delay := firstRetry; ; delay = min(2*delay, lastRetry) {
		t.connected = false
		err := t.listen(ctx)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if t.ended != "" {
			return t.ended, nil
		}
		if p, ok := errors.AsType[permanent](err); ok {
			return "", p.error
		}
		if s, ok := errors.AsType[statusError](err); ok && s.status < 500 || !t.started {
			return "", err
		}
		if t.connected {
			delay = firstRetry
		}
		c.notice(fmt.Sprintf("the event stream broke (%v), next attempt in %s", err, delay))
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-c.clock.At(c.clock.Now().Add(delay)):
		}
	}
}

type tail struct {
	c       *Client
	task    string
	handle  func(events.Event) error
	last    string           // id of the last event that handle got
	seq     int              // of the last event of the runner that handle got
	ended   events.TaskState // set by the task's last event
	started bool             // any connection has given something

	connected bool // the current connection has given something
}

// frame is one message of the stream, or a comment without data.
type frame struct{ id, event, data string }

// listen reads one connection until it ends or the task does.
func (t *tail) listen(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	clock := t.c.clock
	heard := clock.Now()
	timer := clock.At(heard.Add(idle))
	frames, failed, last := make(chan frame), make(chan error, 1), t.last
	go func() { failed <- t.read(ctx, last, frames) }()
	for {
		select {
		case f := <-frames:
			heard = clock.Now()
			if err := t.take(f); err != nil || t.ended != "" {
				return err
			}
		case err := <-failed:
			return err
		case <-timer:
			// One timer for all frames: the clock keeps each one until it fires.
			if !clock.Now().Before(heard.Add(idle)) {
				return fmt.Errorf("nothing came for %s", idle)
			}
			timer = clock.At(heard.Add(idle))
		}
	}
}

// take handles one frame.
func (t *tail) take(f frame) error {
	t.started, t.connected = true, true
	switch {
	case f.event == "reset":
		t.last, t.seq = "", 0
		t.c.notice("the Hub does not know the last event, or has removed some after it; the task starts again from its first one")
		return nil
	case f.data == "":
		// The Hub sends all that it has before its first comment.
		if t.last == "" {
			return permanent{ErrNoTask}
		}
		return nil
	}
	var event events.Event
	if err := wire.Events.Decode([]byte(f.data), &event); err != nil {
		return permanent{err}
	}
	if event.Stream == "task/"+t.task {
		// The numbers have no holes but where the Hub has removed something.
		if n := event.Seq - t.seq - 1; n > 0 {
			t.c.notice(fmt.Sprintf("the Hub has removed %d events here, because the work ended long ago", n))
		}
		t.seq = event.Seq
	}
	if err := t.handle(event); err != nil {
		return permanent{err}
	}
	t.last = f.id
	if event.Type != events.EventTypeTaskState {
		return nil
	}
	var change events.TaskStateChange
	if err := wire.Events.Decode(event.Data, &change); err != nil {
		return permanent{err}
	}
	switch change.State {
	case events.TaskStateDone, events.TaskStateFailed, events.TaskStateCancelled:
		t.ended = change.State
	}
	return nil
}

// read connects and sends the frames of the answer until it ends. A frame that
// the connection cut off is not sent, so the next connection gets all of it.
func (t *tail) read(ctx context.Context, last string, frames chan<- frame) error {
	u := t.c.url.JoinPath("v1/events")
	u.RawQuery = url.Values{"stream": {"task/" + t.task, "task-state/" + t.task}}.Encode()
	header := http.Header{"Accept": {"text/event-stream"}}
	if last != "" {
		header.Set("Last-Event-ID", last)
	}
	resp, err := t.c.do(ctx, http.MethodGet, u, nil, header)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // only read
	if kind := resp.Header.Get("Content-Type"); !strings.HasPrefix(kind, "text/event-stream") {
		return permanent{fmt.Errorf("the answer is %q and not an event stream", kind)}
	}
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, maxLine)
	var f frame
	for lines.Scan() {
		field, value, _ := strings.Cut(lines.Text(), ":")
		value = strings.TrimPrefix(value, " ")
		switch {
		case lines.Text() == "":
			select {
			case frames <- f:
			case <-ctx.Done():
				return ctx.Err()
			}
			f = frame{}
		case field == "id":
			f.id = value
		case field == "event":
			f.event = value
		case field == "data":
			f.data = value // the Hub sends JSON, which is one line
		}
	}
	if err := lines.Err(); errors.Is(err, bufio.ErrTooLong) {
		return permanent{err}
	} else if err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
