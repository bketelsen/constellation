package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const fakeStallSignal = "FAKE_SIDECAR_STALLED\n"

// fakeStall tells a test that the fake sidecar has reached the stall it waits
// for, when the test asked for the signal.
func fakeStall() {
	if os.Getenv("FAKE_SIDECAR_SIGNAL") == "1" {
		fmt.Fprint(os.Stderr, fakeStallSignal)
	}
}

// fakeBlock blocks without a timer on every platform until the supervisor
// kills the process.
func fakeBlock() {
	r, w, err := os.Pipe()
	if err != nil {
		os.Exit(4)
	}
	defer func() { _ = w.Close() }()
	_, _ = io.Copy(io.Discard, r)
}

// TestMain makes the test binary a fake sidecar when FAKE_SIDECAR is set. The
// fake answers each request with the lines that FAKE_SIDECAR gives for its
// method, so that a test can send what the real sidecar never sends.
func TestMain(m *testing.M) {
	script := os.Getenv("FAKE_SIDECAR")
	if script == "" {
		os.Exit(m.Run())
	}
	if script == "NEVER_READ" {
		fakeStall()
		fakeBlock()
	}
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		for _, rule := range strings.Split(script, "\n") {
			method, answer, _ := strings.Cut(rule, " ")
			if !strings.Contains(lines.Text(), `"method":"`+method+`"`) {
				continue
			}
			switch answer {
			case "DIE":
				os.Exit(3)
			case "HANG":
				fakeStall()
				_ = os.Stdin.Close()
				fakeBlock()
			case "LEFTOVER":
				// The test pauses the supervisor. Kill it only once Start
				// closes stdin after the handshake timeout.
				pid := os.Getppid()
				fmt.Fprintf(os.Stderr, "supervisor %d\n", pid)
				_, _ = io.Copy(io.Discard, os.Stdin)
				if syscall.Kill(pid, syscall.SIGKILL) != nil {
					os.Exit(5)
				}
				os.Exit(0)
			case "KILLSUPERVISOR":
				if err := leaveStdoutOpen(); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(5)
				}
			default:
				fmt.Println(answer)
			}
		}
	}
	os.Exit(0)
}

const (
	fakeReady = `initialize {"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"piVersion":"1","piReportedVersion":"1","node":"v","model":"m/m","tools":[]}}` + "\n"
	fakeDone  = `shutdown {"jsonrpc":"2.0","id":2,"result":{}}`
	delta     = `"ts":"2026-01-02T03:04:05Z","type":"text.delta","data":{"messageId":"m","delta":"d"}`
)

func startFake(t *testing.T, script string, change func(*Config)) (*Session, error) {
	t.Helper()
	return startFakeIn(t.Context(), t, script, change)
}

func startFakeIn(ctx context.Context, t *testing.T, script string, change func(*Config)) (*Session, error) {
	t.Helper()
	cfg := Config{
		Command: []string{os.Args[0]}, Dir: t.TempDir(), Env: []string{"FAKE_SIDECAR=" + script}, Stderr: os.Stderr,
		TaskID: taskID, AgentID: "agent", Model: scripted(), Gate: allowAll,
	}
	if change != nil {
		change(&cfg)
	}
	return Start(ctx, cfg)
}

// An invalid message ends the session: the prompt fails with the reason, and
// nothing after the message has an effect.
func TestProtocolViolations(t *testing.T) {
	good := `prompt {"jsonrpc":"2.0","method":"event","params":{` + delta + `}}` + "\n"
	for name, c := range map[string]struct{ line, want string }{
		"event with id":                  {`{"jsonrpc":"2.0","method":"event","params":{"id":"` + taskID + `",` + delta + `}}`, "'id'"},
		"event with seq":                 {`{"jsonrpc":"2.0","method":"event","params":{"seq":1,` + delta + `}}`, "'seq'"},
		"event with stream":              {`{"jsonrpc":"2.0","method":"event","params":{"stream":"task/x",` + delta + `}}`, "'stream'"},
		"event of an unknown type":       {`{"jsonrpc":"2.0","method":"event","params":{"ts":"2026-01-02T03:04:05Z","type":"x","data":{}}}`, "protocol"},
		"event the sidecar may not emit": {`{"jsonrpc":"2.0","method":"event","params":{"ts":"2026-01-02T03:04:05Z","type":"task.state","data":{"state":"gated","reason":"tests failed"}}}`, "may not emit task.state"},
		"not JSON":                       {`hello`, "protocol"},
		"answer to unknown request":      {`{"jsonrpc":"2.0","id":77,"result":{}}`, "unknown request 77"},
		"refused message":                {`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"bad"}}`, "-32700"},
		"result and error":               {`{"jsonrpc":"2.0","id":2,"result":{"text":"x"},"error":{"code":-32000,"message":"bad"}}`, "protocol"},
		"gate call without id":           {`{"jsonrpc":"2.0","method":"tool.before","params":{"callId":"c","name":"bash","args":{}}}`, "'id'"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []events.Body
			s, err := startFake(t, fakeReady+good+"prompt "+c.line+"\n"+good, func(cfg *Config) {
				cfg.OnEvent = func(event events.Body) error { got = append(got, event); return nil }
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Prompt("go"); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Prompt: %v, want %q", err, c.want)
			}
			if err := s.Close(); err == nil || !strings.Contains(err.Error(), "protocol") {
				t.Errorf("Close: %v, want the protocol error", err)
			}
			if len(got) != 1 {
				t.Errorf("%d events, want only the one before the violation", len(got))
			}
		})
	}
}

