package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/schema/snapshot"
	"github.com/bketelsen/constellation/pkg/wire"
)

// These tests build hubd, runner and hub and run them as processes, with the real
// sidecar, git repositories on this machine and the scripted model. They wait on
// the Hub's event stream, on the programs' logs and on named pipes.

// patience ends a test that hangs. No test waits for it to pass.
const patience = 2 * time.Minute

// build compiles the programs once and returns their directory.
var build = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "constellation-programs-")
	if err != nil {
		return "", err
	}
	if out, err := exec.Command("go", "build", "-o", dir, "../hubd", "../hub", ".").CombinedOutput(); err != nil {
		return dir, fmt.Errorf("%w: %s", err, out)
	}
	return dir, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if dir, _ := build(); dir != "" {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

// logs collects what a program prints, and signals a wanted line.
type logs struct {
	mu   sync.Mutex
	text bytes.Buffer
	want *regexp.Regexp
	seen chan string // gets the first group of the first match
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text.Write(p)
	if m := l.want.FindSubmatch(l.text.Bytes()); m != nil && l.seen != nil {
		l.seen <- string(m[1])
		l.seen = nil
	}
	return len(p), nil
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// program is a running process.
type program struct {
	*exec.Cmd
	logs  *logs
	first string        // what its log had when it was ready
	ended chan struct{} // closed when it has ended, after which err is set
	err   error
}

// launch starts a program and waits until its log matches ready.
func launch(t *testing.T, ready string, env []string, name string, args ...string) *program {
	t.Helper()
	seen := make(chan string, 1)
	p := &program{Cmd: exec.Command(name, args...), logs: &logs{want: regexp.MustCompile(ready), seen: seen}, ended: make(chan struct{})}
	p.Env, p.Stdout, p.Stderr = env, p.logs, p.logs
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		p.err = p.Wait()
		close(p.ended)
	}()
	t.Cleanup(func() {
		_ = p.Process.Signal(syscall.SIGTERM)
		wait(t, p.ended, "the end of "+filepath.Base(name))
		if t.Failed() {
			t.Logf("%s:\n%s", filepath.Base(name), p.logs)
		}
	})
	select {
	case p.first = <-seen:
	case <-p.ended:
		t.Fatalf("%s ended: %v", name, p.err)
	case <-time.After(patience):
		t.Fatalf("%s is not ready", name)
	}
	return p
}

func wait[T any](t *testing.T, done <-chan T, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatalf("still waiting for %s", what)
	}
}

// system is a Hub with a client token.
type system struct {
	t       *testing.T
	dir, db string       // dir has the programs
	client  string       // the token
	address string       // of the Hub
	logs    *logs        // of the Hub
	store   *store.Store // of a Hub in this process
}

// newSystem starts a Hub. Its arguments add to those of hubd serve.
func newSystem(t *testing.T, args ...string) (*system, *program) {
	t.Helper()
	s := prepare(t)
	p := launch(t, `msg=listening address=(\S+)`, os.Environ(), filepath.Join(s.dir, "hubd"),
		append([]string{"serve", "-db", s.db, "-listen", "127.0.0.1:0"}, args...)...)
	s.address, s.logs = p.first, p.logs
	return s, p
}

// newStoppedSystem starts a Hub in this process. Its clock stands still until the
// test advances it, so no lease ends before that, however long the test takes.
// left gets the name of the first runner whose connection has ended: the Hub has
// then handled all that came from it.
func newStoppedSystem(t *testing.T, heartbeat time.Duration, options ...func(*hub.Hub)) (s *system, now *clock.Fake, left <-chan string) {
	t.Helper()
	s, now = prepare(t), clock.NewFake(time.Now())
	db, err := store.Open(t.Context(), s.db, now)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 1)
	s.logs = &logs{want: regexp.MustCompile(`msg="runner disconnected" runner=(\S+)`), seen: seen}
	h, err := hub.New(t.Context(), hub.Config{Store: db, Clock: now, Logger: slog.New(slog.NewTextHandler(s.logs, nil)),
		Limits: hub.Limits{Global: 4, Owner: 2, Project: 1}, Match: hub.MatchProject, Heartbeat: heartbeat})
	if err != nil {
		t.Fatal(err)
	}
	s.store = db
	for _, o := range options {
		o(h)
	}
	srv := httptest.NewServer(h.Handler())
	s.address = srv.Listener.Addr().String()
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	ended := make(chan error, 1)
	go func() { ended <- h.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		err := <-ended
		srv.CloseClientConnections()
		srv.Close()
		if err := errors.Join(err, db.Close()); err != nil {
			t.Error(err)
		}
		if t.Failed() {
			t.Logf("the Hub:\n%s", s.logs)
		}
	})
	return s, now, seen
}

