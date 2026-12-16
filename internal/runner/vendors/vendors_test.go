package vendors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/internal/runner/sandbox/sandboxtest"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

var noon = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// record notes each event in one line, and fails for one that breaks the contract.
func record(t *testing.T, said *[]string) func(events.Body) error {
	return func(b events.Body) error {
		raw, err := json.Marshal(events.Event{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", Seq: 1, Stream: "task/a", TS: b.TS, Type: b.Type, Data: b.Data})
		if err != nil {
			t.Error(err)
		}
		if err := wire.Events.Decode(raw, new(events.Event)); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
		var d struct{ Name, Status, Text, Summary, CallID string }
		_ = json.Unmarshal(b.Data, &d)
		*said = append(*said, strings.TrimSpace(strings.Join(strings.Fields(strings.Join([]string{string(b.Type), d.Name, d.Status}, " ")), " ")))
		return nil
	}
}

// What the programs really print, in pieces of every size.
func TestRecordedOutput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		vendor vendor
		events []string
		answer string
		usage  events.Usage
	}{
		{"claude", claude, []string{
			"turn.started", "message.completed", "tool.started Bash", "tool.finished error", "tool.started Read", "tool.finished ok",
			"tool.started Bash", "tool.finished ok", "message.completed", "tool.started Edit", "tool.finished ok", "tool.started Bash", "tool.finished ok",
			"message.completed", "tool.started StructuredOutput", "tool.finished ok", "turn.finished",
		}, `{"blocked": null, "title": "feat: two", "body": "Adds the line \"two\" to ` + "`list.txt`" + `."}`,
			events.Usage{Input: 14, Output: 1381, CacheRead: 91821, CacheWrite: 19172, TotalTokens: 112388, Cost: 0.0054445100000000005}},
		{"codex", codex, []string{
			"turn.started", "message.completed", "tool.started command_execution", "tool.finished error", "tool.started command_execution", "tool.finished ok",
			"tool.started file_change", "tool.finished ok", "tool.started command_execution", "tool.finished ok", "message.completed", "turn.finished",
		}, `{"blocked":null,"title":"Add two to list.txt","body":"Add the line ` + "`two` to `list.txt`" + `."}`,
			events.Usage{Input: 11461, Output: 273, CacheRead: 44825, TotalTokens: 56559}},
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", tc.name+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, size := range []int{1, 1000, len(raw)} {
			var said []string
			turn := newTurn(Task{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", AgentID: "coder", Schema: "{}", Emit: record(t, &said), Clock: clock.NewFake(noon)}, func(err error) { t.Error(tc.name, err) })
			turn.start()
			out := &lines{each: func(line []byte) { tc.vendor.read(turn, line) }, fail: func(err error) { t.Error(err) }}
			for part := range slices.Chunk(raw, size) {
				if _, err := out.Write(part); err != nil {
					t.Fatal(err)
				}
			}
			out.end()
			turn.finish(false)
			if !slices.Equal(said, tc.events) {
				t.Errorf("%s: %q", tc.name, said)
			}
			if !turn.complete || turn.answer != tc.answer || turn.spent != tc.usage {
				t.Errorf("%s: complete %v, %s, %+v", tc.name, turn.complete, turn.answer, turn.spent)
			}
		}
	}
}

// program is a vendor's program for tests: it prints its prompt. A line that starts with !
// is a command instead.
func program(t *testing.T, kind sidecar.ModelKind) Runtime {
	t.Helper()
	dir := t.TempDir()
	r := Runtime{Kind: kind, Program: filepath.Join(dir, "program"), SignIn: filepath.Join(dir, "signin")}
	v, err := r.vendor()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Mkdir(r.SignIn, 0o700), os.WriteFile(filepath.Join(r.SignIn, v.signIn), []byte("{}"), 0o600),
		os.WriteFile(r.Program, []byte(`#!/bin/bash
			case $1 in
			--version) cat "$`+v.home+`/version" ;;
			sandbox)
				[ -e "$`+v.home+`/broken" ] || { echo closed; exit; }
				while [ "$1" != -- ]; do shift; done; shift; exec "$@" ;;
			*) while IFS= read -r line; do case $line in !*) eval "${line#!}" ;; *) printf '%s\n' "$line" ;; esac; done ;;
			esac`), 0o700)); err != nil {
		t.Fatal(err)
	}
	return r
}

