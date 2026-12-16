package hub_test

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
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
		fmt.Fprintf(logs, "line %d\n", i)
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
	for _, want := range []string{`4 "line 4"`, `5 "line 5"`} {
		if got := next(); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	fmt.Fprint(logs, "line 6\n")
	if got := next(); got != `6 "line 6"` {
		t.Fatalf("a new line: got %s", got)
	}

	// A client that stopped at 3 gets what it missed, whatever last says.
	again, _ := f.logStream(token, "?last=1", "3")
	for _, want := range []string{`4 "line 4"`, `5 "line 5"`, `6 "line 6"`} {
		if got := again(); got != want {
			t.Fatalf("resumed: got %s, want %s", got, want)
		}
	}
}

func TestLogsNotKept(t *testing.T) {
	f := start(t, hub.Limits{Global: 1})
	if _, code := f.logStream(f.client("laptop"), "", ""); code != http.StatusNotFound {
		t.Errorf("a Hub without logs: status %d", code)
	}
}
