//go:build unix

package pluginhost

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/extension"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

// patience ends a test that hangs. No test waits for it to pass.
const patience = 30 * time.Second

// signal lets goroutines wait until something that they can see is true.
type signal struct {
	mu   sync.Mutex
	cond *sync.Cond
	over bool
}

func (s *signal) init(t *testing.T) {
	s.cond = sync.NewCond(&s.mu)
	timer := time.AfterFunc(patience, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.over = true
		s.cond.Broadcast()
	})
	t.Cleanup(func() { timer.Stop() })
}

func (s *signal) until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for !ok() {
		if s.over {
			t.Fatalf("no %s", what)
		}
		s.cond.Wait()
	}
}

// steps is a fake clock that knows what is waited for, so a test moves it only
// when the code under test waits.
type steps struct {
	signal
	*clock.Fake
	asked []time.Time
}

func (s *steps) At(at time.Time) <-chan time.Time {
	ch := s.Fake.At(at)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, at)
	s.cond.Broadcast()
	return ch
}

// pass waits until something waits for d from now, and lets that time pass.
func (s *steps) pass(t *testing.T, d time.Duration) {
	t.Helper()
	s.passAll(t, d, 1)
}

// passAll is pass for n that wait.
func (s *steps) passAll(t *testing.T, d time.Duration, n int) {
	t.Helper()
	at := s.Now().Add(d)
	s.until(t, "wait of "+d.String(), func() bool {
		found := 0
		for _, asked := range s.asked {
			if asked.Equal(at) {
				found++
			}
		}
		return found >= n
	})
	s.Advance(d)
}

type logText struct {
	signal
	text bytes.Buffer
}

func (l *logText) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer l.cond.Broadcast()
	return l.text.Write(p)
}

func (l *logText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// rig is a host with approved plugins on a real database.
type rig struct {
	t        *testing.T
	db       *store.Store
	clock    *steps
	log      *logText
	registry *extension.Registry
	dirs     map[string]string
	stop     func()
	ended    chan struct{}
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, clock: &steps{Fake: clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))}, log: &logText{}, dirs: map[string]string{}}
	r.clock.init(t)
	r.log.init(t)
	var err error
	if r.db, err = store.Open(t.Context(), filepath.Join(t.TempDir(), "hub.db"), r.clock.Fake); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.db.Close(); err != nil {
			t.Error(err)
		}
		if t.Failed() {
			t.Logf("the log:\n%s", r.log)
		}
	})
	return r
}

const permissions = "permissions: {hub: [tasks.read]}\n"

// install approves a plugin that behaves as the arguments say.
func (r *rig) install(id, more string, args ...string) {
	r.t.Helper()
	program, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	dir := r.t.TempDir()
	if err := os.Symlink(program, filepath.Join(dir, "program")); err != nil {
		r.t.Fatal(err)
	}
	manifest := fmt.Sprintf("id: %s\nversion: 0.1.0\nprotocolVersion: 1\ncommand: ./program plugin %s\nprovides: [subscriber]\nsubscribes: [task.state]\n%s", id, strings.Join(args, " "), more)
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(manifest), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := r.db.ApprovePlugin(r.t.Context(), store.Plugin{ID: id, Dir: dir, Manifest: []byte(manifest)}); err != nil {
		r.t.Fatal(err)
	}
	r.dirs[id] = dir
}

// run starts the host. The returned function stops it and waits for its end.
func (r *rig) run() {
	r.t.Helper()
	logger := slog.New(slog.NewTextHandler(r.log, nil))
	ctx, stop := context.WithCancel(context.Background())
	var err error
	if r.registry, err = extension.New(ctx, r.db, logger); err != nil {
		r.t.Fatal(err)
	}
	host, err := New(ctx, Config{Store: r.db, Registry: r.registry, Clock: r.clock, Logger: logger})
	if err != nil {
		r.t.Fatal(err)
	}
	r.ended = make(chan struct{})
	go func() {
		defer close(r.ended)
		host.Run(ctx)
	}()
	r.stop = stop
	r.t.Cleanup(func() {
		stop()
		r.end()
	})
}

func (r *rig) end() {
	select {
	case <-r.ended:
	case <-time.After(patience):
		r.t.Error("the host does not stop")
	}
}