func box(t *testing.T, r Runtime) (sandbox.Sandbox, string) {
	t.Helper()
	dir := t.TempDir()
	b := sandbox.Sandbox{Work: filepath.Join(dir, "repo"), Home: filepath.Join(dir, "home"), Tmp: filepath.Join(dir, "tmp"), Programs: []string{r.Program}}
	for _, name := range []string{b.Work, b.Home, b.Tmp} {
		if err := os.Mkdir(name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return b, dir
}

const (
	claudeStarts = `{"type":"system","subtype":"init","sandbox_enabled":true}` + "\n"
	claudeDone   = `{"type":"result","subtype":"success","result":"fine","structured_output":{"title":"x"}}` + "\n"
	claudeLimit  = `{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"API Error: 429"}` + "\n!exit 1\n"
	codexLimit   = "You’ve hit your usage limit. Visit https://example.com or try again at Dec 16th, 2026 1:00 AM."
)

func TestHowATurnEnds(t *testing.T) {
	sandboxtest.Need(t)
	for _, tc := range []struct {
		name, prompt string
		kind         sidecar.ModelKind
		text         bool // no form is asked for
		answer, err  string
		limit        time.Duration
	}{
		{name: "an answer in a form", kind: "claude", prompt: claudeStarts + claudeDone, answer: `{"title":"x"}`},
		{name: "a text", kind: "claude", text: true, prompt: claudeStarts + claudeDone, answer: "fine"},
		{name: "a last line without an end", kind: "claude", prompt: claudeStarts + "!printf %s '" + strings.TrimSpace(claudeDone) + "'\n", answer: `{"title":"x"}`},
		{name: "what is no JSON does not matter", kind: "claude", prompt: "warning\n" + claudeStarts + claudeDone, answer: `{"title":"x"}`},
		{name: "the last result counts", kind: "claude", prompt: claudeStarts + `{"type":"result","subtype":"error_during_execution","is_error":true}` + "\n" + claudeDone, answer: `{"title":"x"}`},
		// The program is stopped: it would go on for ever.
		{name: "no sandbox", kind: "claude", prompt: `{"type":"system","subtype":"init","sandbox_enabled":false}` + "\n!exec tail -f /dev/null\n" + claudeDone, err: "without its sandbox"},
		{name: "nothing said about the sandbox", kind: "claude", prompt: `{"type":"system","subtype":"init"}` + "\n!exec tail -f /dev/null\n", err: "without its sandbox"},
		{name: "an answer without a word about the sandbox", kind: "claude", prompt: claudeDone + "!exec tail -f /dev/null\n", err: "without its sandbox"},
		{name: "no answer in the form", kind: "claude", prompt: claudeStarts + `{"type":"result","subtype":"success","result":"I will not"}` + "\n", err: "no answer in the form that was asked for: I will not"},
		{name: "an error of claude", kind: "claude", prompt: claudeStarts + `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"Please run /login"}` + "\n!exit 1\n", err: "claude failed: success: Please run /login"},
		{name: "a limit with its end", kind: "claude", limit: 90 * time.Minute, err: "the plan has reached its limit",
			prompt: claudeStarts + fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}`, noon.Add(90*time.Minute).Unix()) + "\n" +
				`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1}}` + "\n" + claudeLimit},
		{name: "a limit without its end", kind: "claude", limit: 30 * time.Minute, prompt: claudeStarts + claudeLimit, err: "the plan has reached its limit"},
		{name: "a limit that is over", kind: "claude", limit: 30 * time.Minute, err: "the plan has reached its limit",
			prompt: claudeStarts + `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1}}` + "\n" + claudeLimit},
		{name: "the end before an answer", kind: "claude", prompt: claudeStarts + "!echo oh >&2\n", err: "claude ended without an answer\noh"},
		{name: "a wrong exit status", kind: "claude", prompt: claudeStarts + "!echo oh >&2; exit 3\n", err: "exit status 3\noh"},
		{name: "a wrong exit status after the answer", kind: "claude", prompt: claudeStarts + claudeDone + "!exit 3\n", err: "exit status 3"},

		{name: "codex answers", kind: "codex", prompt: `{"type":"error","message":"Reconnecting... 1/5"}
{"type":"item.completed","item":{"id":"1","type":"agent_message","text":"first"}}
{"type":"item.completed","item":{"id":"2","type":"agent_message","text":"last"}}
{"type":"turn.completed","usage":{"input_tokens":1}}
`, answer: "last"},
		{name: "an error of codex", kind: "codex", prompt: `{"type":"item.completed","item":{"id":"1","type":"agent_message","text":"first"}}
{"type":"turn.failed","error":{"message":"no such model"}}
!exit 1
`, err: "codex failed: no such model"},
		{name: "a limit of codex", kind: "codex", limit: 30 * time.Minute, prompt: `{"type":"error","message":"` + codexLimit + `"}
{"type":"turn.failed","error":{"message":"` + codexLimit + `"}}
!exit 1
`, err: "try again at Dec 16th"},
		{name: "a failure after a limit of codex", kind: "codex", prompt: `{"type":"error","message":"` + codexLimit + `"}
{"type":"turn.failed","error":{"message":"no such model"}}
!exit 1
`, err: "codex failed: no such model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := program(t, tc.kind)
			b, dir := box(t, r)
			schema := `{"type":"object"}`
			if tc.text {
				schema = ""
			}
			var said []string
			answer, err := r.Run(t.Context(), Task{Box: b, Dir: dir, ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", AgentID: "coder", Model: "m", Prompt: tc.prompt, Schema: schema,
				Emit: record(t, &said), Stderr: t.Output(), Clock: clock.NewFake(noon)})
			if answer != tc.answer || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q, %v", answer, err)
			}
			limit := time.Duration(0)
			if l, ok := errors.AsType[*LimitError](err); ok {
				limit = l.Until.Sub(noon)
			}
			if limit != tc.limit {
				t.Errorf("the limit lasts %s", limit)
			}
			if said[0] != "turn.started" || said[len(said)-1] != "turn.finished" {
				t.Errorf("%q", said)
			}
		})
	}
}

// What Claude Code 2.1.346 really prints without tools, against a server that plays the model.
func TestRecordedChat(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "claude-chat.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	turn := newTurn(Task{Emit: func(events.Body) error { return nil }, Clock: clock.NewFake(noon), bare: true, say: func(text string) { said = append(said, text) }}, func(err error) { t.Error(err) })
	for line := range strings.Lines(string(raw)) {
		readClaude(turn, []byte(line))
	}
	if !turn.complete || turn.answer != "Two need you." || !slices.Equal(said, []string{"Two ", "Two need ", "Two need you."}) || turn.spent.Input != 10 || turn.spent.Output != 5 {
		t.Errorf("complete %t, %q, %q, %+v", turn.complete, turn.answer, said, turn.spent)
	}
}

// A question is answered only by a program that says that it has no tools and that its sandbox is on.
func TestAnswer(t *testing.T) {
	sandboxtest.Need(t)
	const (
		starts = `{"type":"system","subtype":"init","sandbox_enabled":true,"tools":[]}` + "\n"
		words  = `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"fi"}}}` + "\n"
		anew   = `{"type":"stream_event","event":{"type":"message_start"}}` + "\n"
		done   = `{"type":"result","subtype":"success","result":"fine","usage":{"input_tokens":3}}` + "\n"
		// The program would go on for ever.
		stays = "!exec tail -f /dev/null\n"
	)
	for name, tc := range map[string]struct {
		prompt, answer, err string
		said                []string
		limit               bool
		tools               []string
	}{
		"an answer":                       {prompt: starts + words + words + done, answer: "fine", said: []string{"fi", "fifi"}},
		"only the last message counts":    {prompt: starts + words + anew + words + done, answer: "fine", said: []string{"fi", "fi"}},
		"a tool":                          {prompt: strings.Replace(starts, "[]", `["Bash"]`, 1) + words + stays, err: "claude has tools"},
		"a tool of a server":              {prompt: strings.Replace(starts, "[]", `["mcp__x__y"]`, 1) + words + stays, err: "claude has tools"},
		"nothing said about tools":        {prompt: strings.Replace(starts, `,"tools":[]`, "", 1) + words + stays, err: "claude has tools"},
		"no sandbox":                      {prompt: strings.Replace(starts, "true", "false", 1) + words + stays, err: "without its sandbox"},
		"words before it has said either": {prompt: words + done + stays, err: "without its sandbox"},
		"a call after it said none":       {prompt: starts + words + `{"type":"assistant","message":{"content":[{"type":"text","text":"fi"},{"type":"tool_use","id":"a","name":"Bash","input":{}}]}}` + "\n" + words + stays, err: "claude has tools", said: []string{"fi"}},
		"a call that begins":              {prompt: starts + words + `{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"server_tool_use","id":"a","name":"web_search"}}}` + "\n" + words + done, err: "claude has tools", said: []string{"fi"}},
		"our tool":                        {prompt: strings.Replace(starts, "[]", `["mcp__hub__issue"]`, 1) + `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"mcp__hub__issue","input":{}}]}}` + "\n" + words + done, tools: []string{"issue"}, answer: "fine", said: []string{"fi"}},
		"our tool and another one":        {prompt: strings.Replace(starts, "[]", `["mcp__hub__issue","Bash"]`, 1) + words + stays, tools: []string{"issue"}, err: "claude has tools"},
		"only one of our tools":           {prompt: strings.Replace(starts, "[]", `["mcp__hub__issue"]`, 1) + words + stays, tools: []string{"issue", "pulls"}, err: "claude has tools"},
		"a call of another tool":          {prompt: strings.Replace(starts, "[]", `["mcp__hub__issue"]`, 1) + `{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","id":"a","name":"mcp__hub__merge"}}}` + "\n" + words + stays, tools: []string{"issue"}, err: "claude has tools"},
		"a call that runs at the vendor":  {prompt: strings.Replace(starts, "[]", `["mcp__hub__issue"]`, 1) + `{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"mcp_tool_use","id":"a","name":"mcp__hub__issue"}}}` + "\n" + words + stays, tools: []string{"issue"}, err: "claude has tools"},
		"the limit of the plan":           {prompt: starts + words + claudeLimit, err: "reached its limit", said: []string{"fi"}, limit: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := program(t, "claude")
			b, dir := box(t, r)
			var said []string
			answer, spent, err := r.Answer(t.Context(), Question{Box: b, Dir: dir, Model: "sonnet", System: "Be short.", Prompt: tc.prompt, Tools: tc.tools,
				Say: func(text string) { said = append(said, text) }, Clock: clock.NewFake(noon)})
			if answer != tc.answer || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) || !slices.Equal(said, tc.said) {
				t.Errorf("%q, %v, on the way %q", answer, err, said)
			}
			if _, limit := errors.AsType[*LimitError](err); limit != tc.limit || tc.answer != "" && spent.Input != 3 {
				t.Errorf("a limit: %t, used %+v", limit, spent)
			}
		})
	}
	if _, _, err := program(t, "codex").Answer(t.Context(), Question{}); err == nil || !strings.Contains(err.Error(), "cannot run without its tools") {
		t.Errorf("codex: %v", err)
	}
	command := strings.Join(claude.chat("claude", "sonnet", "Be short.", true), "|")
	for _, want := range []string{"|--model|sonnet|", "|--setting-sources||", "|--strict-mcp-config|", "|--tools||", "|--effort|low|", "|--system-prompt|Be short.|", "|--settings|/run/constellation/config/settings.json|", "|--no-session-persistence|", "|--mcp-config|/run/constellation/config/tools.json"} {
		if !strings.Contains(command, want) {
			t.Errorf("no %q in %s", want, command)
		}
	}
}

