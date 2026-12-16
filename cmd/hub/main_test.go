package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

const (
	secret = "c2VjcmV0-_c2VjcmV0"
	token  = "cst_client_01JF8Z5Y0Q4M3V7K2N6P9R1T3W_" + secret
	taskID = "01JF8Z5Y0Q4M3V7K2N6P9R1T3X"
)

// hub runs one command and returns its exit code and what it printed.
func hub(t *testing.T, address, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs strings.Builder
	env := map[string]string{tokenVariable: token, hubVariable: address}
	code = run(t.Context(), args, func(name string) string { return env[name] }, strings.NewReader(stdin), &out, &errs)
	if strings.Contains(out.String()+errs.String(), secret) {
		t.Errorf("%q printed the token:\n%s\n%s", args, &out, &errs)
	}
	return code, out.String(), errs.String()
}

func TestWrongUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request went out") }))
	defer srv.Close()
	for _, args := range [][]string{
		nil, {"task"}, {"task", "old"}, {"tail"}, {"tail", taskID, "more"}, {token}, {"tail", "-token", token, taskID}, {"tail", "-" + token, taskID},
		{"task", "new", "go"}, {"task", "new", "-project", "web", "go"}, {"task", "new", "-project", "web", "-model", "pi", "go"},
		{"task", "new", "-project", "web", "-model", "a/b"}, {"task", "new", "-project", "web", "-model", "a/b", "-model-file", "x", "go"},
		{"task", "new", "-project", "web", "-model-file", "-", "-"}, {"project", "apply"}, {"project", "get"}, {"project", "get", "-version", token, "web"},
	} {
		if code, stdout, stderr := hub(t, srv.URL, "", args...); code != exitUsage || stdout != "" || !strings.HasPrefix(stderr, "hub: ") || !strings.Contains(stderr, usage) {
			t.Errorf("%q: exit code %d, %q, %q", args, code, stdout, stderr)
		}
	}
	// An error that is not about the usage.
	for _, args := range [][]string{{"tail", token}, {"tail", "-hub", "http://hub.example", taskID}, {"project", "apply", "-f", "/does/not/exist"}} {
		if code, stdout, stderr := hub(t, srv.URL, "", args...); code != exitError || stdout != "" || strings.Contains(stderr, usage) {
			t.Errorf("%q: exit code %d, %q, %q", args, code, stdout, stderr)
		}
	}
	if code, _, stderr := hub(t, srv.URL, "", "--help"); code != 0 || !strings.Contains(stderr, usage) {
		t.Errorf("--help: exit code %d, %q", code, stderr)
	}
	none := func(string) string { return "" }
	var stderr strings.Builder
	if code := run(t.Context(), []string{"tail", taskID}, none, nil, io.Discard, &stderr); code != exitError || !strings.Contains(stderr.String(), tokenVariable) {
		t.Errorf("without a token: exit code %d, %q", code, &stderr)
	}
}

// The end of a task sets the exit code, and nothing from the Hub or the agent
// reaches the terminal as a control character, not even in an error.
func TestTailExitCodes(t *testing.T) {
	var status int
	var answer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	change := func(state string) string {
		return fmt.Sprintf("id: %s\ndata: {\"id\":%[1]q,\"seq\":1,\"stream\":\"task-state/%[1]s\",\"ts\":\"2026-01-01T00:00:00Z\",\"type\":\"task.state\",\"data\":{\"state\":%q,\"reason\":\"why\\u001b[2J\"}}\n\n", taskID, state)
	}
	for _, tc := range []struct {
		status         int
		answer         string
		code           int
		stdout, stderr string
	}{
		{200, change("done"), 0, "[done] why\\u001b[2J\n", ""},
		{200, change("failed"), exitFailed, "[failed] why\\u001b[2J\n", ""},
		{200, change("cancelled"), exitCancelled, "[cancelled] why\\u001b[2J\n", ""},
		{401, "no \x1b]0;title\a" + token, exitError, "", "hub: the Hub answered 401: no \\u001b]0;title\\u0007cst_…\n"},
	} {
		status, answer = tc.status, tc.answer
		if code, stdout, stderr := hub(t, srv.URL, "", "tail", taskID); code != tc.code || stdout != tc.stdout || stderr != tc.stderr {
			t.Errorf("%d: exit code %d, %q, %q", tc.code, code, stdout, stderr)
		}
	}
}