// states waits until the plugin has had n states and returns them.
func (r *rig) states(id string, n int) []string {
	r.t.Helper()
	late := time.After(patience)
	for {
		changed := r.db.Changed()
		entries, err := r.db.EventsAfter(r.t.Context(), 0, []string{"plugin/" + id}, 100)
		if err != nil {
			r.t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			var change events.PluginState
			if err := wire.Events.Decode(e.Event.Data, &change); err != nil {
				r.t.Fatal(err)
			}
			text := string(change.State)
			if change.Reason != nil {
				text += ": " + *change.Reason
			}
			out = append(out, text)
		}
		if len(out) >= n {
			return out
		}
		select {
		case <-changed:
		case <-late:
			r.t.Fatalf("the states of %s are %q, want %d", id, out, n)
		}
	}
}

func (r *rig) logged(id, text string) {
	r.t.Helper()
	line := regexp.MustCompile(`plugin=` + id + ` .*` + regexp.QuoteMeta(text))
	r.log.until(r.t, text+" from "+id, func() bool { return line.Match(r.log.text.Bytes()) })
}

// task reports a state of a task, as the Hub does.
func (r *rig) task(state events.TaskState) {
	r.t.Helper()
	if _, err := r.db.Append(r.t.Context(), "task-state/01JF8Z5Y0Q4M3V7K2N6P9R1T3X", events.EventTypeTaskState, events.TaskStateChange{State: state}); err != nil {
		r.t.Fatal(err)
	}
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A plugin gets the events that it registered for, through the same registry as
// a subscriber that is built into the Hub. It is asked for its health, and asked
// to end.
func TestLife(t *testing.T) {
	r := newRig(t)
	r.task(events.TaskStateDone) // before the Hub started, so nobody hears of it
	r.install("guard", "", "good")
	r.run()
	built := &builtIn{got: make(chan string, 10)}
	remove, err := r.registry.Subscribe(built)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	equal(t, r.states("guard", 2), "starting", "ready")
	r.task(events.TaskStateQueued)
	r.logged("guard", "event queued")
	if got := <-built.got; got != `{"state":"queued"}` {
		t.Errorf("the built-in subscriber got %s", got)
	}
	r.clock.pass(t, pingEvery)
	r.logged("guard", "ping")
	r.stop()
	r.end()
	r.logged("guard", "bye")
	equal(t, r.states("guard", 2), "starting", "ready")
	if strings.Contains(r.log.String(), "event done") {
		t.Error("the plugin got an event from before the Hub started")
	}
}

type builtIn struct{ got chan string }

func (b *builtIn) Name() string               { return "built-in" }
func (b *builtIn) Events() []events.EventType { return []events.EventType{events.EventTypeTaskState} }
func (b *builtIn) Deliver(_ context.Context, ev events.Event) error {
	b.got <- string(ev.Data)
	return nil
}

// A plugin that crashes is started again, each time later, and disabled after
// the fifth crash in a row. Another plugin does not notice.
func TestCrashes(t *testing.T) {
	r := newRig(t)
	r.install("guard", "", "exit")
	r.install("other", "", "named", "other")
	r.run()
	const crashed = "crashed: initialize: it ended: exit status 3"
	for i, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
		if got := r.states("guard", 2*i+2); len(got) != 2*i+2 || got[2*i+1] != crashed {
			t.Fatalf("the states are %q", got)
		}
		r.clock.pass(t, wait)
	}
	equal(t, r.states("guard", 11)[8:], "starting", crashed, "disabled: it crashed 5 times in a row; the Hub tries again at its next start")
	r.logged("guard", `cannot go on: \\u001b[31mred`)
	r.task(events.TaskStateRunning)
	r.logged("other", "event running")
	equal(t, r.states("other", 2), "starting", "ready")
}

