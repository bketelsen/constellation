package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

const (
	token  = "cst_client_01JF8Z5Y0Q4M3V7K2N6P9R1T3W_secret"
	taskID = "01JF8Z5Y0Q4M3V7K2N6P9R1T3X"
)

// steps is a fake clock that goes to the end of each wait between attempts at
// once. Only the test takes it as far as the idle limit.
type steps struct {
	*clock.Fake
	waits []time.Duration
}

func (s *steps) At(t time.Time) <-chan time.Time {
	if d := t.Sub(s.Now()); d < idle {
		s.waits = append(s.waits, d)
		s.Advance(d)
	}
	return s.Fake.At(t)
}

// event is the nth event of the task as the Hub sends it.
func event(n int, typ, data string) string {
	return fmt.Sprintf("id: %s\ndata: {\"id\":%[1]q,\"seq\":%d,\"stream\":\"task/%s\",\"ts\":\"2026-01-01T00:00:00Z\",\"type\":%q,\"data\":%s}\n\n", ulid(n), n, taskID, typ, data)
}

func ulid(n int) string            { return fmt.Sprintf("%026d", n) }
func delta(n int) string           { return event(n, "text.delta", `{"messageId":"m","delta":"x"}`) }
func state(n int, s string) string { return event(n, "task.state", `{"state":"`+s+`"}`) }

const keepalive = ": keepalive\n\n"

func TestTail(t *testing.T) {
	const (
		hangs  = "hangs"  // the stream stays open and silent
		unseen = "unseen" // no request may come
	)
	for name, tc := range map[string]struct {
		answers []string // one for each connection: a status, or what the stream has
		lastIDs []string // that the client sends
		got     []int    // the events that it hands on
		state   events.TaskState
		err     string
		waits   []time.Duration
	}{
		"done": {answers: []string{state(1, "queued") + keepalive + delta(2) + state(3, "done") + delta(4), unseen},
			lastIDs: []string{""}, got: []int{1, 2, 3}, state: "done"},
		"failed":    {answers: []string{state(1, "failed")}, lastIDs: []string{""}, got: []int{1}, state: "failed"},
		"cancelled": {answers: []string{state(1, "cancelled")}, lastIDs: []string{""}, got: []int{1}, state: "cancelled"},
		// The third event is cut off twice, once before the empty line that ends it.
		"a lost connection": {answers: []string{delta(1) + delta(2) + delta(3)[:60], strings.TrimSuffix(delta(3), "\n"), "503", delta(3) + state(4, "done")},
			lastIDs: []string{"", ulid(2), ulid(2), ulid(2)}, got: []int{1, 2, 3, 4}, state: "done",
			waits: []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
		"a silent connection": {answers: []string{delta(1) + hangs, state(2, "done")}, lastIDs: []string{"", ulid(1)}, got: []int{1, 2}, state: "done", waits: []time.Duration{time.Second}},
		"a long loss": {answers: []string{delta(1), "502", "502", "502", "502", "502", "502", keepalive, state(2, "done")},
			lastIDs: append([]string{""}, slices.Repeat([]string{ulid(1)}, 8)...), got: []int{1, 2}, state: "done",
			waits: []time.Duration{1e9, 2e9, 4e9, 8e9, 16e9, 30e9, 30e9, 1e9}},
		"another database":                  {answers: []string{delta(1), "id:\nevent: reset\ndata: {}\n\n" + delta(5) + state(6, "done")}, lastIDs: []string{"", ulid(1)}, got: []int{1, 5, 6}, state: "done", waits: []time.Duration{time.Second}},
		"another database without the task": {answers: []string{delta(1), "id:\nevent: reset\ndata: {}\n\n" + keepalive, unseen}, lastIDs: []string{"", ulid(1)}, got: []int{1}, err: ErrNoTask.Error(), waits: []time.Duration{time.Second}},
		"no such task":                      {answers: []string{keepalive, unseen}, lastIDs: []string{""}, err: ErrNoTask.Error()},
		"not up":                            {answers: []string{"503", unseen}, lastIDs: []string{""}, err: "the Hub answered 503: no"},
		"token revoked":                     {answers: []string{delta(1), "401", unseen}, lastIDs: []string{"", ulid(1)}, got: []int{1}, err: "the Hub answered 401: no", waits: []time.Duration{time.Second}},
		"redirect":                          {answers: []string{"307", unseen}, lastIDs: []string{""}, err: "the Hub answered 307: no"},
		"not an event":                      {answers: []string{"data: {}\n\n", unseen}, lastIDs: []string{""}, err: "wire: events"},
	} {
		t.Run(name, func(t *testing.T) {
			now := &steps{Fake: clock.NewFake(time.Unix(0, 0))}
			var lastIDs []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if len(lastIDs) == len(tc.answers) {
					t.Error("one connection too many")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				answer := tc.answers[len(lastIDs)]
				lastIDs = append(lastIDs, r.Header.Get("Last-Event-ID"))
				if got := r.URL.Query()["stream"]; r.URL.Path != "/v1/events" || !slices.Equal(got, []string{"task/" + taskID, "task-state/" + taskID}) || r.Header.Get("Authorization") != "Bearer "+token {
					t.Errorf("the request is %s, %v", r.URL, r.Header)
				}
				if answer == unseen {
					t.Error("the client connected again")
				}
				var status int
				if n, _ := fmt.Sscanf(answer, "%d", &status); n == 1 {
					w.Header().Set("Location", "/elsewhere")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, "no\n")
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				text, silent := strings.CutSuffix(answer, hangs)
				_, _ = io.WriteString(w, text)
				if silent {
					_ = http.NewResponseController(w).Flush()
					<-r.Context().Done()
				}
			}))
			defer srv.Close()
			c, err := New(srv.URL, token, now, func(string) {})
			if err != nil {
				t.Fatal(err)
			}
			var got []int
			end, err := c.Tail(t.Context(), taskID, func(e events.Event) error {
				if got = append(got, e.Seq); strings.HasSuffix(tc.answers[0], hangs) && len(got) == 1 {
					now.Advance(idle)
				}
				return nil
			})
			if end != tc.state || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("Tail returned %q, %v, want %q, %q", end, err, tc.state, tc.err)
			}
			if !slices.Equal(got, tc.got) || !slices.Equal(now.waits, tc.waits) || !slices.Equal(lastIDs, tc.lastIDs) {
				t.Errorf("events %v, want %v; waits %v, want %v; Last-Event-IDs %v, want %v", got, tc.got, now.waits, tc.waits, lastIDs, tc.lastIDs)
			}
		})
	}
}

