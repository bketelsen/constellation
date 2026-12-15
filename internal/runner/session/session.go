// Package session runs one agent session: it starts the pi sidecar in a
// task's checkout, answers the sidecar's tool gate and stamps its events. It
// speaks the sidecar protocol (schema/sidecar.schema.json).
package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const (
	protocolVersion    = 1
	defaultGateTimeout = 30 * time.Second // the schema's default
	// stopGrace is how long the sidecar has to exit by itself before it is
	// stopped with SIGTERM, and after SIGTERM before it is killed.
	stopGrace = 5 * time.Second
)

// Gate decides whether a tool call runs. The call is blocked when Gate returns
// an error, a verdict that breaks the contract (such as deny without a
// reason), or nothing before ctx ends. Calls can arrive at the same time.
type Gate func(ctx context.Context, call sidecar.ToolBeforeParams) (sidecar.Verdict, error)

// Config describes a session.
type Config struct {
	// Command starts the sidecar: the single executable, or node with the
	// bundle or sidecar/src/main.ts.
	Command []string
	// Dir is the task's checkout, where the agent works. It must exist.
	Dir string
	// Env is the environment of the sidecar and of the commands the agent
	// runs; nil means this process's environment.
	Env []string
	// Stderr receives the sidecar's log. Nil discards it.
	Stderr io.Writer

	TaskID  string // a ULID; events go to the stream task/<TaskID>
	AgentID string
	Model   sidecar.Model
	Tools   []string // nil means the protocol's default tools
	// LastSeq is the seq of the stream's newest event when the task already
	// has some, for example from an earlier run.
	LastSeq int

	Gate Gate // required
	// GateTimeout is how long a call waits for Gate. Zero means 30 seconds.
	GateTimeout time.Duration

	// OnEvent receives each stamped event and OnToolAfter each call that ran,
	// in order and one at a time. They must not call the session's methods. An
	// event's data is valid but raw: decode it with wire.Events.
	OnEvent     func(events.Event)
	OnToolAfter func(sidecar.ToolAfterParams)

	now   func() time.Time // the clock for event ids; tests set it
	grace time.Duration    // stopGrace; tests set it
}

// Session is a running sidecar with one pi session.
type Session struct {
	cfg  Config
	info sidecar.InitializeResult
	peer *peer

	stdin     io.Closer
	stop      context.CancelFunc // SIGTERM, then SIGKILL
	closeOnce sync.Once
	closeErr  error
	done      chan struct{} // closed when the sidecar has exited
	exit      error         // why it exited; read after done
}