// Crashes count as in a row until the plugin was ready for ten minutes. What it
// already got does not come again.
func TestSteadyPluginStartsOver(t *testing.T) {
	r := newRig(t)
	r.install("guard", "", "good")
	r.run()
	r.states("guard", 2)
	r.task(events.TaskStateFailed) // makes the plugin exit
	equal(t, r.states("guard", 3)[2:], "crashed: it ended: exit status 3")
	r.clock.pass(t, backoff)
	r.states("guard", 5)
	for range steadyTime / pingEvery {
		r.clock.pass(t, pingEvery)
	}
	r.task(events.TaskStateFailed)
	r.states("guard", 6)
	r.clock.pass(t, backoff) // and not twice as long
	equal(t, r.states("guard", 8)[6:], "starting", "ready")
	r.task(events.TaskStateQueued)
	r.logged("guard", "event queued")
	if n := strings.Count(r.log.String(), "event failed"); n != 2 {
		t.Errorf("the plugin got its 2 events %d times", n)
	}
}

// A plugin that does not answer counts as crashed, and holds up neither the log
// nor the other plugins.
func TestHangs(t *testing.T) {
	r := newRig(t)
	r.install("guard", "", "deaf")
	r.install("other", "", "named", "other")
	r.run()
	r.states("guard", 2)
	r.states("other", 2)
	// More than a pipe holds, so the Hub cannot write it all to the deaf one.
	big := strings.Repeat("x", 200_000)
	for range 4 {
		if _, err := r.db.Append(t.Context(), "task-state/x", events.EventTypeTaskState, events.TaskStateChange{State: events.TaskStateQueued, Reason: &big}); err != nil {
			t.Fatal(err)
		}
	}
	r.task(events.TaskStateDone)
	r.logged("other", "event done")
	r.clock.passAll(t, pingEvery, 2)
	r.clock.passAll(t, pingTime, 2)
	equal(t, r.states("guard", 3), "starting", "ready", "crashed: ping: no answer in time")
}

func TestHangsAtStart(t *testing.T) {
	r := newRig(t)
	r.install("guard", "", "mute")
	r.run()
	r.clock.pass(t, startTime)
	equal(t, r.states("guard", 2), "starting", "crashed: initialize: no answer in time")
}

// What the plugin answers must be what the user approved. Starting it again
// would not help, so it is disabled at once.
func TestNotAsApproved(t *testing.T) {
	for behavior, want := range map[string]string{
		"wrong-id":      "disabled: it says that it is other 0.1.0, and its manifest says guard 0.1.0",
		"wrong-version": `disabled: it says that it is guard 2\u001b[2J, and its manifest says guard 0.1.0`,
		"wrong-event":   "disabled: it registers for the event text.delta, which its manifest does not declare",
		"wrong-hook":    "disabled: it registers the hook task.queued, which its manifest does not declare",
	} {
		r := newRig(t)
		r.install("guard", "", behavior)
		r.run()
		equal(t, r.states("guard", 2), "starting", want)
		r.end()
	}
}

// Without a valid approval of this very manifest no process starts.
func TestNotApproved(t *testing.T) {
	for name, tc := range map[string]struct {
		more   string
		change func(r *rig) error
		want   string
	}{
		"changed": {"", func(r *rig) error {
			return os.WriteFile(filepath.Join(r.dirs["guard"], ManifestFile), []byte("id: guard\n"), 0o600)
		}, "disabled: plugin.yaml is not the one that was approved; approve the plugin again"},
		"changed while it ran": {"", nil, "disabled: plugin.yaml is not the one that was approved; approve the plugin again"},
		"gone":                 {"", func(r *rig) error { return os.Remove(filepath.Join(r.dirs["guard"], ManifestFile)) }, "disabled: cannot read its manifest: "},
		"secrets":              {"permissions: {secrets: [API_KEY]}\n", nil, "disabled: permissions.secrets: this Hub cannot hand over secrets yet, so the plugin would run without them"},
		"hooks":                {"hooks: [tool.before]\n", nil, "disabled: the approved manifest is not valid for this Hub: "},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.install("guard", tc.more, "good")
			if tc.change != nil {
				if err := tc.change(r); err != nil {
					t.Fatal(err)
				}
			}
			r.run()
			n := 1
			if strings.Contains(name, "ran") {
				r.states("guard", 2)
				if err := os.WriteFile(filepath.Join(r.dirs["guard"], ManifestFile), []byte("id: guard\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				r.task(events.TaskStateFailed)
				r.states("guard", 3)
				r.clock.pass(t, backoff)
				n = 4
			}
			if got := r.states("guard", n); len(got) != n || !strings.HasPrefix(got[n-1], tc.want) {
				t.Errorf("the states are %q, want %q at the end", got, tc.want)
			}
			r.end()
		})
	}
}