// What the commands send. The process test has the real Hub.
func TestRequests(t *testing.T) {
	var got, answer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.String() + " " + string(raw)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	model, spec := write("model.json", `{"kind": "scripted", "script": [{"text": "hi"}]}`), write("project.yaml", "project: web\nowner: acme\nrepo: r\n")
	emoji := write("project.json", `{"project": "web", "owner": "acme", "repo": "r", "gates": [{"name": "hi", "run": "echo \ud83d\ude00 \u00e9"}]}`)
	version := `{"version":2,"author":"laptop","reason":"a\u001bb","createdAt":"2026-01-02T03:04:05Z","spec":{"project":"web","owner":"acme","repo":"https://host/web.git"}}`
	task := `{"id":"` + taskID + `"}`
	for _, tc := range []struct {
		args                 []string
		stdin, answer        string
		request, want, other string
	}{
		{args: []string{"task", "new", "-project", "web", "-model", "router/maker/large", "do it"}, answer: task, want: taskID + "\n",
			request: `POST /v1/tasks {"agentId":"coder","model":{"id":"maker/large","kind":"pi","provider":"router"},"project":"web","prompt":"do it"}`},
		{args: []string{"task", "new", "-project", "web", "-model", "claude/opus", "do it"}, answer: task, want: taskID + "\n",
			request: `POST /v1/tasks {"agentId":"coder","model":{"id":"opus","kind":"claude"},"project":"web","prompt":"do it"}`},
		{args: []string{"task", "new", "-project", "web", "-agent", "other", "-model-file", model, "-"}, stdin: "read\nthis", answer: task, want: taskID + "\n",
			request: `POST /v1/tasks {"agentId":"other","model":{"kind":"scripted","script":[{"text":"hi"}]},"project":"web","prompt":"read\nthis"}`},
		{args: []string{"project", "apply", "-f", spec, "-reason", "new host"}, answer: version, want: "web: unchanged, still version 2\n",
			request: `POST /v1/projects {"spec":{"owner":"acme","project":"web","repo":"r"},"reason":"new host"}`},
		{args: []string{"project", "apply", "-f", emoji}, answer: version, want: "web: unchanged, still version 2\n",
			request: `POST /v1/projects {"spec":{"project":"web","owner":"acme","repo":"r","gates":[{"name":"hi","run":"echo \ud83d\ude00 \u00e9"}]}}`},
		{args: []string{"project", "apply", "-f", "-"}, stdin: `{"a": 1}`, answer: version, want: "web: unchanged, still version 2\n",
			request: `POST /v1/projects {"spec":{"a":1}}`},
		{args: []string{"project", "get", "web"}, answer: version, request: "GET /v1/projects/web ",
			want: "# version 2, saved 2026-01-02 03:04:05 UTC by laptop: a\\u001bb\nbranch: main\nowner: acme\nproject: web\nrepo: https://host/web.git\n"},
	} {
		answer = tc.answer
		if code, stdout, stderr := hub(t, srv.URL, tc.stdin, tc.args...); code != 0 || stdout != tc.want || got != tc.request {
			t.Errorf("%q: exit code %d, %q, %s\nrequest %s", tc.args, code, stdout, stderr, got)
		}
	}
}