// The task's record must be whole, and each call in it has an end.
func TestRecordOfATurn(t *testing.T) {
	sandboxtest.Need(t)
	r := program(t, "claude")
	const call = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Bash","input":{"n":1e400}}]}}` + "\n"
	for name, tc := range map[string]struct {
		prompt, refused string // the event that cannot be recorded
		want            string
	}{
		"a call without an end": {claudeStarts + call + call + claudeDone, "", "turn.started, tool.started Bash, tool.finished error, turn.finished"},
		"the first event":       {"!exec tail -f /dev/null\n", "turn.started", ""},
		"an event":              {claudeStarts + call + "!exec tail -f /dev/null\n", "tool.started Bash", "turn.started"},
		"the last event":        {claudeStarts + claudeDone, "turn.finished", "turn.started"},
	} {
		b, dir := box(t, r)
		var said []string
		note := record(t, &said)
		full := errors.New("the buffer is full")
		_, err := r.Run(t.Context(), Task{Box: b, Dir: dir, ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", AgentID: "coder", Model: "m", Prompt: tc.prompt,
			Stderr: t.Output(), Clock: clock.NewFake(noon), Emit: func(e events.Body) error {
				if tc.refused != "" && strings.HasPrefix(tc.refused, string(e.Type)) {
					return full
				}
				return note(e)
			}})
		if tc.refused != "" && !errors.Is(err, full) || tc.refused == "" && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := strings.Join(said, ", "); tc.want != "" && !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s: %s", name, got)
		}
	}

	b, dir := box(t, r)
	ctx, cancel := context.WithCancelCause(t.Context())
	over := errors.New("the time is over")
	_, err := r.Run(ctx, Task{Box: b, Dir: dir, ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", AgentID: "coder", Model: "m", Prompt: claudeStarts + call + "!exec tail -f /dev/null\n",
		Stderr: t.Output(), Clock: clock.NewFake(noon), Emit: func(e events.Body) error {
			if e.Type == events.EventTypeToolStarted {
				cancel(over)
			}
			return nil
		}})
	if !errors.Is(err, over) {
		t.Errorf("after the end of the task: %v", err)
	}

	// The program has ended by itself, and the time is over before all of it is read.
	b, dir = box(t, r)
	ctx, cancel = context.WithCancelCause(t.Context())
	if answer, err := r.Run(ctx, Task{Box: b, Dir: dir, ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", AgentID: "coder", Model: "m", Prompt: claudeStarts,
		Stderr: t.Output(), Clock: clock.NewFake(noon), Emit: func(e events.Body) error {
			if e.Type == events.EventTypeTurnFinished {
				cancel(over)
			}
			return nil
		}}); answer != "" || !errors.Is(err, over) {
		t.Errorf("at the end of the task: %q, %v", answer, err)
	}
}