// An event that nobody could record ends the session, and the error says so
// instead of blaming the sidecar.
func TestEventNotRecorded(t *testing.T) {
	full := errors.New("the buffer is full")
	event := `prompt {"jsonrpc":"2.0","method":"event","params":{` + delta + `}}` + "\n"
	offered := 0
	s, err := startFake(t, fakeReady+event+event, func(cfg *Config) {
		cfg.OnEvent = func(events.Body) error { offered++; return full }
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt("go"); !errors.Is(err, full) || !strings.Contains(err.Error(), "text.delta was not recorded") || strings.Contains(err.Error(), "protocol") {
		t.Errorf("Prompt: %v, want the reason", err)
	}
	if offered != 1 {
		t.Errorf("%d events were offered, want none after the first", offered)
	}
	if err := s.Close(); !errors.Is(err, full) {
		t.Errorf("Close: %v, want the reason", err)
	}
}

func TestHandshake(t *testing.T) {
	for name, c := range map[string]struct{ script, want string }{
		"refused version":      {`initialize {"jsonrpc":"2.0","id":1,"error":{"code":-32002,"message":"speaks version 9"}}`, "-32002"},
		"other version":        {strings.Replace(fakeReady, `"protocolVersion":1`, `"protocolVersion":2`, 1), "protocolVersion"},
		"dies before answer":   {"initialize DIE", "exit status 3"},
		"not a sidecar at all": {"initialize Usage: something [flags]", "protocol"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := startFake(t, c.script, nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Start: %v, want %q", err, c.want)
			}
		})
	}
}

// registeringClock is a fake clock that signals when its deadline timer is
// registered, so that a test advances it only after Start is waiting on it.
type registeringClock struct {
	*clock.Fake
	once       sync.Once
	registered chan struct{}
}

func (c *registeringClock) At(t time.Time) <-chan time.Time {
	ch := c.Fake.At(t)
	c.once.Do(func() { close(c.registered) })
	return ch
}

// startPastStall starts a fake sidecar and waits for its explicit signal that it
// reached the stall and for the registered deadline timer, then advances a fake
// clock past StartTimeout and returns Start's error. No wall clock or sleep is
// involved.
func startPastStall(t *testing.T, script string, cfg Config, timeout time.Duration) error {
	t.Helper()
	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = pipeR.Close()
		_ = pipeW.Close()
	}()
	fake := clock.NewFake(time.Unix(0, 0))
	cfg.Command = []string{os.Args[0]}
	cfg.Dir = t.TempDir()
	cfg.Env = append(cfg.Env, "FAKE_SIDECAR="+script, "FAKE_SIDECAR_SIGNAL=1")
	cfg.Stderr = pipeW
	cfg.TaskID, cfg.AgentID = taskID, "agent"
	if cfg.Model.Kind == "" {
		cfg.Model = scripted()
	}
	if cfg.Gate == nil {
		cfg.Gate = allowAll
	}
	cfg.StartTimeout = timeout
	registered := make(chan struct{})
	cfg.startClock = &registeringClock{Fake: fake, registered: registered}
	result := make(chan error, 1)
	go func() {
		_, err := Start(t.Context(), cfg)
		result <- err
	}()
	ready := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(pipeR).ReadString('\n')
		ready <- line
	}()
	select {
	case err := <-result:
		t.Fatalf("Start returned before the sidecar stalled: %v", err)
	case line := <-ready:
		if script == "initialize LEFTOVER" {
			// Wait for SIGSTOP to take effect before advancing the clock,
			// so the supervisor cannot kill the fake during cleanup.
			var pid int
			if _, err := fmt.Sscanf(line, "supervisor %d", &pid); err != nil || pid <= 0 {
				t.Fatalf("invalid supervisor signal %q", line)
			}
			if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			var status syscall.WaitStatus
			for {
				_, err = syscall.Wait4(pid, &status, syscall.WUNTRACED, nil)
				if err != syscall.EINTR {
					break
				}
			}
			if err != nil || !status.Stopped() {
				t.Fatalf("wait for supervisor to stop: %v, status %v", err, status)
			}
		} else if line != fakeStallSignal {
			t.Fatalf("sidecar signal %q, want %q", line, fakeStallSignal)
		}
	}
	select {
	case <-registered:
	case err := <-result:
		t.Fatalf("Start returned before the deadline was registered: %v", err)
	}
	fake.Advance(timeout)
	return <-result
}