func TestApprovalRemoved(t *testing.T) {
	r := newRig(t)
	r.install("guard", "", "good")
	r.run()
	r.states("guard", 2)
	if err := r.db.RemovePlugin(t.Context(), "guard"); err != nil {
		t.Fatal(err)
	}
	r.task(events.TaskStateFailed)
	r.states("guard", 3)
	r.clock.pass(t, backoff)
	equal(t, r.states("guard", 4)[3:], "disabled: its approval was removed")
}

// After a line that is not in the protocol nothing of the plugin counts.
func TestProtocolBreaks(t *testing.T) {
	for line, want := range map[string]string{
		`hello`:                                 "crashed: it broke the protocol: a line that is no message",
		`{"jsonrpc":"2.0","id":99,"result":{}}`: "crashed: it broke the protocol: an answer to the unknown request 99",
		`{"jsonrpc":"2.0","id":1,"method":"ping","params":{}}`:   "crashed: it broke the protocol: only the Hub sends ping",
		`{"jsonrpc":"2.0","id":1,"id":1,"method":"ping"}`:        "crashed: it broke the protocol: a line that is no message",
		`{"jsonrpc":"2.0","id":2,"error":{"code":1,"message":1}`: "crashed: it broke the protocol: a line that is no message",
	} {
		r := newRig(t)
		r.install("guard", "", "write", line)
		r.run()
		if got := r.states("guard", 3); !strings.HasPrefix(got[2], want) || len(got[2]) > 2*maxText {
			t.Errorf("%s: the states are %q", line, got)
		}
	}
	r := newRig(t)
	r.install("guard", "", "long")
	r.run()
	equal(t, r.states("guard", 3)[2:], "crashed: cannot read its output: bufio.Scanner: token too long")
}

// A plugin may ask only for what its approved manifest has. A refusal ends
// neither the plugin nor the others.
func TestHubCall(t *testing.T) {
	r := newRig(t)
	id := r.createTask()
	call := func(api, params string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":"a","method":"hub.call","params":{"api":%q%s}}`, api, params)
	}
	get := call("tasks.get", `,"params":{"taskId":"`+id+`"}`)
	for name, tc := range map[string]struct{ more, line, want string }{
		"granted":    {permissions, get, `{"id":"` + id + `","owner":"acme","project":"web","reason":"","state":"queued"}`},
		"not-asked":  {"", get, `{"code":-32003,"message":"tasks.get needs the permission tasks.read, which the approved manifest does not have"}`},
		"no-api":     {permissions, call("secrets.get", ""), `{"code":-32003,"message":"no permission gives secrets.get"}`},
		"no-task":    {permissions, call("tasks.get", `,"params":{"taskId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3X"}`), `{"code":-32602,"message":"no task 01JF8Z5Y0Q4M3V7K2N6P9R1T3X"}`},
		"bad-params": {permissions, call("tasks.get", ""), `{"code":-32602,`},
	} {
		r.install(name, tc.more, "write-as", name, strings.ReplaceAll(tc.line, " ", ""))
		defer r.logged(name, "answer "+strings.ReplaceAll(tc.want, `"`, `\"`))
		defer r.logged(name, "event running")
	}
	r.run()
	for _, name := range []string{"granted", "not-asked", "no-api", "no-task", "bad-params"} {
		equal(t, r.states(name, 2), "starting", "ready")
	}
	r.task(events.TaskStateRunning)
}

func (r *rig) createTask() string {
	r.t.Helper()
	spec := project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://example.com/web.git", Branch: "main"}
	if _, _, err := r.db.ApplyProject(r.t.Context(), spec, "laptop", "test"); err != nil {
		r.t.Fatal(err)
	}
	task, err := r.db.CreateTask(r.t.Context(), api.NewTask{Project: "web", AgentID: "coder", Prompt: "hi", Model: sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{}}}, store.UserStarted)
	if err != nil {
		r.t.Fatal(err)
	}
	return task.ID
}