// prepare builds the programs and makes a database with a client token.
func prepare(t *testing.T) *system {
	t.Helper()
	// Reading the directories makes go test run this again after a change there.
	for _, dir := range []string{"cmd", "internal", "pkg", "sidecar/src"} {
		if err := filepath.WalkDir(filepath.Join(sidecartest.Root(t), dir), func(_ string, _ fs.DirEntry, err error) error { return err }); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := build()
	if err != nil {
		t.Fatal(err)
	}
	s := &system{t: t, dir: dir, db: filepath.Join(t.TempDir(), "hub.db")}
	s.client = s.hubd("token", "client", "-db", s.db, "laptop")
	return s
}

func (s *system) hubd(args ...string) string {
	s.t.Helper()
	out, err := exec.Command(filepath.Join(s.dir, "hubd"), args...).Output()
	if err != nil {
		s.t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// register makes a runner's token. The logs must never have it.
func (s *system) register(name string) string {
	s.t.Helper()
	_, token, _ := strings.Cut(s.hubd("token", "runner", "-db", s.db, "-isolation", "sandbox", name), "\n")
	return token
}

// runner starts a runner with two slots and waits until the Hub has accepted it.
func (s *system) runner(token, hub, work string, flags ...string) *program {
	s.t.Helper()
	args := append([]string{"-hub", "http://" + hub, "-work", work, "-slots", "2"}, append(flags, sidecartest.Command(s.t)...)...)
	p := launch(s.t, `msg="(connected) to the Hub"`, append(os.Environ(), tokenVariable+"="+token), filepath.Join(s.dir, "runner"), args...)
	s.t.Cleanup(func() {
		if secret := strings.SplitN(token, "_", 4)[3]; strings.Contains(p.logs.String()+s.logs.String(), secret) {
			s.t.Error("a log has the runner's token")
		}
	})
	return p
}

func (s *system) request(method, path string, body io.Reader) *http.Response {
	s.t.Helper()
	req, err := http.NewRequestWithContext(s.t.Context(), method, "http://"+s.address+path, body)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.client)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// post sends a body and reads the answer, which must say that something is new.
func (s *system) post(path string, body, answer any) {
	s.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		s.t.Fatal(err)
	}
	resp := s.request(http.MethodPost, path, bytes.NewReader(raw))
	if err := json.NewDecoder(resp.Body).Decode(answer); err != nil || resp.StatusCode != http.StatusCreated {
		s.t.Fatalf("%s: status %d, %v", path, resp.StatusCode, err)
	}
}

// start saves a project and starts a task of it through the API.
func (s *system) start(name, remote string, steps ...sidecar.ModelScriptElem) *stream {
	s.t.Helper()
	spec := project.ProjectSpec{Project: project.Name(name), Owner: "acme", Repo: "file://" + remote}
	s.post("/v1/projects", api.ApplyProject{Spec: spec}, new(api.ProjectVersion))
	var task struct{ ID string }
	s.post("/v1/tasks", api.NewTask{Project: spec.Project, AgentID: "coder", Prompt: "go", Model: sidecartest.Scripted(steps...)}, &task)
	events := s.request(http.MethodGet, "/v1/events?stream=task/"+task.ID+"&stream=task-state/"+task.ID, nil).Body
	return &stream{s.t, events, bufio.NewScanner(events)}
}

// state asks the Hub for the state of its only task now. The event stream can be
// behind it.
func (s *system) state() events.TaskState {
	s.t.Helper()
	raw, err := io.ReadAll(s.request(http.MethodGet, "/v1/snapshot", nil).Body)
	if err != nil {
		s.t.Fatal(err)
	}
	var now snapshot.Snapshot
	if err := wire.Snapshot.Decode(raw, &now); err != nil || len(now.Tasks) != 1 {
		s.t.Fatalf("%v, want one task in %s", err, raw)
	}
	return now.Tasks[0].State
}

// stream is the event stream of one task.
type stream struct {
	t     *testing.T
	body  io.Closer
	lines *bufio.Scanner
}

// until reads to the first event that ends with the text: its type, and then the
// state and reason, or the text.
func (s *stream) until(want string) (seen []string) {
	s.t.Helper()
	timeout := time.AfterFunc(patience, func() { _ = s.body.Close() })
	defer timeout.Stop()
	for s.lines.Scan() {
		data, ok := strings.CutPrefix(s.lines.Text(), "data: ")
		if !ok {
			continue
		}
		var event events.Event
		if err := wire.Events.Decode([]byte(data), &event); err != nil {
			s.t.Fatal(err)
		}
		text := string(event.Type)
		switch event.Type {
		case events.EventTypeTaskState:
			var change events.TaskStateChange
			if err := wire.Events.Decode(event.Data, &change); err != nil {
				s.t.Fatal(err)
			}
			text += " " + string(change.State)
			if change.Reason != nil {
				text += " (" + *change.Reason + ")"
			}
		case events.EventTypeMessageCompleted:
			var message events.MessageCompleted
			if err := wire.Events.Decode(event.Data, &message); err != nil {
				s.t.Fatal(err)
			}
			text += " " + message.Text
		}
		if seen = append(seen, text); text == want {
			return seen
		}
	}
	s.t.Fatalf("the stream ended before %q: %v, %v", want, seen, s.lines.Err())
	return nil
}

// pipe is a named pipe. started closes when a process writes to it, and gone
// when no process has it open any more.
type pipe struct {
	path          string
	started, gone chan struct{}
}

func newPipe(t *testing.T) *pipe {
	t.Helper()
	p := &pipe{filepath.Join(t.TempDir(), "pipe"), make(chan struct{}), make(chan struct{})}
	if err := syscall.Mkfifo(p.path, 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		file, err := os.Open(p.path) // waits for the first writer
		if err != nil {
			return
		}
		_, _ = file.Read(make([]byte, 1))
		close(p.started)
		_, _ = io.Copy(io.Discard, file)
		_ = file.Close()
		close(p.gone)
	}()
	return p
}

func empty(t *testing.T, work string) {
	t.Helper()
	if dirs, err := filepath.Glob(filepath.Join(work, "constellation-task-*")); len(dirs) > 0 || err != nil {
		t.Errorf("%v stays in the work directory, %v", dirs, err)
	}
}

// A task from the API runs on a runner, and its events come from the stream.
// The agent's commands do not get the runner's token.
func TestTaskFromTheAPI(t *testing.T) {
	sidecartest.SeesProcesses(t)
	s, hubd := newSystem(t)
	work, seen := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	token := s.register("box")
	box := s.runner(token, s.address, work)

	// Before the first session: another program of this user cannot read the
	// environment that the runner started with, as it can that of the Hub.
	environ := func(p *program) error {
		_, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", p.Process.Pid))
		return err
	}
	if err := environ(hubd); err != nil {
		t.Errorf("the Hub's environment, which is not hidden: %v", err)
	}
	if err := environ(box); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("the runner's environment: %v, want no permission", err)
	}

	task := s.start("web", sidecartest.Remote(t, "main"), sidecartest.Bash(fmt.Sprintf(`exec >%s 2>&1; cat name.txt; env; cat .git/config; pid=$$
		while [ "$pid" != %d ]; do
			tr '\0' '\n' <"/proc/$pid/environ"; tr '\0' '\n' <"/proc/$pid/cmdline"
			pid=$(sed 's/.*) . \([0-9]*\) .*/\1/' "/proc/$pid/stat")
			[ -n "$pid" ] || { echo "lost the way"; exit; }
		done
		tr '\0' '\n' <"/proc/$pid/cmdline"; tr '\0' '\n' <"/proc/$pid/environ"
		grep -rhoE 'cst_[a-z]+_.*' %s; echo reached the runner`, seen, box.Process.Pid, work)), sidecartest.Text("all done"))
	got := strings.Join(task.until("task.state done"), "\n")
	for _, want := range []string{"task.state queued", "task.state running", "turn.started", "tool.started", "tool.finished", "message.completed all done", "turn.finished"} {
		if !strings.Contains(got, want) {
			t.Errorf("no event %q in\n%s", want, got)
		}
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	if out := string(raw); !strings.HasPrefix(out, "main\n") || !strings.HasSuffix(out, "environ: Permission denied\nreached the runner\n") {
		t.Error("the command did not reach the runner, or could read its environment")
	} else if strings.Contains(out, strings.SplitN(token, "_", 4)[3]) || strings.Contains(out, tokenVariable) {
		t.Error("the command saw the runner's token")
	}
	_ = box.Process.Signal(syscall.SIGTERM)
	wait(t, box.ended, "the runner")
	empty(t, work)
}

// hubEnv is the environment of the hub command.
func (s *system) hubEnv(address string) []string {
	return append(os.Environ(), "CONSTELLATION_CLIENT_TOKEN="+s.client, "CONSTELLATION_HUB=http://"+address)
}

// hub runs the hub command and returns what it prints.
func (s *system) hub(stdin string, args ...string) string {
	s.t.Helper()
	cmd := exec.CommandContext(s.t.Context(), filepath.Join(s.dir, "hub"), args...)
	cmd.Env, cmd.Stdin = s.hubEnv(s.address), strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.t.Fatalf("hub %q: %v\n%s", args, err, out)
	}
	return string(out)
}

// A task from the command line runs on a runner, and hub tail prints each of its
// events once, though its connection is lost in the middle.
func TestTaskFromTheCommandLine(t *testing.T) {
	s, _ := newSystem(t)
	s.runner(s.register("box"), s.address, t.TempDir())
	release := filepath.Join(t.TempDir(), "release")
	if err := syscall.Mkfifo(release, 0o600); err != nil {
		t.Fatal(err)
	}

	spec := "project: web\nowner: acme\nrepo: file://" + sidecartest.Remote(t, "main") + "\nrunner: {isolation: sandbox, labels: [os:linux]}\n"
	if got := s.hub(spec, "project", "apply", "-f", "-"); got != "web: saved as version 1\n" {
		t.Errorf("apply printed %q", got)
	}
	if got := s.hub(s.hub("", "project", "get", "web"), "project", "apply", "-f", "-"); got != "web: unchanged, still version 1\n" {
		t.Errorf("what get prints was applied as %q", got)
	}
	model, err := json.Marshal(sidecartest.Scripted(sidecartest.Bash(`printf 'one\033[2J\n'; cat `+release), sidecartest.Text("all done")))
	if err != nil {
		t.Fatal(err)
	}
	task := strings.TrimSpace(s.hub(string(model), "task", "new", "-project", "web", "-model-file", "-", "go"))

	way := newProxy(t, s.address)
	tail := launch(t, `(?m)^> (one)`, s.hubEnv(way.Addr().String()), filepath.Join(s.dir, "hub"), "tail", task)
	way.drop()
	if err := os.WriteFile(release, []byte("two\n"), 0o600); err != nil { // waits for the reader
		t.Fatal(err)
	}
	wait(t, tail.ended, "the end of hub tail")
	if tail.err != nil {
		t.Errorf("hub tail: %v", tail.err)
	}
	got := regexp.MustCompile(`after \d+ ms`).ReplaceAllString(tail.logs.String(), "after N ms")
	got = regexp.MustCompile(`(?m)^hub: the event stream broke .*$`).ReplaceAllString(got, "(broke)")
	want := "[queued]\n[leased]\n[running]\n$ bash {\"command\":\"printf 'one\\\\033[2J\\\\n'; cat " + release + "\"}\n" +
		"> one\\u001b[2J\n(broke)\n> two\n= ok after N ms\n| all done\n[done]\n"
	if got != want {
		t.Errorf("hub tail printed\n%s\nwant\n%s", got, want)
	}
}

// With one slot on the Hub, the second task waits until the first has finished,
// though the runner has a free slot.
func TestGlobalLimit(t *testing.T) {
	limits := filepath.Join(t.TempDir(), "limits.json")
	if err := os.WriteFile(limits, []byte(`{"global": 1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _ := newSystem(t, "-limits", limits)
	remote, release := sidecartest.Remote(t, "main"), filepath.Join(t.TempDir(), "release")
	if err := syscall.Mkfifo(release, 0o600); err != nil {
		t.Fatal(err)
	}
	s.runner(s.register("box"), s.address, t.TempDir())
	first := s.start("one", remote, sidecartest.Bash("cat "+release), sidecartest.Text("first"))
	first.until("tool.started")
	second := s.start("two", sidecartest.Remote(t, "main"), sidecartest.Text("second"))
	if got := second.until("task.state queued (global slot full)"); strings.Contains(strings.Join(got, "\n"), "running") {
		t.Errorf("the second task ran: %q", got)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil { // waits for the reader
		t.Fatal(err)
	}
	first.until("task.state done")
	second.until("task.state done")
}

// When a runner is killed or stopped in the middle of a task, its session ends
// at once. The task goes back to the queue when its lease ends, and the runner
// that was started again completes it.
func TestRunnerEnds(t *testing.T) {
	for name, signal := range map[string]syscall.Signal{"killed": syscall.SIGKILL, "stopped": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := newSystem(t, "-heartbeat", "1s")
			work, alive := t.TempDir(), newPipe(t)
			token := s.register("box")
			box := s.runner(token, s.address, work)
			task := s.start("web", sidecartest.Remote(t, "main"), sidecartest.Bash(fmt.Sprintf(`trap '' TERM HUP
				[ -e %[1]s.again ] && exit; touch %[1]s.again
				exec 9>%[1]s; setsid tail -f /dev/null & echo started >&9; exec tail -f /dev/null`, alive.path)), sidecartest.Text("done"))
			wait(t, alive.started, "the command")
			if err := box.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			wait(t, box.ended, "the runner")
			wait(t, alive.gone, "the end of the session")
			if signal == syscall.SIGTERM {
				if box.err != nil {
					t.Errorf("the stopped runner: %v", box.err)
				}
				empty(t, work)
			}
			again := s.runner(token, s.address, work)
			task.until("task.state queued (lease 1 of 3 lost)")
			task.until("task.state done")
			_ = again.Process.Signal(syscall.SIGTERM)
			wait(t, again.ended, "the runner")
			empty(t, work)
		})
	}
}

// proxy is a way to the Hub that the test can cut.
type proxy struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func newProxy(t *testing.T, hub string) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{Listener: ln}
	t.Cleanup(p.cut)
	go func() {
		for {
			near, err := ln.Accept()
			if err != nil {
				return
			}
			far, err := net.Dial("tcp", hub)
			if err != nil {
				_ = near.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, near, far)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(near, far) }()
			go func() { _, _ = io.Copy(far, near) }()
		}
	}()
	return p
}

// cut ends the connections and lets no new one in.
func (p *proxy) cut() {
	_ = p.Close()
	p.drop()
}

// drop ends the connections.
func (p *proxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.conns {
		_ = conn.Close()
	}
	p.conns = nil
}

// A runner that loses its connection ends its commands without the Hub, and
// pushes nothing once the Hub gives its task to another runner, though the
// commands push all the time, ignore SIGTERM and have left the sidecar's process
// group. That the runner does this one heartbeat before the Hub can, is the
// subject of TestTaskStopsOneHeartbeatBeforeTheLeaseEnds.
func TestLostLeaseEndsPushes(t *testing.T) {
	const heartbeat = 2 * time.Second
	s, now, left := newStoppedSystem(t, heartbeat)
	remote, alive := sidecartest.Remote(t, "main"), newPipe(t)
	way := newProxy(t, s.address)
	s.runner(s.register("cut"), way.Addr().String(), t.TempDir())
	task := s.start("web", remote, sidecartest.Bash(fmt.Sprintf(`trap '' TERM HUP
		[ -e %[1]s.again ] && exit; touch %[1]s.again; exec 9>%[1]s
		cat >push.sh <<'END'
			trap '' TERM HUP; n=0
			while n=$((n+1)); do
				git push --quiet origin "HEAD:refs/heads/$1/$n" || exit
				[ "$n" != 3 ] || [ "$1" != near ] || echo started >&9
			done
END
		setsid sh push.sh far & sh push.sh near`, alive.path)), sidecartest.Text("done"))
	wait(t, alive.started, "the pushes")

	way.cut()
	wait(t, left, "the Hub to see the cut")
	wait(t, alive.gone, "the end of the commands")
	refs := func() string { return sidecartest.Git(t, remote, "for-each-ref") }
	before := refs()
	// The lease ends only now, after the commands have ended and after this look at
	// the remote: no push can hide between the two.
	if state := s.state(); state != events.TaskStateRunning {
		t.Errorf("the task is %s when its commands have ended, want running", state)
	}
	now.Advance(3 * heartbeat)
	task.until("task.state queued (lease 1 of 3 lost)")
	if !strings.Contains(before, "/near/3\n") || !strings.Contains(before, "/far/") {
		t.Errorf("the commands did not push:\n%s", before)
	}
	s.runner(s.register("other"), s.address, t.TempDir())
	task.until("task.state done")
	if after := refs(); after != before {
		t.Errorf("%d new pushes after the commands had ended", strings.Count(after, "\n")-strings.Count(before, "\n"))
	}
}
