package hub_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

// stream is a client of the event stream.
type stream struct {
	f     *fixture
	lines chan string // closed at the end
}

// message is one SSE message; a comment has only text.
type message struct {
	id, event, text string
	data            events.Event
}

func (f *fixture) listen(token, lastID, query string) *stream {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f.t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url+"/v1/events?"+query, nil)
	f.ok(err)
	req.Header.Set("Authorization", "Bearer "+token)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := http.DefaultClient.Do(req)
	f.ok(err)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		f.t.Fatalf("status %s, type %s", resp.Status, resp.Header.Get("Content-Type"))
	}
	s := &stream{f: f, lines: make(chan string)}
	go func() {
		defer close(s.lines)
		defer resp.Body.Close() //nolint:errcheck // the test is over
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			select {
			case s.lines <- sc.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	return s
}

func (s *stream) next() (m message, err error) {
	s.f.t.Helper()
	deadline := time.After(patience)
	for {
		select {
		case <-deadline:
			s.f.t.Fatal("no message on the event stream")
		case line, ok := <-s.lines:
			field, value, _ := strings.Cut(line, ": ")
			switch {
			case !ok:
				return m, io.EOF
			case line == "":
				return m, nil
			case strings.HasPrefix(line, ":"):
				m.text = line
			case field == "id" || line == "id:":
				m.id = value
			case field == "event":
				m.event = value
			case field == "data" && m.event == "":
				s.f.ok(wire.Events.Decode([]byte(value), &m.data))
			}
		}
	}
}

func (s *stream) event() events.Event {
	s.f.t.Helper()
	m, err := s.next()
	if err != nil || m.id == "" || m.id != string(m.data.ID) || m.event != "" {
		s.f.t.Fatalf("got %+v, %v, want an event", m, err)
	}
	return m.data
}

func (s *stream) expectEnd() {
	s.f.t.Helper()
	if m, err := s.next(); err != io.EOF {
		s.f.t.Fatalf("got %+v, %v, want the end", m, err)
	}
}

// write appends n events to a stream of the Hub and returns them.
func (f *fixture) write(name string, n int) (out []events.Event) {
	for range n {
		ev, err := f.db.Append(context.Background(), name, events.EventTypeTaskState, events.TaskStateChange{State: events.TaskStateQueued})
		if err != nil {
			f.t.Error(err)
		}
		out = append(out, ev)
	}
	return out
}

func TestStreamResumesAfterEachEvent(t *testing.T) {
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	log := f.write("thread/1", 5)
	for i := -1; i < len(log); i++ { // -1: no Last-Event-ID
		lastID := ""
		if i >= 0 {
			lastID = string(log[i].ID)
		}
		s := f.listen(token, lastID, "")
		for _, want := range log[i+1:] {
			if got := s.event(); got.ID != want.ID || got.Seq != want.Seq {
				t.Fatalf("after event %d: got seq %d, want %d", i, got.Seq, want.Seq)
			}
		}
		live := f.write("thread/1", 1)
		if got := s.event(); got.ID != live[0].ID {
			t.Fatalf("after event %d: live event is %+v", i, got)
		}
		log = append(log, live...)
		if len(log) > 8 {
			break
		}
	}
}

// An id that the log does not have, from another Hub or from the future, must
// not hide events: the client is told to start over and gets all of them.
func TestStreamResetsOnAnUnknownID(t *testing.T) {
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	log := f.write("thread/1", 2)
	for name, id := range map[string]string{"unknown": string(newID()), "future": "7ZZZZZZZZZZZZZZZZZZZZZZZZZ", "malformed": "42"} {
		s := f.listen(token, id, "")
		if m, err := s.next(); err != nil || m.event != "reset" || m.id != "" {
			t.Fatalf("%s: got %+v, %v, want reset", name, m, err)
		}
		for _, want := range log {
			if got := s.event(); got.ID != want.ID {
				t.Fatalf("%s: got %+v, want %+v", name, got, want)
			}
		}
	}
}

func TestStreamFilter(t *testing.T) {
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	f.write("thread/1", 1)
	other := f.write("thread/2", 1)
	f.write("thread/3", 1)
	query := url.Values{"stream": {"thread/1", "thread/3"}}.Encode()
	s := f.listen(token, "", query)
	for _, want := range []string{"thread/1", "thread/3"} {
		if got := s.event(); got.Stream != want {
			t.Fatalf("got an event of %s, want %s", got.Stream, want)
		}
	}
	// Last-Event-ID may be from a stream that the filter leaves out.
	s = f.listen(token, string(other[0].ID), query)
	if got := s.event(); got.Stream != "thread/3" {
		t.Fatalf("got an event of %s, want thread/3", got.Stream)
	}
	f.write("thread/2", 1)
	f.write("thread/1", 1)
	if got := s.event(); got.Stream != "thread/1" || got.Seq != 2 {
		t.Fatalf("got %+v, want thread/1 2", got)
	}
}

// Clients connect, drop and resume while several writers append. Each sees
// every event once, in log order.
func TestStreamWhileEventsAreWritten(t *testing.T) {
	const writers, each, clients = 4, 100, 4
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() { f.write("thread/"+string(rune('a'+w)), each) })
	}
	for c := range clients {
		wg.Go(func() {
			seen := map[string]int{}
			s, lastID := f.listen(token, "", ""), ""
			for n := range writers * each {
				if n%(37+c) == 36 { // the connection breaks, at another place for each client
					s = f.listen(token, lastID, "")
				}
				m, err := s.next()
				if err != nil || m.event != "" {
					t.Errorf("client %d, message %d: %+v, %v", c, n, m, err)
					return
				}
				lastID = m.id
				if seen[m.data.Stream]++; m.data.Seq != seen[m.data.Stream] {
					t.Errorf("client %d: %s has seq %d, want %d", c, m.data.Stream, m.data.Seq, seen[m.data.Stream])
					return
				}
			}
		})
	}
	wg.Wait()
}