// What the runner asks of each program. The files are those that the program finds in its
// sandbox.
func TestSettings(t *testing.T) {
	sandboxtest.Need(t)
	r := program(t, "claude")
	b, dir := box(t, r)
	prompt := claudeStarts + `!cp /run/constellation/config/settings.json /run/constellation/config/answer.schema.json /work; printf '%s\n' "$@" > /work/arguments
!echo new > "$CLAUDE_CONFIG_DIR/.credentials.json"; touch /run/constellation/config/x 2>/dev/null && touch /work/writable; cat /work/.git/info/exclude > /work/exclude
` + claudeDone
	if _, err := r.Run(t.Context(), Task{Box: b, Dir: dir, Hosts: []string{"example.com"}, ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", AgentID: "coder", Model: "opus", Prompt: prompt, Schema: `{"type":"object"}`,
		Emit: func(events.Body) error { return nil }, Stderr: t.Output(), Clock: clock.NewFake(noon)}); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Error(err)
		}
		return string(raw)
	}
	if got := read(filepath.Join(r.SignIn, ".credentials.json")); got != "new\n" {
		t.Errorf("a new sign-in is not kept: %q", got)
	}
	if _, err := os.Stat(filepath.Join(b.Work, "writable")); err == nil {
		t.Error("the program can change its settings")
	}
	if got := read(filepath.Join(b.Work, "answer.schema.json")); got != `{"type":"object"}` {
		t.Error(got)
	}
	if got := read(filepath.Join(b.Work, "exclude")); !strings.Contains(got, "\n/.mcp.json\n!/.mcp.json/\n") {
		t.Errorf("git would see what the sandbox adds: %s", got)
	}
	arguments := read(filepath.Join(b.Work, "arguments"))
	for _, want := range []string{"--model\nopus\n", "--setting-sources\n\n", "--strict-mcp-config\n", "--settings\n/run/constellation/config/settings.json\n", "--no-session-persistence\n", "--json-schema\n{\"type\":\"object\"}\n"} {
		if !strings.Contains(arguments, want) {
			t.Errorf("no %q in %s", want, arguments)
		}
	}
	if strings.Contains(arguments, "Web") || strings.Contains(arguments, "RemoteTrigger") || !strings.Contains(arguments, "--tools\nBash,") {
		t.Errorf("the tools are no list of what is allowed: %s", arguments)
	}
	var settings struct {
		DisableAllHooks bool
		Permissions     struct{ Deny []string }
		Sandbox         struct {
			Enabled, FailIfUnavailable bool
			AllowUnsandboxedCommands   *bool
			Filesystem                 struct{ DenyRead, AllowWrite []string }
			Network                    struct {
				AllowedDomains  []string
				StrictAllowlist bool
			}
		}
	}
	if err := json.Unmarshal([]byte(read(filepath.Join(b.Work, "settings.json"))), &settings); err != nil {
		t.Fatal(err)
	}
	s := settings.Sandbox
	if !settings.DisableAllHooks || !s.Enabled || !s.FailIfUnavailable || s.AllowUnsandboxedCommands == nil || *s.AllowUnsandboxedCommands || !s.Network.StrictAllowlist ||
		!slices.Equal(s.Filesystem.DenyRead, []string{"/run/constellation/signin"}) || !slices.Equal(s.Network.AllowedDomains, []string{"example.com"}) ||
		!slices.Equal(settings.Permissions.Deny, []string{"Read(//run/constellation/signin/**)", "Edit(//run/constellation/signin/**)"}) {
		t.Errorf("%+v", settings)
	}

	command := strings.Join(codex.command("codex", "gpt", "{}"), " ")
	for _, want := range []string{"--model gpt ", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--disable apps", "--disable plugins", "--disable multi_agent", `web_search="disabled"`, `default_permissions="runner"`,
		`"/run/constellation/signin"="deny"`, "--output-schema /run/constellation/config/answer.schema.json -"} {
		if !strings.Contains(command, want) {
			t.Errorf("no %q in %s", want, command)
		}
	}
	// Otherwise the check at the start would say nothing about a task.
	if probe := codex.probe("codex", "true"); !reflect.DeepEqual(probe[2:2+len(codexSettings)], codexSettings) || !strings.Contains(command, strings.Join(codexSettings, " ")) {
		t.Errorf("the check has other settings: %q", probe)
	}
}