// Start starts the sidecar and its pi session. Ending ctx stops both at once;
// otherwise Close must be called.
func Start(ctx context.Context, cfg Config) (*Session, error) {
	if len(cfg.Command) == 0 || cfg.Gate == nil {
		return nil, errors.New("session: Command and Gate are required")
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	if info, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("session: checkout: %w", err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("session: checkout %s is not a directory", dir)
	}
	if cfg.GateTimeout == 0 {
		cfg.GateTimeout = defaultGateTimeout
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.grace == 0 {
		cfg.grace = stopGrace
	}

	ctx, stop := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, cfg.Command[0], cfg.Command[1:]...)
	cmd.Dir, cmd.Env, cmd.Stderr = dir, cfg.Env, cfg.Stderr
	// SIGTERM lets the sidecar stop the commands its tools started.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = cfg.grace
	stdin, err := cmd.StdinPipe()
	if err != nil {
		stop()
		return nil, fmt.Errorf("session: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stop()
		return nil, fmt.Errorf("session: %w", err)
	}
	if err := cmd.Start(); err != nil {
		stop()
		return nil, fmt.Errorf("session: start the sidecar: %w", err)
	}
	s := &Session{cfg: cfg, stdin: stdin, stop: stop, done: make(chan struct{})}
	s.peer = newPeer(stdin, s.serve(ctx))
	go s.run(ctx, cmd, stdout)

	err = s.peer.call(sidecar.MethodInitialize, sidecar.InitializeParams{
		ProtocolVersion: protocolVersion, Cwd: dir, TaskID: cfg.TaskID, AgentID: cfg.AgentID, Model: cfg.Model, Tools: cfg.Tools,
		// Rounded up, so that a short timeout does not become 0, the default.
		GateTimeoutMs: int((cfg.GateTimeout + time.Millisecond - 1) / time.Millisecond),
	}, &s.info)
	if err != nil {
		stop()
		<-s.done
		return nil, fmt.Errorf("session: initialize: %w", err)
	}
	return s, nil
}

// Info says what the sidecar runs: versions, model and tools.
func (s *Session) Info() sidecar.InitializeResult { return s.info }

// Prompt runs one turn and returns the agent's final text. One prompt runs at
// a time: a second one fails with an *Error that has CodePromptBusy. A running
// turn ends early only with the session.
func (s *Session) Prompt(text string) (string, error) {
	var result sidecar.PromptResult
	if err := s.peer.call(sidecar.MethodPrompt, sidecar.PromptParams{Text: text}, &result); err != nil {
		return "", fmt.Errorf("session: prompt: %w", err)
	}
	return result.Text, nil
}

// Close stops the session and waits until the sidecar has exited. It returns
// an error when the sidecar failed, before or during the shutdown.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		force := time.AfterFunc(s.cfg.grace, s.stop)
		defer force.Stop()
		err := s.peer.call(sidecar.MethodShutdown, sidecar.EmptyParams{}, new(sidecar.EmptyParams))
		_ = s.stdin.Close()
		<-s.done
		if err != nil || !errors.Is(s.exit, errExited) {
			s.closeErr = fmt.Errorf("session: %w", s.exit)
		}
	})
	return s.closeErr
}

// errExited is the exit reason when the sidecar ended by itself with status 0.
var errExited = errors.New("the sidecar exited")

// run reads from the sidecar until it ends, waits for the process and then
// fails every open call with the reason.
func (s *Session) run(ctx context.Context, cmd *exec.Cmd, stdout io.Reader) {
	defer s.stop()
	readErr := s.peer.read(stdout)
	if readErr != nil {
		// Fail the open calls now; the sidecar gets its time to stop.
		s.peer.fail(readErr)
		s.stop()
		_, _ = io.Copy(io.Discard, stdout)
	}
	// Without stdout the sidecar is of no use, so it must not stay.
	force := time.AfterFunc(s.cfg.grace, s.stop)
	defer force.Stop()
	stopped := ctx.Err() != nil
	waitErr := cmd.Wait()
	switch {
	case readErr != nil:
		s.exit = readErr
	case stopped:
		s.exit = fmt.Errorf("the sidecar was stopped: %w", context.Cause(ctx))
	case waitErr != nil:
		s.exit = fmt.Errorf("the sidecar died: %w", waitErr)
	default:
		s.exit = errExited
	}
	s.peer.fail(s.exit)
	close(s.done)
}

// serve returns the handlers of what the sidecar sends. ctx ends with the session.
func (s *Session) serve(ctx context.Context) handlers {
	stamps := newStamper(s.cfg.TaskID, s.cfg.LastSeq, s.cfg.now)
	return handlers{
		gate: func(call sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
			// The sidecar blocks the call at the same timeout, whatever Gate does.
			ctx, cancel := context.WithTimeout(ctx, s.cfg.GateTimeout)
			defer cancel()
			return s.cfg.Gate(ctx, call)
		},
		event: func(body events.Body) error {
			event, err := stamps.stamp(body)
			if err == nil && s.cfg.OnEvent != nil {
				s.cfg.OnEvent(event)
			}
			return err
		},
		toolAfter: func(call sidecar.ToolAfterParams) {
			if s.cfg.OnToolAfter != nil {
				s.cfg.OnToolAfter(call)
			}
		},
	}
}