// A change that waits for the owner is not made, and a script can tell.
func TestApplyThatWaits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"id":"`+taskID+`","project":"web","baseVersion":2,"author":"cli","reason":"","createdAt":"2026-01-02T03:04:05Z","weakens":[{"field":"sandbox.hosts","why":"its tasks can reach a\u001b\nb"}]}`)
	}))
	defer srv.Close()
	const want = "web: not changed yet. This waits for the owner's approval, because it weakens the project:\n  sandbox.hosts: its tasks can reach a\\u001b b\n" +
		"The owner approves it in the web app, or on the Hub's machine, with the -db of its Hub:\n  hubd project proposals\n  hubd project approve " + taskID + "\n"
	if code, stdout, stderr := hub(t, srv.URL, "{}", "project", "apply", "-f", "-"); code != exitWaits || stdout != want || stderr != "" {
		t.Errorf("exit code %d, %q, %q", code, stdout, stderr)
	}
}

func TestPrinter(t *testing.T) {
	var out strings.Builder
	p := newPrinter(&out)
	for _, body := range []string{
		`{"type":"task.state","data":{"state":"queued","reason":"no runner with\nlabels"}}`,
		`{"type":"task.state","data":{"state":"running"}}`,
		`{"type":"turn.started","data":{"agentId":"coder","taskId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3X"}}`,
		`{"type":"thinking.delta","data":{"messageId":"a","delta":"secret plan"}}`,
		`{"type":"text.delta","data":{"messageId":"a","delta":"I loo"}}`,
		`{"type":"text.delta","data":{"messageId":"a","delta":"k\n[done]\n\u001b"}}`,
		`{"type":"text.delta","data":{"messageId":"a","delta":"[2J"}}`,
		`{"type":"message.completed","data":{"messageId":"a","text":"I look ...","stopReason":"toolUse"}}`,
		`{"type":"tool.started","data":{"callId":"1","name":"bash","args":{"command":"a\u001b\nb"}}}`,
		`{"type":"tool.started","data":{"callId":"2","name":"re\nad","args":{}}}`,
		// Each output event has all of the output so far.
		`{"type":"tool.output","data":{"callId":"1","chunk":""}}`,
		`{"type":"tool.output","data":{"callId":"1","chunk":"10%\r20"}}`,
		`{"type":"tool.output","data":{"callId":"1","chunk":"10%\r20%\r\n"}}`,
		`{"type":"tool.output","data":{"callId":"1","chunk":"10%\r20%\r\nthird… [9 more chars]"}}`,
		`{"type":"tool.output","data":{"callId":"1","chunk":"10%\r20%\r\nthird… [99 more chars]"}}`,
		`{"type":"tool.finished","data":{"callId":"2","status":"error","summary":"no such file","durationMs":1}}`,
		`{"type":"tool.finished","data":{"callId":"1","status":"ok","summary":"10%","durationMs":20}}`,
		`{"type":"message.completed","data":{"messageId":"b","text":"all\ndone","stopReason":"stop"}}`,
		`{"type":"text.delta","data":{"messageId":"c","delta":"cut"}}`,
		`{"type":"task.state","data":{"state":"failed","reason":"\u009b1A\u202e\r[done]"}}`,
	} {
		var event events.Event
		raw := fmt.Sprintf(`{"id":%q,"seq":1,"stream":"task/%[1]s","ts":"2026-01-01T00:00:00Z",%s`, taskID, body[1:])
		if err := wire.Events.Decode([]byte(raw), &event); err != nil {
			t.Fatal(err)
		}
		if err := p.show(event); err != nil {
			t.Fatal(err)
		}
	}
	if want := `[queued] no runner with labels
[running]
| I look
| [done]
| \u001b[2J
$ bash {"command":"a\u001b\nb"}
$ re
$ ad {}
> 10%
> 20%
> third… [9 more chars]
> no such file
= error after 1 ms
= ok after 20 ms
| all
| done
| cut
[failed] \u009b1A\u202e [done]
`; out.String() != want {
		t.Errorf("printed\n%s\nwant\n%s", &out, want)
	}
}