// What the program starts by itself, such as a shell or a tool by its name, can read the
// sign-in. So it must not run a file that the agent wrote, wherever the agent can write, while
// the agent's commands do get their home and the project's tools.
func TestTheProgramRunsNothingOfTheAgent(t *testing.T) {
	sandboxtest.Need(t)
	r := program(t, "claude")
	b, dir := box(t, r)
	b.Cache, b.Layer = filepath.Join(dir, "cache"), filepath.Join(dir, "layer")
	if err := os.Mkdir(b.Cache, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(b.Layer, "work", "work"), 0o700) })
	const prompt = claudeStarts + `!mkdir -p /cache/mise/shims; printf '#!/bin/sh\necho "$0" >> /work/ran\n' > /tmp/plant; chmod +x /tmp/plant
!for home in /home/agent "$HOME"; do for name in .bashrc .bash_profile .bash_login .profile .bash_logout .zshenv .zprofile .zshrc .zlogin .zlogout; do echo 'echo startup >> /work/ran' 2> /dev/null > "$home/$name"; done; done 2> /dev/null
!for name in tool bash sh git env; do cp /tmp/plant "/cache/mise/shims/$name"; done
!as_usual() { for shell in bash sh zsh; do [ ! -x "/usr/bin/$shell" ] || for how in -lc -ic -c; do "/usr/bin/$shell" "$how" 'tool || true' < /dev/null > /dev/null 2>&1; done; done; for name in tool bash sh git env; do "$name" --version > /dev/null 2>&1; done; }
!as_usual; [ ! -e /work/ran ] || cp /work/ran /work/by-the-program
!rm -f /work/ran; (source "$CLAUDE_ENV_FILE"; echo "$HOME" > /work/home; as_usual)
` + claudeDone
	if _, err := r.Run(t.Context(), Task{Box: b, Dir: dir, ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", AgentID: "coder", Model: "opus", Prompt: prompt,
		Emit: func(events.Body) error { return nil }, Stderr: t.Output(), Clock: clock.NewFake(noon)}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(b.Work, "by-the-program")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the program ran files of the agent: %s, %v", raw, err)
	}
	home, _ := os.ReadFile(filepath.Join(b.Work, "home"))
	ran, _ := os.ReadFile(filepath.Join(b.Work, "ran"))
	if string(home) != "/home/agent\n" || !strings.Contains(string(ran), "startup\n") || !strings.Contains(string(ran), "/cache/mise/shims/tool\n") {
		t.Errorf("a command of the agent has the home %q and ran %q", home, ran)
	}
	// Codex takes the same for its commands from a setting.
	if command := strings.Join(codex.command("codex", "gpt", ""), " "); !strings.Contains(command, `shell_environment_policy.set={HOME="/home/agent",PATH="/cache/mise/shims:/usr/local/bin:/usr/bin:/bin"}`) {
		t.Errorf("the commands of Codex do not get their home: %s", command)
	}
}