// A message that was waiting for the write lock is not written once its call
// was cancelled.
func TestCanceledSendDoesNotWriteQueued(t *testing.T) {
	var buf bytes.Buffer
	p := newPeer(&buf, handlers{})
	p.writing.Lock()
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		done <- p.sendContext(ctx, sidecar.Message{Jsonrpc: "2.0", ID: json.RawMessage("1"), Method: sidecar.MethodInitialize})
	}()
	<-started
	cancel()
	p.writing.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("sendContext: %v, want context.Canceled", err)
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %q after cancellation", buf.String())
	}
}

// A sidecar that never answers initialize, or never reads its stdin, is stopped
// when the handshake ends, and Start gives the reason.
func TestStartHandshakeTimeout(t *testing.T) {
	const timeout = time.Minute
	for name, c := range map[string]struct {
		script string
		model  sidecar.Model
	}{
		"no answer":         {script: "initialize HANG"},
		"never reads stdin": {script: "NEVER_READ", model: scripted(step{"blob": strings.Repeat("x", 1<<20)})},
	} {
		t.Run(name, func(t *testing.T) {
			err := startPastStall(t, c.script, Config{Model: c.model}, timeout)
			if err == nil || !strings.Contains(err.Error(), "no answer from the sidecar within "+timeout.String()) {
				t.Errorf("Start: %v, want the handshake timeout", err)
			}
		})
	}
}

// A timeout whose cleanup cannot prove that every process is gone keeps
// ErrLeftover for the caller.
func TestStartTimeoutKeepsLeftover(t *testing.T) {
	const timeout = time.Minute
	err := startPastStall(t, "initialize LEFTOVER", Config{}, timeout)
	if err == nil || !strings.Contains(err.Error(), "no answer from the sidecar within "+timeout.String()) || !errors.Is(err, ErrLeftover) {
		t.Errorf("Start: %v, want the handshake timeout and ErrLeftover", err)
	}
}

func TestStartNeeds(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"a gate":     func(cfg *Config) { cfg.Gate = nil },
		"a command":  func(cfg *Config) { cfg.Command = nil },
		"a checkout": func(cfg *Config) { cfg.Dir += "/missing" },
	} {
		if _, err := startFake(t, fakeReady, change); err == nil {
			t.Errorf("Start without %s succeeded", name)
		}
	}
}

func TestSidecarDiesDuringPrompt(t *testing.T) {
	s, err := startFake(t, fakeReady+"prompt DIE", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the running prompt, and one after the death
		if _, err := s.Prompt("go"); err == nil || !strings.Contains(err.Error(), "exit status 3") {
			t.Errorf("Prompt: %v, want the exit status", err)
		}
	}
	if err := s.Close(); err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("Close: %v, want the exit status", err)
	}
}

func TestClose(t *testing.T) {
	s, err := startFake(t, fakeReady+fakeDone, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}
}

// A sidecar that does not exit in time is killed, and what it has answered still counts:
// a busy machine must not turn a good answer into a failure. A task that ends in that
// moment is one that was stopped.
func TestCloseKills(t *testing.T) {
	const answers = fakeReady + `prompt {"jsonrpc":"2.0","id":2,"result":{"text":"fine"}}` + "\nshutdown HANG"
	var log strings.Builder
	s, err := startFake(t, answers, func(cfg *Config) { cfg.grace, cfg.Stderr = 50*time.Millisecond, &log })
	if err != nil {
		t.Fatal(err)
	}
	if text, err := s.Prompt("go"); err != nil || text != "fine" {
		t.Errorf("Prompt: %q, %v", text, err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v, for a sidecar that was only slow", err)
	}
	if !errors.Is(s.exit, errSlow) || !strings.Contains(log.String(), "was killed") {
		t.Errorf("the sidecar ended with %v, and the log says %q", s.exit, &log)
	}

	ctx, cancel := context.WithCancelCause(t.Context())
	lost := errors.New("the lease is lost")
	if s, err = startFakeIn(ctx, t, answers, func(cfg *Config) { cfg.grace = time.Hour }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt("go"); err != nil {
		t.Error(err)
	}
	cancel(lost)
	if err := s.Close(); !errors.Is(err, lost) {
		t.Errorf("Close: %v, for a task that was stopped", err)
	}
}

// A message over the limit ends the session instead of using all memory.
func TestLineLimit(t *testing.T) {
	p := newPeer(io.Discard, handlers{})
	err := p.read(bytes.NewReader(make([]byte, maxLine+1)))
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("read: %v, want a limit", err)
	}
}

// leaveStdoutOpen starts a process in a session of its own that holds this
// process's stdout open, waits until it holds the lifeline in TMPDIR, and then
// kills the supervisor. The runner must not wait for the stdout EOF.
func leaveStdoutOpen() error {
	dir := os.Getenv("TMPDIR")
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	cmd := exec.Command("sh", "-c", `exec 4>alive; echo $$ >pid; echo >&3; exec sleep 600`)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = w.Close()
		return err
	}
	_ = w.Close()
	var ready [1]byte
	if _, err := io.ReadFull(r, ready[:]); err != nil {
		return err
	}
	return syscall.Kill(os.Getppid(), syscall.SIGKILL)
}
