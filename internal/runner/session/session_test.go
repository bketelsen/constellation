package session

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

// These tests run the real sidecar and pi with the scripted model. The sidecar
// is the TypeScript source or the command in SIDECAR_CMD, see sidecartest.

func sidecarCommand(t *testing.T) []string { return sidecartest.Command(t) }

// withKeys adds model keys and a sidecar that can get them: the command in
// SIDECAR_KEYS_CMD, installed as on a real host (make test-keys), or else
// sidecarCommand with a copy of its program that this user cannot read.
func withKeys(t *testing.T, cfg Config, keys map[string]string) Config {
	t.Helper()
	cfg.ModelAuth = keys
	if cfg.Command = strings.Fields(os.Getenv("SIDECAR_KEYS_CMD")); len(cfg.Command) > 0 {
		return cfg
	}
	command := slices.Clone(sidecarCommand(t))
	if command[0] == "node" { // can be a script or a link of a version manager
		path, err := exec.Command("node", "-p", "process.execPath").Output()
		if err != nil {
			t.Fatal(err)
		}
		command[0] = strings.TrimSpace(string(path))
	}
	program := filepath.Join(t.TempDir(), "sidecar")
	// Not written by this process: a child that another test starts in the
	// meantime would hold the file open, and Linux runs no file that is open for writing.
	if out, err := exec.Command("cp", command[0], program).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := os.Chmod(program, 0o111); err != nil {
		t.Fatal(err)
	}
	command[0] = program
	cfg.Command, cfg.ownFiles = command, true
	return cfg
}

