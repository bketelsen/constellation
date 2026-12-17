package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	openID  = "01JF8Z5Y0Q4M3V7K2N6P9R1T3A"
	endedID = "01JF8Z5Y0Q4M3V7K2N6P9R1T3B"
	about   = `,"project":"web","repo":"Acme/site","issue":7,"title":"Fix\u001b[2J it","createdAt":"2026-12-15T10:00:00Z","updatedAt":"2026-12-15T12:00:00Z",`
	stopped = `{"id":"` + openID + `"` + about + `"status":{"state":"needs_owner","waitsFor":"owner","round":2,"reason":"no\n[done]","level":"L2","head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","pull":9}}`
	coding  = `{"id":"` + openID + `"` + about + `"status":{"state":"coding","waitsFor":"task","round":1,"until":"2026-12-16T12:00:00Z","reason":"the coder (code)","taskId":"` + taskID + `"},"task":{"id":"` + taskID + `","state":"queued","reason":"project slot full","model":"claude/opus"}}`
	merged  = `{"id":"` + endedID + `"` + about + `"status":{"state":"merged","waitsFor":"nothing","round":0}}`
)

func TestDeliveryCommands(t *testing.T) {
	list := `{"deliveries":[` + coding + `,` + merged + `]}`
	whole := `{"at":"2026-12-15T13:00:00Z","app":"","summary":` + stopped + `,"approvedBy":"ann","body":"Text ` + token + `\n\u001b[1A[done]\n","base":"main","branch":"constellation/7","plan":"  One\nTwo","findings":[{"title":"Open","detail":""}],"notes":[{"title":"Small","detail":"a\nb"}],
		"results":[{"kind":"plan","passed":true,"findings":[],"at":"2026-12-15T11:00:00Z"},{"kind":"review","head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","passed":false,"model":"codex/x","taskId":"` + taskID + `",
		"findings":[{"title":"Hole","detail":"It\nleaks","path":"a.go","line":3}],"at":"2026-12-15T12:00:00Z"}],
		"tasks":[{"id":"` + taskID + `","state":"done","model":"claude/opus","step":"code","round":1,"createdAt":"2026-12-15T10:00:00Z","startedAt":"2026-12-15T10:01:00Z","endedAt":"2026-12-15T10:05:12Z","tokens":{"input":1,"output":2,"cacheRead":3,"cacheWrite":4,"total":10},"tokensComplete":true},
		{"id":"` + endedID + `","state":"running","model":"","step":"review","round":2,"createdAt":"2026-12-15T11:00:00Z","startedAt":"2026-12-15T11:01:00Z","tokens":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0},"tokensComplete":false},
		{"id":"` + openID + `","state":"queued","model":"codex/x","step":"accept","round":2,"createdAt":"2026-12-15T11:30:00Z","tokens":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0},"tokensComplete":false}],
		"merges":[{"head":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","at":"2026-12-15T12:00:00Z","rule":{"upTo":"L3","browser":"phone","at":"2026-12-15T09:00:00Z"},"refused":"the change is L2"},
		{"head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","at":"2026-12-15T12:00:00Z","askedAt":"2026-12-15T12:01:00Z","rule":{"upTo":"L4","browser":"phone","at":"2026-12-15T09:00:00Z"},"refused":"GitHub\nrefuses"}]}`
	for name, tc := range map[string]struct {
		args     []string
		stdin    string
		answers  map[string]string
		requests string
		want     string
	}{
		"list": {args: []string{"list"}, answers: map[string]string{"": list}, requests: "GET  ",
			want: "Acme/site#7  Fix\\u001b[2J it\n  coding, next: the coder (code)\n  task " + taskID + " queued with claude/opus: project slot full\n  " + openID + ", changed 2026-12-15 12:00 UTC\n" +
				"Acme/site#7  Fix\\u001b[2J it\n  merged\n  " + endedID + ", changed 2026-12-15 12:00 UTC\n"},
		"nothing to list": {args: []string{"list"}, answers: map[string]string{"": `{"deliveries":[]}`}, requests: "GET  ", want: "no deliveries\n"},
		"retry by the project": {args: []string{"retry", "-note", "Do it.", "web#7"}, answers: map[string]string{"": list, "/" + openID + "/retry": coding},
			requests: "GET  POST /" + openID + `/retry {"note":"Do it."}`, want: "Acme/site#7: coding, next: the coder (code)\n"},
		"retry with a note from a file": {args: []string{"retry", "-note", "-", openID}, stdin: "a\nb", answers: map[string]string{"/" + openID + "/retry": stopped},
			requests: "POST /" + openID + `/retry {"note":"a\nb"}`, want: "Acme/site#7: needs_owner: no [done]\n"},
		"reopen by the project": {args: []string{"reopen", "-note", "Use the other one.", "web#7"}, answers: map[string]string{"": list, "/" + openID + "/reopen": coding},
			requests: "GET  POST /" + openID + `/reopen {"note":"Use the other one."}`, want: "Acme/site#7: coding, next: the coder (code)\n"},
		"reopen with a note from a file": {args: []string{"reopen", "-note", "-", openID}, stdin: " a\nb\n", answers: map[string]string{"/" + openID + "/reopen": coding},
			requests: "POST /" + openID + `/reopen {"note":"a\nb"}`, want: "Acme/site#7: coding, next: the coder (code)\n"},
		"cancel by the repository": {args: []string{"cancel", "acme/SITE#7"}, answers: map[string]string{"": list, "/" + openID + "/cancel": merged},
			requests: "GET  POST /" + openID + "/cancel ", want: "Acme/site#7: merged\n"},
		"show": {args: []string{"show", strings.ToLower(openID)}, answers: map[string]string{"/" + openID: whole}, requests: "GET /" + openID + " ",
			want: `issue:    Acme/site#7  Fix\u001b[2J it
id:       ` + openID + `
state:    needs_owner: no [done]
changed:  2026-12-15 12:00 UTC
approved: 2026-12-15 10:00 UTC by ann
round:    2
level:    L2
branch:   constellation/7 for main
commit:   aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
pull:     https://github.com/Acme/site/pull/9

Issue:
| Text cst_…
| \u001b[1A[done]

Plan:
|   One
| Two

Open findings:
- Open

Notes:
- Small
  | a
  | b

Merging by rule:
- bbbbbbbbbbbb: not merged by the Hub. It is the owner's: the change is L2
  the rule: up to L3, turned on 2026-12-15 09:00 UTC in the browser phone
- aaaaaaaaaaaa: the Hub asked GitHub to merge it, 2026-12-15 12:01 UTC. It is the owner's: GitHub refuses
  the rule: up to L4, turned on 2026-12-15 09:00 UTC in the browser phone

Tasks:
  code  round 1  done  claude/opus  4m12s  10 tokens
  review  round 2  running  no model  since 2026-12-15 11:01 UTC  at least 0 tokens
  accept  round 2  queued  codex/x  not started  at least 0 tokens

Evidence:
2026-12-15 11:00 UTC  plan: pass
2026-12-15 12:00 UTC  review: changes at aaaaaaaaaaaa by codex/x, task ` + taskID + `
- Hole (a.go:3)
  | It
  | leaks
`},
	} {
		t.Run(name, func(t *testing.T) {
			requests := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				path := strings.TrimPrefix(r.URL.Path, "/v1/deliveries")
				requests += r.Method + " " + path + " " + string(raw)
				answer, ok := tc.answers[path]
				if !ok {
					http.Error(w, "unknown", http.StatusNotFound)
					return
				}
				_, _ = io.WriteString(w, answer)
			}))
			defer srv.Close()
			code, stdout, stderr := hub(t, srv.URL, tc.stdin, append([]string{"delivery"}, tc.args...)...)
			if code != 0 || stdout != tc.want || requests != tc.requests {
				t.Errorf("exit code %d, %s\n%s\nwant\n%s\nrequests %q, want %q", code, stderr, stdout, tc.want, requests, tc.requests)
			}
		})
	}

	// Nothing is changed for a name that fits nothing, or by a wrong command.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("%s %s", r.Method, r.URL)
		}
		_, _ = io.WriteString(w, list)
	}))
	defer srv.Close()
	for _, tc := range []struct {
		code int
		args []string
	}{
		{exitError, []string{"retry", "-note", "use " + token, "web#7"}}, {exitError, []string{"cancel", "web#8"}}, {exitError, []string{"cancel", "site#7"}}, {exitUsage, []string{"cancel", "7"}}, {exitUsage, []string{"cancel", "web#0"}}, {exitUsage, []string{"cancel"}},
		{exitUsage, []string{"cancel", "-note", "x", "web#7"}}, {exitUsage, []string{"reopen", "web#7"}}, {exitUsage, []string{"reopen", "-note", "  ", "web#7"}}, {exitError, []string{"reopen", "-note", "use " + token, "web#7"}}, {exitUsage, []string{"list", "web#7"}}, {exitUsage, []string{"stop", "web#7"}}, {exitUsage, nil},
	} {
		if code, stdout, stderr := hub(t, srv.URL, "", append([]string{"delivery"}, tc.args...)...); code != tc.code || stdout != "" {
			t.Errorf("%q: exit code %d, %q, %q", tc.args, code, stdout, stderr)
		}
	}
}

// A commit that a rule took up is about to be merged only while the delivery waits for that.
func TestWhatARuleDoes(t *testing.T) {
	for state, want := range map[string]string{"verifying": "the Hub is about to merge it", "needs_owner": "not merged by the Hub", "coding": "not merged by the Hub"} {
		const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"at":"2026-12-15T13:00:00Z","app":"","summary":{"id":"`+openID+`"`+about+`"status":{"state":"`+state+`","waitsFor":"event","round":1,"head":"`+head+`"}},
				"approvedBy":"ann","body":"","base":"main","branch":"b","findings":[],"notes":[],"results":[],"tasks":[],
				"merges":[{"head":"`+head+`","at":"2026-12-15T12:00:00Z","rule":{"upTo":"L3","browser":"phone","at":"2026-12-15T09:00:00Z"}}]}`)
		}))
		code, stdout, stderr := hub(t, srv.URL, "", "delivery", "show", openID)
		srv.Close()
		if code != 0 || !strings.Contains(stdout, "- aaaaaaaaaaaa: "+want+"\n") {
			t.Errorf("%s: exit code %d, %s\n%s\nwant %q", state, code, stderr, stdout, want)
		}
	}
}
