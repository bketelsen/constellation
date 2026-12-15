package session

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/events"
)

// TestMain makes the test binary a fake sidecar when FAKE_SIDECAR is set. The
// fake answers each request with the lines that FAKE_SIDECAR gives for its
// method, so that a test can send what the real sidecar never sends.
func TestMain(m *testing.M) {
	script := os.Getenv("FAKE_SIDECAR")
	if script == "" {
		os.Exit(m.Run())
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
				_ = os.Stdin.Close()
				// A pipe with its writer kept open blocks without a timer on
				// every platform until the supervisor kills the process.
				r, w, err := os.Pipe()
				if err != nil {
					os.Exit(4)
				}
				defer func() { _ = w.Close() }()
				_, _ = io.Copy(io.Discard, r)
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
	cfg := Config{
		Command: []string{os.Args[0]}, Dir: t.TempDir(), Env: []string{"FAKE_SIDECAR=" + script}, Stderr: os.Stderr,
		TaskID: taskID, AgentID: "agent", Model: scripted(), Gate: allowAll,
	}
	if change != nil {
		change(&cfg)
	}
	return Start(t.Context(), cfg)
}

// An invalid message ends the session: the prompt fails with the reason, and
// nothing after the message has an effect.
func TestProtocolViolations(t *testing.T) {
	good := `prompt {"jsonrpc":"2.0","method":"event","params":{` + delta + `}}` + "\n"
	for name, c := range map[string]struct{ line, want string }{
		"event with id":             {`{"jsonrpc":"2.0","method":"event","params":{"id":"` + taskID + `",` + delta + `}}`, "'id'"},
		"event with seq":            {`{"jsonrpc":"2.0","method":"event","params":{"seq":1,` + delta + `}}`, "'seq'"},
		"event with stream":         {`{"jsonrpc":"2.0","method":"event","params":{"stream":"task/x",` + delta + `}}`, "'stream'"},
		"event of an unknown type":  {`{"jsonrpc":"2.0","method":"event","params":{"ts":"2026-01-02T03:04:05Z","type":"x","data":{}}}`, "protocol"},
		"not JSON":                  {`hello`, "protocol"},
		"answer to unknown request": {`{"jsonrpc":"2.0","id":77,"result":{}}`, "unknown request 77"},
		"refused message":           {`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"bad"}}`, "-32700"},
		"result and error":          {`{"jsonrpc":"2.0","id":2,"result":{"text":"x"},"error":{"code":-32000,"message":"bad"}}`, "protocol"},
		"gate call without id":      {`{"jsonrpc":"2.0","method":"tool.before","params":{"callId":"c","name":"bash","args":{}}}`, "'id'"},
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

// A sidecar that ignores the shutdown request is killed.
func TestCloseKills(t *testing.T) {
	s, err := startFake(t, fakeReady+"shutdown HANG", func(cfg *Config) { cfg.grace = 50 * time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err == nil {
		t.Error("Close reports no error for a sidecar that did not stop")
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