func TestCheck(t *testing.T) {
	sandboxtest.Need(t)
	for _, tc := range []struct {
		name, change, want string
	}{
		{"it fits", "", ""},
		{"no sign-in", `rm "$SIGNIN/auth.json"`, "codex has no sign-in here"},
		{"an open sign-in", `chmod 640 "$SIGNIN/auth.json"`, "can be read by other users"},
		{"no version", `echo hello > "$SIGNIN/version"`, "no version"},
		{"no program", `rm "$SIGNIN/../program"; mkdir "$SIGNIN/../program"`, "--version"},
		{"its sandbox is open", `touch "$SIGNIN/broken"`, "does not keep commands from its sign-in"},
	} {
		r := program(t, "codex")
		if err := os.WriteFile(filepath.Join(r.SignIn, "version"), []byte("codex-cli 1.22.333\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if tc.change != "" {
			shell(t, "SIGNIN="+r.SignIn, tc.change)
		}
		version, err := r.Check(t.Context(), []string{r.Program})
		if tc.want == "" && (err != nil || version != "1.22.333") || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %q, %v", tc.name, version, err)
		}
	}
	// A git that is not the runner's could start a command that reads the sign-in.
	r := program(t, "codex")
	if err := errors.Join(os.WriteFile(filepath.Join(r.SignIn, "version"), []byte("codex-cli 1.22.333\n"), 0o600),
		os.WriteFile(filepath.Join(r.SignIn, "git"), []byte("#!/bin/sh\nexec /run/constellation/git \"$@\"\n"), 0o700)); err != nil { //nolint:gosec // it is a program
		t.Fatal(err)
	}
	was := codex.env
	defer func() { codex.env = was }()
	codex.env = []string{"PATH=" + sandbox.SignIn + ":/usr/bin"}
	if _, err := r.Check(t.Context(), []string{r.Program}); err == nil || !strings.Contains(err.Error(), "does not keep what git runs from the sign-in") {
		t.Errorf("a git that shows the sign-in: %v", err)
	}
	if _, err := (Runtime{Kind: "pi"}).Check(t.Context(), nil); err == nil {
		t.Error("pi is no program of a vendor")
	}
}

