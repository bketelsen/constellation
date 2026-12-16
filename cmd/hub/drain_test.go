package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	drainOn  = `{"on":true,"since":"2026-12-16T10:00:00Z","until":"2026-12-16T11:00:00Z","reason":"update\u001b[2J the runner","running":2}`
	drainOff = `{"on":false,"running":1}`
)

func TestDrainCommands(t *testing.T) {
	for name, tc := range map[string]struct {
		args     []string
		answer   string
		requests string
		stdout   string
	}{
		"start":           {[]string{"start", "-for", "90m", "update"}, drainOn, `POST /v1/drain {"durationMs":5400000,"reason":"update"}`, "draining since 2026-12-16 10:00:00 UTC until 2026-12-16 11:00:00 UTC: update\\u001b[2J the runner\n2 tasks run\n"},
		"start for 1 h":   {[]string{"start", "restart"}, drainOn, `POST /v1/drain {"reason":"restart"}`, "draining since 2026-12-16 10:00:00 UTC until 2026-12-16 11:00:00 UTC: update\\u001b[2J the runner\n2 tasks run\n"},
		"the longest":     {[]string{"start", "-for", "24h", "x"}, drainOff, `POST /v1/drain {"durationMs":86400000,"reason":"x"}`, "no drain; 1 task runs\n"},
		"end":             {[]string{"end"}, drainOff, "DELETE /v1/drain ", "no drain; 1 task runs\n"},
		"show, one is on": {[]string{"show"}, drainOn, "GET /v1/drain ", "draining since 2026-12-16 10:00:00 UTC until 2026-12-16 11:00:00 UTC: update\\u001b[2J the runner\n2 tasks run\n"},
		"show, none":      {[]string{"show"}, drainOff, "GET /v1/drain ", "no drain; 1 task runs\n"},
	} {
		t.Run(name, func(t *testing.T) {
			requests := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				requests = r.Method + " " + r.URL.Path + " " + string(body)
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer srv.Close()
			code, stdout, stderr := hub(t, srv.URL, "", append([]string{"drain"}, tc.args...)...)
			if code != 0 || stdout != tc.stdout || strings.TrimSpace(requests) != strings.TrimSpace(tc.requests) {
				t.Errorf("exit code %d, %q, %q, requests %q\nwant %q, %q", code, stdout, stderr, requests, tc.stdout, tc.requests)
			}
		})
	}

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request went out") }))
	defer srv.Close()
	for _, args := range [][]string{{"drain", "start"}, {"drain", "start", ""}, {"drain", "start", "-for", "25h", "x"}, {"drain", "start", "-for", "0s", "x"},
		{"drain", "start", "-for", "soon", "x"}, {"drain", "end", "x"}, {"drain", "show", "-for", "1h"}, {"drain", "stop"}} {
		if code, stdout, _ := hub(t, srv.URL, "", args...); code != exitUsage || stdout != "" {
			t.Errorf("%q: exit code %d, %q", args, code, stdout)
		}
	}
}