// checkout makes a git repository with one committed file, src/keep.txt.
func checkout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src/keep.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	git(t, dir, "add", ".")
	git(t, dir, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-q", "-m", "init")
	return dir
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

const taskID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

type step = sidecar.ModelScriptElem

func text(s string) step { return step{"text": s} }

func calls(calls ...map[string]any) step { return step{"toolCalls": calls} }

func bash(command string) map[string]any {
	return map[string]any{"name": "bash", "args": map[string]any{"command": command}}
}

// reflect makes the model answer with the tool results that it saw.
var reflect = step{"reflect": true}

func scripted(steps ...step) sidecar.Model {
	return sidecar.Model{Kind: sidecar.ModelKindScripted, Script: append([]step{}, steps...)}
}

func allow() sidecar.Verdict { return sidecar.Verdict{Verdict: sidecar.VerdictVerdictAllow} }

func allowAll(context.Context, sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
	return allow(), nil
}

func deny(reason string) sidecar.Verdict {
	return sidecar.Verdict{Verdict: sidecar.VerdictVerdictDeny, Reason: &reason}
}

func modify(args sidecar.VerdictArgs) sidecar.Verdict {
	return sidecar.Verdict{Verdict: sidecar.VerdictVerdictModify, Args: args}
}

// record keeps what a session reported. Read it after Prompt or Close returned.
type record struct {
	events []events.Body
	after  []sidecar.ToolAfterParams
}

func start(t *testing.T, cfg Config) (*Session, *record) {
	t.Helper()
	got := &record{}
	if cfg.Command == nil {
		cfg.Command = sidecarCommand(t)
	}
	cfg.Stderr = t.Output()
	cfg.TaskID, cfg.AgentID = taskID, "agent"
	if !slices.ContainsFunc(cfg.Env, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == "TMPDIR"
	}) {
		cfg.Env = append(cfg.Env, "TMPDIR="+t.TempDir())
	}
	onEvent := cfg.OnEvent
	cfg.OnEvent = func(event events.Body) error {
		got.events = append(got.events, event)
		if onEvent != nil {
			return onEvent(event)
		}
		return nil
	}
	cfg.OnToolAfter = func(call sidecar.ToolAfterParams) { got.after = append(got.after, call) }
	if cfg.Gate == nil {
		cfg.Gate = allowAll
	}
	s, err := Start(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, got
}

func data[T any](t *testing.T, event events.Body) T {
	t.Helper()
	var v T
	if err := wire.Events.Decode(event.Data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// A whole session: two turns in a git checkout, with each verdict in the first.
func TestSession(t *testing.T) {
	dir := checkout(t)
	gate := func(_ context.Context, call sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
		switch command, _ := call.Args["command"].(string); {
		case strings.HasPrefix(command, "rm "):
			return deny("rm is not allowed"), nil
		case strings.HasPrefix(command, "git push"):
			return modify(sidecar.VerdictArgs{"command": "echo not pushed"}), nil
		}
		return allow(), nil
	}
	s, got := start(t, Config{Dir: dir, Gate: gate, Model: scripted(
		step{"text": "Working on it.", "toolCalls": []map[string]any{
			bash("echo hello && git status --short"),
			bash("rm -rf src"),
			bash("git push origin main"),
			{"name": "write", "args": map[string]any{"path": "notes.txt", "content": "by the agent\n"}},
		}},
		reflect,
		text("second turn"),
	)})

	info := s.Info()
	var pkg struct{ Dependencies map[string]string }
	raw, err := os.ReadFile("../../../sidecar/package.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(strings.NewReader(string(raw))).Decode(&pkg); err != nil {
		t.Fatal(err)
	}
	if want := pkg.Dependencies["@earendil-works/pi-coding-agent"]; info.PiVersion != want || want == "" {
		t.Errorf("pi %s, want the pinned %s", info.PiVersion, want)
	}
	if want := []string{"read", "bash", "edit", "write"}; !slices.Equal(info.Tools, want) {
		t.Errorf("tools %v, want %v", info.Tools, want)
	}

	answer, err := s.Prompt("/not-a-command, but a prompt")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"4 tool results", "bash ok: hello", "bash ERROR: rm is not allowed", "bash ok: not pushed", "write ok"} {
		if !strings.Contains(answer, want) {
			t.Errorf("the model did not see %q:\n%s", want, answer)
		}
	}
	if status := git(t, dir, "status", "--short"); status != "?? notes.txt\n" {
		t.Errorf("git status %q, want only the new notes.txt", status)
	}
	if len(got.after) != 3 { // not the denied call
		t.Errorf("%d tool.after, want 3: %+v", len(got.after), got.after)
	}
	first := len(got.events)
	if answer, err = s.Prompt("again"); err != nil || answer != "second turn" {
		t.Errorf("second turn: %q, %v", answer, err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}

	for _, turn := range [][]events.Body{got.events[:first], got.events[first:]} {
		if turn[0].Type != events.EventTypeTurnStarted || turn[len(turn)-1].Type != events.EventTypeTurnFinished {
			t.Errorf("a turn goes from %s to %s", turn[0].Type, turn[len(turn)-1].Type)
		}
	}
	if owner := data[events.TurnStarted](t, got.events[0]); owner.AgentID != "agent" || string(owner.TaskID) != taskID {
		t.Errorf("turn.started %+v", owner)
	}
	status := map[events.ToolFinishedStatus]int{}
	deltas, messages := map[string]string{}, 0
	for _, event := range got.events[:first] {
		switch event.Type {
		case events.EventTypeTextDelta:
			delta := data[events.Delta](t, event)
			deltas[delta.MessageID] += delta.Delta
		case events.EventTypeMessageCompleted:
			messages++
			if message := data[events.MessageCompleted](t, event); deltas[message.MessageID] != message.Text {
				t.Errorf("deltas %q do not add up to the message %q", deltas[message.MessageID], message.Text)
			}
		case events.EventTypeToolFinished:
			status[data[events.ToolFinished](t, event).Status]++
		}
	}
	if messages != 2 || len(deltas) != 2 {
		t.Errorf("%d messages and deltas of %d, want 2", messages, len(deltas))
	}
	if status["ok"] != 3 || status["denied"] != 1 || len(status) != 2 {
		t.Errorf("tool.finished statuses %v, want 3 ok and 1 denied", status)
	}
}

// The checkout has no part in the system prompt, whatever its files are named.
func TestSystemPromptIsNotFromTheCheckout(t *testing.T) {
	const prompt = "You are a coding agent. A Constellation runner checks each of your tool calls before it runs."
	dir := checkout(t)
	if err := os.Mkdir(filepath.Join(dir, ".pi"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".pi/SYSTEM.md", ".pi/APPEND_SYSTEM.md", prompt} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("PLANTED"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := start(t, Config{Dir: dir, Model: scripted(step{"system": true})})
	if got, err := s.Prompt("go"); err != nil || !strings.Contains(got, prompt) || strings.Contains(got, "PLANTED") {
		t.Errorf("%q, %v", got, err)
	}
}

// pi's image library is part of the sidecar, and no file of the checkout takes its place.
func TestImageLibraryIsNotFromTheCheckout(t *testing.T) {
	dir := checkout(t)
	pixel, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "pixel.png"), pixel, 0o600), os.WriteFile(filepath.Join(dir, "photon_rs_bg.wasm"), []byte("planted"), 0o600)); err != nil {
		t.Fatal(err)
	}
	s, got := start(t, Config{Dir: dir, Model: scripted(calls(map[string]any{"name": "read", "args": map[string]any{"path": "pixel.png"}}), text("done"))})
	if _, err := s.Prompt("go"); err != nil {
		t.Fatal(err)
	}
	if len(got.after) != 1 || got.after[0].Output != "Read image file [image/png][image]" {
		t.Errorf("%+v", got.after)
	}
}

// The gate runs a call only for an allow, or a modify with valid arguments.
func TestGate(t *testing.T) {
	released := make(chan struct{})
	t.Cleanup(func() { close(released) })
	answer := func(v sidecar.Verdict) Gate {
		return func(context.Context, sidecar.ToolBeforeParams) (sidecar.Verdict, error) { return v, nil }
	}
	const original, changed = "original", "changed"
	for name, c := range map[string]struct {
		gate  Gate
		ran   string // the file that the call makes, or "" when it is blocked
		model string // what the model sees
	}{
		"allow":  {answer(allow()), original, "bash ok"},
		"deny":   {answer(deny("not today")), "", "bash ERROR: not today"},
		"modify": {answer(modify(sidecar.VerdictArgs{"command": "touch changed"})), changed, "bash ok"},
		// pi validates the same way: it turns "5" into 5.
		"modify with a coerced type":    {answer(modify(sidecar.VerdictArgs{"command": "touch changed", "timeout": "5"})), changed, "bash ok"},
		"modify with a wrong type":      {answer(modify(sidecar.VerdictArgs{"command": "touch changed", "timeout": "soon"})), "", "Blocked by the runner: modified args failed the bash schema (timeout"},
		"modify without a required arg": {answer(modify(sidecar.VerdictArgs{"timeout": 5})), "", "Blocked by the runner: modified args failed the bash schema (command"},
		"modify without args":           {answer(modify(nil)), "", "Blocked by the runner: invalid verdict"},
		"deny without a reason":         {answer(sidecar.Verdict{Verdict: sidecar.VerdictVerdictDeny}), "", "Blocked by the runner: invalid verdict"},
		"empty verdict":                 {answer(sidecar.Verdict{}), "", "Blocked by the runner: invalid verdict"},
		"unknown verdict":               {answer(sidecar.Verdict{Verdict: "maybe"}), "", "Blocked by the runner: invalid verdict"},
		"error": {func(context.Context, sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
			return allow(), errors.New("policy broke")
		}, "", "Blocked by the runner: tool gate: policy broke"},
		"timeout": {func(context.Context, sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
			<-released
			return allow(), nil
		}, "", "Blocked by the runner: no answer within 50 ms"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := checkout(t)
			cfg := Config{Dir: dir, Gate: c.gate, Model: scripted(calls(bash("touch original")), reflect)}
			if name == "timeout" {
				cfg.GateTimeout = 50 * time.Millisecond
			}
			s, got := start(t, cfg)
			answer, err := s.Prompt("go")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(answer, c.model) {
				t.Errorf("the model saw %q, want %q", answer, c.model)
			}
			for _, file := range []string{original, changed} {
				if exists(t, filepath.Join(dir, file)) != (file == c.ran) {
					t.Errorf("file %s: want only %q", file, c.ran)
				}
			}
			status, after := events.ToolFinishedStatus("denied"), 0
			if c.ran != "" {
				status, after = "ok", 1
			}
			for _, event := range got.events {
				if event.Type == events.EventTypeToolFinished {
					if end := data[events.ToolFinished](t, event); end.Status != status {
						t.Errorf("tool.finished says %s, want %s", end.Status, status)
					}
				}
			}
			if len(got.after) != after {
				t.Errorf("%d tool.after, want %d", len(got.after), after)
			}
		})
	}
}

// The model can send arguments that no reader of the wire accepts. Only that
// call fails, before the gate, and the session goes on.
func TestArgumentsThatCannotBeSent(t *testing.T) {
	for name, c := range map[string]struct{ tool, args, reason string }{
		"line limit of read":        {"read", `{"path": "src/keep.txt", "limit": 1e300}`, "limit is 1e+300"},
		"line limit as text":        {"read", `{"path": "src/keep.txt", "limit": "1e300"}`, "limit is 1e+300"}, // pi makes it a number
		"number beyond float64":     {"bash", `{"command": "touch ran", "x": 1e400}`, "x is Infinity"},
		"nested number":             {"bash", `{"command": "touch ran", "x": [{"y": {"z": -9007199254740993}}]}`, "z is -9007199254740992"},
		"keys that Go reads as one": {"bash", `{"command": "touch ran", "x": {"\ud800": 1, "\ud801": 2}}`, "is not valid Unicode"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := checkout(t)
			var gated []string
			s, got := start(t, Config{
				Dir:   dir,
				Model: scripted(calls(map[string]any{"name": c.tool, "argsText": c.args}), calls(bash("echo next")), reflect),
				Gate: func(_ context.Context, call sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
					gated = append(gated, fmt.Sprint(call.Args))
					return allow(), nil
				},
			})
			if answer, err := s.Prompt("go"); err != nil || !strings.Contains(answer, "bash ok: next") {
				t.Fatalf("the next call: %q, %v", answer, err)
			}
			if err := s.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			if want := []string{"map[command:echo next]"}; !slices.Equal(gated, want) {
				t.Errorf("the gate saw %q, want only %q", gated, want)
			}
			if exists(t, filepath.Join(dir, "ran")) || len(got.after) != 1 {
				t.Errorf("the call ran: %+v", got.after)
			}
			var ends []events.ToolFinished
			for _, event := range got.events {
				if event.Type == events.EventTypeToolFinished {
					ends = append(ends, data[events.ToolFinished](t, event))
				}
			}
			if len(ends) != 2 || ends[0].Status != "error" || !strings.Contains(ends[0].Summary, c.reason) || ends[1].Status != "ok" {
				t.Errorf("tool.finished %+v, want an error with %q, then ok", ends, c.reason)
			}
		})
	}
}