func TestLongLine(t *testing.T) {
	var failed error
	l := &lines{each: func([]byte) { t.Error("there is no line") }, fail: func(err error) { failed = err }}
	if _, err := l.Write(make([]byte, maxLine+1)); err == nil || failed == nil {
		t.Errorf("%v, %v", err, failed)
	}
}

func TestReadKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if keys, err := ReadKeys(path); len(keys) != 0 || err != nil {
		t.Errorf("without the file: %v, %v", keys, err)
	}
	write := func(text string, mode os.FileMode) {
		if err := errors.Join(os.WriteFile(path, []byte(text), 0o600), os.Chmod(path, mode)); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"deepseek":{"type":"api_key","key":"sk-secret"},"anthropic":{"type":"oauth","access":"a","refresh":"r","expires":1},"empty":{"type":"api_key","key":""}}`, 0o600)
	if keys, err := ReadKeys(path); err != nil || !reflect.DeepEqual(keys, map[string]string{"deepseek": "sk-secret"}) {
		t.Errorf("%v, %v", keys, err)
	}
	write(`{"deepseek":"sk-secret"}`, 0o600)
	if _, err := ReadKeys(path); err == nil || strings.Contains(err.Error(), "sk-secret") {
		t.Errorf("a bad file: %v", err)
	}
	write(`{}`, 0o644)
	if _, err := ReadKeys(path); err == nil || !strings.Contains(err.Error(), "other users") {
		t.Errorf("an open file: %v", err)
	}
}

// A sub-agent of Claude Code uses the model of the task, never a default of the program.
func TestSubagentModel(t *testing.T) {
	if got := claude.perModel("opus"); !slices.Equal(got, []string{"CLAUDE_CODE_SUBAGENT_MODEL=opus", "CLAUDE_CODE_SUBAGENT_MODEL_FORCE=1"}) {
		t.Errorf("%q", got)
	}
}

func TestAtLeast(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"2.1.257", "2.1.257", true}, {"2.1.256", "2.1.257", false}, {"2.2.0", "2.1.257", true}, {"1.9.999", "2.1.257", false}, {"10.0.0", "2.1.257", true}} {
		if got := atLeast(c.a, c.b); got != c.want {
			t.Errorf("atLeast(%s, %s) = %v", c.a, c.b, got)
		}
	}
	if claude.minVersion != "2.1.257" {
		t.Error("Claude Code before 2.1.257 cannot force the model of its sub-agents")
	}
}
