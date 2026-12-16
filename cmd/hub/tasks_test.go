package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	otherID = "01JF8Z5Y0Q4M3V7K2N6P9R1T3C"
	queued  = `{"id":"` + taskID + `","state":"queued","project":"web","createdAt":"2026-12-15T10:00:00Z","reason":"no\n[done] \u001b[2J","cancelling":false}`
	running = `{"id":"` + otherID + `","state":"running","project":"api","createdAt":"2026-12-15T11:59:50Z","cancelling":true}`
)

func TestTaskCommands(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = time.Now })
	for name, tc := range map[string]struct {
		args     []string
		status   int
		answer   string
		requests string
		code     int
		stdout   string
		stderr   string
	}{
		"list": {args: []string{"list"}, answer: `{"tasks":[` + queued + `,` + running + `]}`, requests: "GET /v1/tasks",
			stdout: taskID + "  queued  web  2 h ago\n  no [done] \\u001b[2J\n" + otherID + "  running, cancelling  api  just now\n"},
		"nothing to list":      {args: []string{"list"}, answer: `{"tasks":[]}`, requests: "GET /v1/tasks", stdout: "no tasks that have not ended\n"},
		"cancel":               {args: []string{"cancel", taskID}, answer: strings.Replace(queued, `"queued"`, `"cancelled"`, 1), requests: "POST /v1/tasks/" + taskID + "/cancel", stdout: taskID + ": cancelled\n"},
		"cancel a running one": {args: []string{"cancel", otherID}, answer: running, requests: "POST /v1/tasks/" + otherID + "/cancel", stdout: otherID + ": running, cancelling\n"},
		"an ended task":        {args: []string{"cancel", taskID}, status: 409, answer: "the task has already ended", requests: "POST /v1/tasks/" + taskID + "/cancel", code: exitError, stderr: "409: the task has already ended"},
		"an unknown task":      {args: []string{"cancel", taskID}, status: 404, answer: "the Hub does not have this task", requests: "POST /v1/tasks/" + taskID + "/cancel", code: exitError, stderr: "404: the Hub does not have this task"},
		"a step of a delivery": {args: []string{"cancel", taskID}, status: 409, answer: "this task is a step of a delivery: use hub delivery cancel", requests: "POST /v1/tasks/" + taskID + "/cancel", code: exitError, stderr: "use hub delivery cancel"},
	} {
		t.Run(name, func(t *testing.T) {
			requests := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				requests += r.Method + " " + r.URL.Path
				if tc.status != 0 {
					http.Error(w, tc.answer, tc.status)
					return
				}
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer srv.Close()
			code, stdout, stderr := hub(t, srv.URL, "", append([]string{"task"}, tc.args...)...)
			if code != tc.code || stdout != tc.stdout || !strings.Contains(stderr, tc.stderr) || requests != tc.requests {
				t.Errorf("exit code %d, %q, %q\nwant %d, %q, %q, requests %q, got %q", code, stdout, stderr, tc.code, tc.stdout, tc.stderr, tc.requests, requests)
			}
		})
	}

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request went out") }))
	defer srv.Close()
	for _, args := range [][]string{{"task", "cancel"}, {"task", "list", taskID}, {"task", "cancel", taskID, "more"}} {
		if code, stdout, _ := hub(t, srv.URL, "", args...); code != exitUsage || stdout != "" {
			t.Errorf("%q: exit code %d, %q", args, code, stdout)
		}
	}
}