// slowClient is a connection that calls onEvent when the write of an event
// begins, so it holds the Hub there as a slow client does.
type slowClient struct {
	*httptest.ResponseRecorder
	events  int
	onEvent func(n int)
}

func (c *slowClient) SetWriteDeadline(time.Time) error { return nil }

func (c *slowClient) Write(p []byte) (int, error) {
	if strings.HasPrefix(string(p), "id: ") {
		c.events++
		c.onEvent(c.events)
	}
	return c.ResponseRecorder.Write(p)
}

// A client is revoked while it reads the third of many queued events: that
// event is the last one, and the stream ends.
func TestRevocationEndsASlowReplay(t *testing.T) {
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	f.write("thread/1", 300) // more than one batch
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	c := &slowClient{ResponseRecorder: httptest.NewRecorder(), onEvent: func(n int) {
		if n == 3 {
			f.ok(f.db.Revoke(t.Context(), auth.Client, "laptop"))
		}
	}}
	f.hub.Handler().ServeHTTP(c, req) // returns when the stream ends
	if c.Code != http.StatusOK || c.events != 3 {
		t.Errorf("status %d, %d events, want 200 and the 3 that were begun before the revocation", c.Code, c.events)
	}
}

func TestStreamKeepalive(t *testing.T) {
	f := start(t, hub.Limits{})
	s := f.listen(f.client("laptop"), "", "")
	// The stream may not wait on the clock yet, so move it until it answers.
	got := make(chan message, 1)
	go func() {
		m, _ := s.next() //nolint:errcheck // the message is empty then
		got <- m
	}()
	for {
		f.clock.Advance(15 * time.Second)
		select {
		case m := <-got:
			if m.text != ": keepalive" {
				t.Errorf("got %+v", m)
			}
			return
		case <-time.After(time.Millisecond):
		}
	}
}

func TestParseLimits(t *testing.T) {
	want := hub.Limits{Global: 4, Owner: 2, Owners: map[string]int{"acme": 3}, Project: 1, Providers: map[string]int{"p": 60}}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := hub.ParseLimits(raw)
	if err != nil || got.Owners["acme"] != 3 || got.Global != 4 || got.Providers["p"] != 60 {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := hub.ParseLimits([]byte(`{"globl": 1}`)); err == nil {
		t.Error("a misspelled limit is no error")
	}
}

// readDatabase returns the raw bytes of the database and its side files.
func readDatabase(t *testing.T, path string) string {
	t.Helper()
	files, err := filepath.Glob(path + "*")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	var all strings.Builder
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(raw)
	}
	return all.String()
}

// eventsStatus returns the status code and text of a request for the event stream.
func (f *fixture) eventsStatus(token, query string) (int, string) {
	f.t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.url+"/v1/events?"+query, nil)
	f.ok(err)
	req.Header.Set("Authorization", "Bearer "+token)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	f.ok(err)
	defer resp.Body.Close() //nolint:errcheck // the test is over
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body) //nolint:errcheck // only for the text
		return resp.StatusCode, string(b)
	}
	return resp.StatusCode, ""
}

// keepalive moves the clock until the stream answers with its next message.
func (s *stream) keepalive() message {
	got := make(chan message, 1)
	go func() {
		m, _ := s.next() //nolint:errcheck // the message is empty then
		got <- m
	}()
	for {
		s.f.clock.Advance(15 * time.Second)
		select {
		case m := <-got:
			return m
		case <-time.After(time.Millisecond):
		}
	}
}