func TestSecondPromptIsRefused(t *testing.T) {
	var s *Session
	var second error
	s, _ = start(t, Config{
		Dir: checkout(t), Model: scripted(calls(bash("true")), text("done"), text("next")),
		Gate: func(context.Context, sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
			_, second = s.Prompt("second") // the first prompt waits for this verdict
			return allow(), nil
		},
	})
	if answer, err := s.Prompt("first"); err != nil || answer != "done" {
		t.Errorf("first prompt: %q, %v", answer, err)
	}
	var refused *Error
	if !errors.As(second, &refused) || refused.Code != CodePromptBusy {
		t.Errorf("second prompt: %v, want code %d", second, CodePromptBusy)
	}
	if answer, err := s.Prompt("third"); err != nil || answer != "next" {
		t.Errorf("a prompt after the first: %q, %v", answer, err)
	}
}

// A failed model request fails the prompt and leaves the session usable.
func TestModelFails(t *testing.T) {
	s, got := start(t, Config{Dir: checkout(t), Model: scripted()})
	var failure *Error
	if _, err := s.Prompt("go"); !errors.As(err, &failure) || failure.Code != -32000 {
		t.Errorf("Prompt: %v, want code -32000", err)
	}
	if end := got.events[len(got.events)-1]; end.Type != events.EventTypeTurnFinished {
		t.Errorf("the turn ends with %s", end.Type)
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// Losing the runner while a call waits for its verdict blocks the call.
func TestLostRunnerBlocksCall(t *testing.T) {
	dir := checkout(t)
	var s *Session
	s, _ = start(t, Config{
		Dir: dir, Model: scripted(calls(bash("touch ran")), text("never")),
		Gate: func(context.Context, sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
			_ = s.stdin.Close()
			return allow(), nil
		},
	})
	if _, err := s.Prompt("go"); err == nil {
		t.Error("Prompt succeeded without a connection")
	}
	if exists(t, filepath.Join(dir, "ran")) {
		t.Error("the call ran")
	}
}

func TestUnknownTool(t *testing.T) {
	s, err := Start(t.Context(), Config{
		Command: sidecarCommand(t), Dir: checkout(t), Stderr: t.Output(), TaskID: taskID, AgentID: "agent",
		Model: scripted(), Tools: []string{"read", "nope"}, Gate: allowAll,
	})
	if err == nil {
		_ = s.Close()
		t.Fatal("Start accepted an unknown tool")
	}
	if !strings.Contains(err.Error(), "unknown tools: nope") {
		t.Error(err)
	}
}