// A hole in the numbers of the task's own stream is what the Hub has removed, and the user hears of it.
func TestTailSaysWhatIsMissing(t *testing.T) {
	hub := func(n int) string { return strings.Replace(state(n, "done"), "task/", "task-state/", 1) }
	for name, tc := range map[string]struct {
		answer string
		want   []string
	}{
		"nothing":       {delta(1) + delta(2) + hub(5), nil},
		"in the middle": {delta(1) + delta(7) + delta(8) + hub(5), []string{"the Hub has removed 5 events here, because the work ended long ago"}},
		"at the start":  {delta(3) + hub(5), []string{"the Hub has removed 2 events here, because the work ended long ago"}},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, tc.answer)
		}))
		var got []string
		c, err := New(srv.URL, token, clock.NewFake(time.Unix(0, 0)), func(line string) { got = append(got, line) })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Tail(t.Context(), taskID, func(events.Event) error { return nil }); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: said %q, %v, want %q", name, got, err, tc.want)
		}
		srv.Close()
	}
}

func TestTailStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, delta(1))
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c, err := New(srv.URL, token, clock.NewFake(time.Unix(0, 0)), func(text string) { t.Error(text) })
	if err != nil {
		t.Fatal(err)
	}
	full := errors.New("disk full")
	if _, err := c.Tail(t.Context(), taskID, func(events.Event) error { return full }); err != full {
		t.Errorf("Tail returned %v, want the handler's error", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := c.Tail(ctx, taskID, func(events.Event) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("Tail returned %v, want the end of its context", err)
	}
	if _, err := c.Tail(t.Context(), "1&stream=task/2", nil); err == nil {
		t.Error("a text that is no id went to the Hub")
	}
}

func TestNew(t *testing.T) {
	for address, tokens := range map[string]map[string]bool{
		"https://hub.example":   {token: true, "": false, "secret": false, strings.Replace(token, "client", "runner", 1): false},
		"http://127.0.0.1:8484": {token: true}, "ws://localhost": {token: true}, "wss://hub.example": {token: true},
		"http://hub.example": {token: false}, "hub.example": {token: false}, "": {token: false},
	} {
		for token, ok := range tokens {
			c, err := New(address, token, clock.Real{}, nil)
			if (err == nil) != ok {
				t.Errorf("New(%q, %q) returned %v, want ok %v", address, token, err, ok)
			}
			if err != nil && token != "" && strings.Contains(err.Error(), token) {
				t.Errorf("the error has the token: %v", err)
			}
			if err == nil && !strings.HasPrefix(c.url.String(), "http") {
				t.Errorf("the URL for HTTP is %s", c.url)
			}
		}
	}
}

// An answer that the contract forbids, or that never ends, is an error.
func TestAnswers(t *testing.T) {
	var answer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if want := "/v1/projects/a%2F..%2Fb?version=2"; r.Method == http.MethodGet && r.URL.String() != want {
			t.Errorf("the request is %s, want %s", r.URL, want)
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	c, err := New(srv.URL, token, clock.Real{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, answer = range []string{"", "{}", `{"id":"x"}`, strings.Repeat(" ", maxAnswer) + "{}"} {
		if id, err := c.NewTask(t.Context(), api.NewTask{}); err == nil {
			t.Errorf("a task with id %q from %.20q", id, answer)
		}
		if v, err := c.Project(t.Context(), "a/../b", 2); err == nil {
			t.Errorf("a project %v from %.20q", v, answer)
		}
		if v, _, _, err := c.ApplyProject(t.Context(), []byte("{}"), ""); err == nil {
			t.Errorf("a version %v from %.20q", v, answer)
		}
	}
}
