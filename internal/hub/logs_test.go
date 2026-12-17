package hub_test

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/logbuf"
)

// logStream opens GET /v1/logs and returns a function that reads the next data line, "id data".
func (f *fixture) logStream(token, query, lastID string) (next func() string, status int) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f.t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url+"/v1/logs"+query, nil)
	f.ok(err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := http.DefaultClient.Do(req)
	f.ok(err)
	f.t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode
	}
	sc := bufio.NewScanner(resp.Body)
	return func() string {
		id := ""
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "id: "):
				id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				return id + " " + strings.TrimPrefix(line, "data: ")
			}
		}
		f.t.Fatal("the log stream ended")
		return ""
	}, resp.StatusCode
}

func TestLogs(t *testing.T) {
	logs := logbuf.New()
	f := start(t, hub.Limits{Global: 1}, func(c *hub.Config) { c.Logs = logs })
	token := f.client("laptop")
	for i := 1; i <= 5; i++ {
		_, _ = fmt.Fprintf(logs, "line %d\n", i)
	}

	if _, code := f.logStream("", "", ""); code != http.StatusUnauthorized {
		t.Errorf("without a token: status %d", code)
	}
	if _, code := f.logStream(token, "?last=x", ""); code != http.StatusBadRequest {
		t.Errorf("bad last: status %d", code)
	}
	if _, code := f.logStream(token, "?last=1001", ""); code != http.StatusBadRequest {
		t.Errorf("last over the capacity: status %d", code)
	}

	next, _ := f.logStream(token, "?last=2", "")
	g := logs.Generation() + "-"
	for _, want := range []string{g + `4 "line 4"`, g + `5 "line 5"`} {
		if got := next(); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	_, _ = fmt.Fprint(logs, "line 6\n")
	if got := next(); got != g+`6 "line 6"` {
		t.Fatalf("a new line: got %s", got)
	}

	// A client that stopped at 3 gets what it missed, whatever last says.
	again, _ := f.logStream(token, "?last=1", g+"3")
	for _, want := range []string{g + `4 "line 4"`, g + `5 "line 5"`, g + `6 "line 6"`} {
		if got := again(); got != want {
			t.Fatalf("resumed: got %s, want %s", got, want)
		}
	}
}

// With follow=false the answer ends after the lines that are there, also for the chief, whose tool reads it.
func TestLogsOfNow(t *testing.T) {
	logs := logbuf.New()
	f := start(t, hub.Limits{Global: 1}, func(c *hub.Config) { c.Logs = logs })
	token, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	_, _ = fmt.Fprint(logs, "one\ntwo\nthree\n")
	g := logs.Generation()
	if status, body := f.request(http.MethodGet, "/v1/logs?last=2&follow=false", token, ""); status != http.StatusOK ||
		string(body) != ": connected\n\nid: "+g+"-2\ndata: \"two\"\n\nid: "+g+"-3\ndata: \"three\"\n\n" {
		t.Errorf("status %d, %q", status, body)
	}
	for _, query := range []string{"follow=no", "follow=", "follow=false&follow=true"} {
		if status, _ := f.request(http.MethodGet, "/v1/logs?"+query, token, ""); status != http.StatusBadRequest {
			t.Errorf("%s: status %d", query, status)
		}
	}
}

// After a restart the ids begin again. An id of the old log, even one that the new log has reached,
// must not make the Hub skip lines: the client gets a reset and the whole log.
func TestLogsAfterRestart(t *testing.T) {
	old := logbuf.New()
	logs := logbuf.New()
	f := start(t, hub.Limits{Global: 1}, func(c *hub.Config) { c.Logs = logs })
	token := f.client("laptop")
	for i := 1; i <= 5; i++ {
		_, _ = fmt.Fprintf(logs, "new %d\n", i)
	}
	req, err := http.NewRequest(http.MethodGet, f.url+"/v1/logs?last=2", nil)
	f.ok(err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Last-Event-ID", old.Generation()+"-3")
	resp, err := http.DefaultClient.Do(req)
	f.ok(err)
	defer func() { _ = resp.Body.Close() }()
	sc := bufio.NewScanner(resp.Body)
	var seen []string
	for len(seen) < 4 && sc.Scan() {
		if l := sc.Text(); l != "" && !strings.HasPrefix(l, ":") {
			seen = append(seen, l)
		}
	}
	g := logs.Generation()
	want := []string{"id:", "event: reset", "data: {}"}
	if len(seen) < 4 || strings.Join(seen[:3], "|") != strings.Join(want, "|") || seen[3] != "id: "+g+"-4" {
		t.Fatalf("got %q, want a reset and then the last 2 lines", seen)
	}
	if _, code := f.logStream(token, "", "3"); code != http.StatusBadRequest {
		t.Errorf("an id without a generation: status %d", code)
	}
}

// revoker is a response writer that revokes a client when the first line is written to it.
type revoker struct {
	header http.Header
	lines  int
	revoke func()
	end    func() // ends the request when the whole backlog is out
}

func (r *revoker) Header() http.Header              { return r.header }
func (r *revoker) WriteHeader(int)                  {}
func (r *revoker) Flush()                           {}
func (r *revoker) SetWriteDeadline(time.Time) error { return nil }
func (r *revoker) Write(p []byte) (int, error) {
	if strings.HasPrefix(string(p), "id: ") {
		if r.lines++; r.lines == 1 {
			r.revoke()
		}
		if r.lines == logbuf.Capacity {
			r.end()
		}
	}
	return len(p), nil
}

// A token that is revoked while a long backlog goes out gets no more lines.
func TestLogsRevokedDuringBacklog(t *testing.T) {
	logs := logbuf.New()
	f := start(t, hub.Limits{Global: 1}, func(c *hub.Config) { c.Logs = logs })
	token := f.client("laptop")
	for i := 0; i < logbuf.Capacity; i++ {
		_, _ = fmt.Fprintf(logs, "line %d\n", i)
	}
	ctx, end := context.WithCancel(context.Background())
	defer end()
	w := &revoker{header: http.Header{}, end: end, revoke: func() {
		f.ok(f.db.Revoke(context.Background(), auth.Client, "laptop"))
	}}
	req := httptest.NewRequest(http.MethodGet, "/v1/logs?last=1000", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	f.hub.Handler().ServeHTTP(w, req) // returns when the stream ends: a revoked client's does
	if w.lines != 1 {
		t.Errorf("a revoked client got %d lines, want the 1 that was out when it was revoked", w.lines)
	}
}

func TestLogsNotKept(t *testing.T) {
	f := start(t, hub.Limits{Global: 1})
	if _, code := f.logStream(f.client("laptop"), "", ""); code != http.StatusNotFound {
		t.Errorf("a Hub without logs: status %d", code)
	}
}