func (s *stream) expectComment(text string) {
	s.f.t.Helper()
	if m, err := s.next(); err != nil || m.text != text || m.id != "" {
		s.f.t.Fatalf("got %+v, %v, want %s", m, err, text)
	}
}

func TestStreamKindFilter(t *testing.T) {
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	f.write("delivery/1", 1)
	f.write("task-state/1", 1)
	f.write("deliveryx/1", 1)
	s := f.listen(token, "", "stream=delivery/*")
	if got := s.event(); got.Stream != "delivery/1" {
		t.Fatalf("got %s", got.Stream)
	}
	// A stream that starts to exist after the connection.
	f.write("task-state/2", 1)
	f.write("delivery/2", 1)
	if got := s.event(); got.Stream != "delivery/2" {
		t.Fatalf("got %s, want delivery/2", got.Stream)
	}
}

// % and _ in a kind are no wildcards: they match only themselves.
func TestStreamKindIsLiteral(t *testing.T) {
	f := start(t, hub.Limits{})
	s := f.listen(f.client("laptop"), "", "stream=a_/*&stream=a%25/*&stream=end/*")
	s.expectComment(": connected")
	f.write("ab/1", 1)
	f.write("a-/1", 1)
	f.write("a/1", 1)
	f.write("abc/1", 1)
	f.write("end/1", 1)
	if got := s.event(); got.Stream != "end/1" {
		t.Fatalf("got %s, want end/1", got.Stream)
	}
}

func TestStreamKindMixedWithName(t *testing.T) {
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	f.write("delivery/1", 1)
	f.write("other/1", 1)
	f.write("thread/1", 1)
	f.write("thread/2", 1)
	s := f.listen(token, "", "stream=thread/2&stream=delivery/*")
	for _, want := range []string{"delivery/1", "thread/2"} {
		if got := s.event(); got.Stream != want {
			t.Fatalf("got %s, want %s", got.Stream, want)
		}
	}
}

func TestStreamFromEnd(t *testing.T) {
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	old := f.write("thread/1", 2)
	s := f.listen(token, "", "from=end")
	s.expectComment(": connected")
	fresh := f.write("thread/1", 1)
	if got := s.event(); got.ID != fresh[0].ID {
		t.Fatalf("got %+v, want the new event", got)
	}
	// An event written right after the comment is sent.
	s = f.listen(token, "", "from=end&stream=thread/*")
	s.expectComment(": connected")
	next := f.write("thread/2", 1)
	if got := s.event(); got.ID != next[0].ID {
		t.Fatalf("got %+v, want %s", got, next[0].ID)
	}
	// Last-Event-ID wins.
	s = f.listen(token, string(old[0].ID), "from=end")
	if got := s.event(); got.ID != old[1].ID {
		t.Fatalf("got %+v, want %s", got, old[1].ID)
	}
}

func TestStreamFromEndOnAnEmptyLog(t *testing.T) {
	f := start(t, hub.Limits{})
	s := f.listen(f.client("laptop"), "", "from=end")
	s.expectComment(": connected")
	ev := f.write("thread/1", 1)
	if got := s.event(); got.ID != ev[0].ID {
		t.Fatalf("got %+v", got)
	}
}

func TestStreamFilterMatchesNothingYet(t *testing.T) {
	f := start(t, hub.Limits{})
	f.write("thread/1", 1)
	s := f.listen(f.client("laptop"), "", "stream=delivery/*")
	s.expectComment(": connected")
	ev := f.write("delivery/9", 1)
	if got := s.event(); got.ID != ev[0].ID {
		t.Fatalf("got %+v", got)
	}
	if m := s.keepalive(); m.text != ": keepalive" {
		t.Fatalf("got %+v", m)
	}
}

func TestStreamBadFilters(t *testing.T) {
	f := start(t, hub.Limits{})
	token := f.client("laptop")
	for _, query := range []string{
		"stream=*", "stream=/*", "stream=a*", "stream=a/*/b", "stream=a/b*", "stream=*/a", "stream=a/b/*",
		"stream=a/**", "stream=ok/1&stream=a/*b", "from=start", "from=", "from=end&from=end",
	} {
		if code, text := f.eventsStatus(token, query); code != http.StatusBadRequest || text == "" {
			t.Errorf("%s: got %d %q, want 400 with a text", query, code, text)
		}
	}
	if code, _ := f.eventsStatus(token, "stream=a/*&stream=b/1&from=end"); code != http.StatusOK {
		t.Errorf("got %d, want 200", code)
	}
}