// A plugin gets an allow list of the Hub's environment.
func TestEnvironment(t *testing.T) {
	t.Setenv("CONSTELLATION_TOKEN", "cst_client_x")
	t.Setenv("LANG", "C.UTF-8")
	r := newRig(t)
	r.install("guard", "", "env")
	r.run()
	r.logged("guard", "LANG=C.UTF-8")
	r.states("guard", 2)
	if strings.Contains(r.log.String(), "cst_client") {
		t.Error("the plugin got a variable that is not on the list")
	}
}

// What a plugin started ends with it, also when that holds the plugin's output
// open.
func TestProcessGroup(t *testing.T) {
	r := newRig(t)
	fifo := filepath.Join(t.TempDir(), "held")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	r.install("guard", "", "child", fifo)
	r.run()
	held := make(chan error, 1)
	opened := make(chan struct{})
	go func() {
		f, err := os.Open(fifo) // returns when the child has it open
		close(opened)
		if err == nil {
			_, err = io.ReadAll(f) // returns when the child is gone
		}
		held <- err
	}()
	select {
	case <-opened:
	case <-time.After(patience):
		t.Fatal("the plugin's child did not start")
	}
	r.states("guard", 2)
	r.task(events.TaskStateFailed) // the plugin exits, its child does not
	r.logged("guard", "event failed")
	r.clock.pass(t, pingEvery)
	r.clock.pass(t, pingTime)
	// The Hub sees it when the ping cannot be written, or else gets no answer.
	if got := r.states("guard", 3)[2]; !strings.HasPrefix(got, "crashed: ping: ") {
		t.Errorf("the plugin is %s", got)
	}
	select {
	case err := <-held:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(patience):
		t.Error("the plugin's child is still there")
	}
}

// A plugin that does not want to end holds the Hub up for a limited time.
func TestStopsStubbornPlugin(t *testing.T) {
	r := newRig(t)
	r.install("guard", "", "stay")
	r.run()
	r.states("guard", 2)
	r.stop()
	r.logged("guard", "no")
	r.clock.pass(t, stopTime)
	r.end()
}

// A plugin that answered shutdown and closed its output can still be at work. The
// Hub waits for its process, not for its output, and for a limited time.
func TestStopWaitsForExit(t *testing.T) {
	for name, finishes := range map[string]bool{"finishes": true, "hangs": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			gate, saved := filepath.Join(t.TempDir(), "gate"), filepath.Join(t.TempDir(), "saved")
			if err := syscall.Mkfifo(gate, 0o600); err != nil {
				t.Fatal(err)
			}
			// Open for both, so that neither side waits for the other to open it.
			hold, err := os.OpenFile(gate, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hold.Close() }()
			r.install("guard", "", "finish", gate, saved)
			r.run()
			r.states("guard", 2)
			r.stop()
			r.logged("guard", "step 0.")
			if finishes { // and the clock stands still
				for step := range finishSteps {
					r.logged("guard", fmt.Sprintf("step %d.", step))
					if _, err := hold.Write([]byte{1}); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				r.clock.pass(t, stopTime)
			}
			r.end()
			if _, err := os.Stat(saved); (err == nil) != finishes {
				t.Errorf("the plugin's last work: %v", err)
			}
		})
	}
}

// A plugin that writes a lot to stderr cannot fill the Hub's log.
func TestStderrIsLimited(t *testing.T) {
	log := &logText{}
	log.init(t)
	c := clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	b := &budget{clock: c, logger: slog.New(slog.NewTextHandler(log, nil))}
	logStderr(strings.NewReader(strings.Repeat("y", 100_000)+"\n"+strings.Repeat("x\n", logLines+4)), b)
	text := log.String()
	if n := strings.Count(text, "line=x"); n != logLines-1 || len(text) > 20_000 || !strings.Contains(text, "lines=5") {
		t.Errorf("%d lines in %d bytes:\n%s", n, len(text), text)
	}
	b.info("again", "in", "the same minute")
	c.Advance(logWindow)
	b.info("later")
	if text := log.String(); !strings.Contains(text, "later") {
		t.Errorf("nothing more is logged:\n%s", text)
	}
}
