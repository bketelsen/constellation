// Package session runs one agent session: it starts the pi sidecar in a
// task's checkout, answers the sidecar's tool gate and hands on its events. It
// speaks the sidecar protocol (schema/sidecar.schema.json).
package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const (
	protocolVersion     = 1
	defaultGateTimeout  = 30 * time.Second // the schema's default
	defaultStartTimeout = 30 * time.Second
	// stopGrace is how long the sidecar has to exit by itself before it is killed,
	// after Close asked it to or after it has closed its output.
	stopGrace = 5 * time.Second
)

// Gate decides whether a tool call runs. The call is blocked when Gate returns
// an error, a verdict that breaks the contract (such as deny without a
// reason), or nothing before ctx ends. Calls can arrive at the same time.
type Gate func(ctx context.Context, call sidecar.ToolBeforeParams) (sidecar.Verdict, error)

// Config describes a session.
type Config struct {
	// Command starts the sidecar: the single executable or, for development
	// only, node --disable-sigusr1 --no-global-search-paths with the bundle or
	// sidecar/src/main.ts. The sidecar refuses to start without the options.
	Command []string
	// Dir is the task's checkout, where the agent works. It must exist.
	Dir string
	// Cwd is where the sidecar finds Dir, when Command puts it into a sandbox that has
	// the checkout at another path. "" is Dir itself.
	Cwd string
	// Boxed says that Command puts the sidecar into a sandbox of its own, as every other
	// program of an agent on this machine (ADR-0019). So none of them can reach a new session
	// or the sidecar's files, and Start does not look whether they could. The sidecar still
	// refuses keys that the commands in its own sandbox could read.
	Boxed bool
	// Env adds variables to the few of this process that the sidecar and the
	// agent's commands get (see toolEnvironment). The commands can read each of
	// them, so a credential must not be here. With ModelAuth, Env can only change
	// those few: Start fails on any other name.
	Env []string
	// ModelAuth has an API key for each model provider, by pi's provider id.
	// The sidecar receives them through a socket and keeps them in memory. Start
	// fails when other programs of this process's user could take them, see
	// ADR-0006. Without keys, a model of kind pi uses pi's own sign-in here.
	ModelAuth map[string]string
	// Stderr receives the sidecar's log. Nil discards it.
	Stderr io.Writer

	TaskID  string // a ULID
	AgentID string
	Model   sidecar.Model
	Tools   []string // nil means the protocol's default tools
	// ResultSchema is the JSON Schema of an object that each prompt must end with, "" for a
	// text. The model hands the object over with a call of ResultTool, which goes through
	// Gate like every other call: a deny sends the result back to the model.
	ResultSchema string

	Gate Gate // required
	// GateTimeout is how long a call waits for Gate. Zero means 30 seconds.
	GateTimeout time.Duration
	// StartTimeout is how long Start waits for the sidecar's initialize answer.
	// Zero means 30 seconds.
	StartTimeout time.Duration

	// OnEvent receives each event and OnToolAfter each call that ran, in order
	// and one at a time. They must not call the session's methods. An event has
	// no id, seq or stream: whoever stores it adds them. Its data is valid but raw:
	// decode it with wire.Events. An error from OnEvent ends the session, because
	// the task's record would have a hole.
	OnEvent     func(events.Body) error
	OnToolAfter func(sidecar.ToolAfterParams)

	grace time.Duration // stopGrace; tests set it
	// startClock is the time source for StartTimeout; tests set a fake.
	startClock clock.Clock
	// ownFiles skips checkKeyHandoff, for tests without files of another user.
	ownFiles bool
}

// Session is a running sidecar with one pi session.
type Session struct {
	cfg  Config
	info sidecar.InitializeResult
	peer *peer

	stdin     io.Closer
	stop      context.CancelFunc // ends the session, see supervisor.stop
	giveUp    func()             // is stop for a sidecar that did not exit in time
	closeOnce sync.Once
	closeErr  error
	done      chan struct{} // closed when all processes of the session are gone
	exit      error         // why the sidecar exited; read after done
}

// ErrLeftover means that the session has ended, but that some process which
// the agent started may still run. After every other end, none does.
var ErrLeftover = errors.New("processes of the session may still run")

// errStartTimeout is the cause of a cancelled handshake when StartTimeout ends.
var errStartTimeout = errors.New("the sidecar handshake timed out")

// errSlow is why a sidecar was stopped that did not exit within the grace.
var errSlow = errors.New("the sidecar did not exit in time")

// Start starts the sidecar and its pi session. Ending ctx kills both, with all
// that they started, and gives them no time to finish anything; otherwise Close
// must be called. An error from Start or Prompt that ends the
// session comes when its processes are gone.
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
	if cfg.StartTimeout == 0 {
		cfg.StartTimeout = defaultStartTimeout
	}
	if cfg.grace == 0 {
		cfg.grace = stopGrace
	}

	resultSchema, err := parseResultSchema(cfg.ResultSchema)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	env, err := environment(cfg.Env, len(cfg.ModelAuth) > 0)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	var modelAuth []byte
	if len(cfg.ModelAuth) > 0 {
		if !cfg.ownFiles && !cfg.Boxed {
			if err := checkKeyHandoff(cfg.Command); err != nil {
				return nil, fmt.Errorf("session: refusing to hand over the model keys: %w", err)
			}
		}
		if modelAuth, err = json.Marshal(cfg.ModelAuth); err != nil {
			return nil, fmt.Errorf("session: %w", err)
		}
	}
	cmd, err := newSupervisor(cfg.Command, modelAuth)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	cmd.Dir, cmd.Env, cmd.Stderr = dir, env, cfg.Stderr
	stdin, stdout, err := cmd.connect()
	if err != nil {
		for _, file := range cmd.theirs {
			_ = file.Close()
		}
		cmd.stop()
		_ = cmd.report.Close()
		return nil, fmt.Errorf("session: %w", err)
	}
	if err := cmd.start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("session: start the sidecar: %w", err)
	}
	parent := ctx
	ctx, cancel := context.WithCancelCause(parent)
	context.AfterFunc(ctx, cmd.stop)
	stop := func() { cancel(nil) }
	s := &Session{cfg: cfg, stdin: stdin, stop: stop, giveUp: func() { cancel(errSlow) }, done: make(chan struct{})}
	s.peer = newPeer(stdin, s.serve(ctx))
	go s.run(ctx, cmd, stdout)

	clk := cfg.startClock
	if clk == nil {
		clk = clock.Real{}
	}
	handshake, cancelHandshake := context.WithCancelCause(parent)
	defer cancelHandshake(nil)
	timeout := clk.At(clk.Now().Add(cfg.StartTimeout))
	go func() {
		select {
		case <-timeout:
			cancelHandshake(errStartTimeout)
		case <-handshake.Done():
		}
	}()
	err = s.peer.callContext(handshake, sidecar.MethodInitialize, sidecar.InitializeParams{
		ProtocolVersion: protocolVersion, Cwd: cmp.Or(cfg.Cwd, dir), TaskID: cfg.TaskID, AgentID: cfg.AgentID, Model: cfg.Model, Tools: cfg.Tools, ResultSchema: resultSchema,
		// Rounded up, so that a short timeout does not become 0, the default.
		GateTimeoutMs: int((cfg.GateTimeout + time.Millisecond - 1) / time.Millisecond),
	}, &s.info)
	if err != nil {
		parentErr := parent.Err()
		_ = s.stdin.Close()
		stop()
		<-s.done
		var cause error
		if errors.Is(err, errStartTimeout) && parentErr == nil {
			cause = fmt.Errorf("session: initialize: no answer from the sidecar within %s", cfg.StartTimeout)
		} else {
			cause = fmt.Errorf("session: initialize: %w", err)
		}
		if errors.Is(s.exit, ErrLeftover) {
			return nil, errors.Join(cause, s.exit)
		}
		return nil, cause
	}
	return s, nil
}

// Run runs a program, such as git, as a session runs its sidecar. All that it
// starts is gone when Run returns, and soon after ctx ends or this process dies.
// It gets the same few variables of this process as a session, and env. output
// receives what it prints. A wrong exit status is an error; ErrLeftover is
// possible too.
func Run(ctx context.Context, dir string, env []string, output io.Writer, command ...string) error {
	return Exec(ctx, Program{Command: command, Dir: dir, Env: env, Stdout: output, Stderr: output})
}

// Program is a program for Exec. Nil files are empty, or discard what it prints.
type Program struct {
	Command        []string
	Dir            string
	Env            []string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Exec is Run for a program with separate files.
func Exec(ctx context.Context, p Program) error {
	cmd, err := newSupervisor(p.Command, nil)
	if err != nil {
		return err
	}
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = p.Dir, p.Stdin, p.Stdout, p.Stderr
	if cmd.Env, err = environment(p.Env, false); err != nil {
		return err
	}
	if err := cmd.start(); err != nil {
		return err
	}
	defer context.AfterFunc(ctx, cmd.stop)()
	state, err := cmd.wait()
	if ctx.Err() != nil {
		return errors.Join(context.Cause(ctx), err)
	}
	if program := filepath.Base(p.Command[0]); err == nil && strings.HasPrefix(state, notStarted) {
		err = fmt.Errorf("%s: %s", program, state)
	} else if err == nil && state != "exit status 0" {
		err = &ExitError{Program: program, State: state}
	}
	return err
}

// notStarted begins what the supervisor says about a program that never ran.
const notStarted = "start: "

// ExitError means that the program of Run or Exec ran, and ended by itself with something
// else than the status 0.
type ExitError struct {
	Program string
	State   string // such as "exit status 1"
}

func (e *ExitError) Error() string { return e.Program + ": " + e.State }

// Info says what the sidecar runs: versions, model and tools.
func (s *Session) Info() sidecar.InitializeResult { return s.info }

// Prompt runs one turn and returns the agent's final text or, with a ResultSchema, the JSON
// text of the result. Without a valid result it fails, whatever the agent wrote. One prompt runs at
// a time: a second one fails with an *Error that has CodePromptBusy. A running
// turn ends early only with the session.
func (s *Session) Prompt(text string) (string, error) {
	var result sidecar.PromptResult
	if err := s.peer.call(sidecar.MethodPrompt, sidecar.PromptParams{Text: text}, &result); err != nil {
		return "", fmt.Errorf("session: prompt: %w", err)
	}
	if s.cfg.ResultSchema == "" {
		return result.Text, nil
	}
	if result.Result == nil {
		return "", errors.New("session: prompt: the sidecar returned no result")
	}
	raw, err := json.Marshal(result.Result)
	return string(raw), err
}

// Close stops the session and waits until all its processes are gone. It
// returns an error when the sidecar failed, before or during the shutdown. A sidecar
// that is only slow to exit, as on a busy machine, is killed. That is no error: each
// answer and each event from before is complete.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		force := time.AfterFunc(s.cfg.grace, s.giveUp)
		defer force.Stop()
		err := s.peer.call(sidecar.MethodShutdown, sidecar.EmptyParams{}, new(sidecar.EmptyParams))
		_ = s.stdin.Close()
		<-s.done
		if errors.Is(s.exit, errSlow) && !errors.Is(s.exit, ErrLeftover) {
			if s.cfg.Stderr != nil {
				_, _ = fmt.Fprintf(s.cfg.Stderr, "%v after %s, and was killed\n", errSlow, s.cfg.grace)
			}
			return
		}
		if err != nil || !errors.Is(s.exit, errExited) {
			s.closeErr = fmt.Errorf("session: %w", s.exit)
		}
	})
	return s.closeErr
}

// errExited is the exit reason when the sidecar ended by itself with status 0.
var errExited = errors.New("the sidecar exited")

// run reads from the sidecar until it ends, waits until the session's
// processes are gone and then fails every open call with the reason.
func (s *Session) run(ctx context.Context, cmd *supervisor, stdout *os.File) {
	defer func() { _ = stdout.Close() }()
	defer s.stop()
	type waited struct {
		state    string
		leftover error
	}
	read := make(chan error, 1)
	go func() { read <- s.peer.read(stdout) }()
	waitedCh := make(chan waited, 1)
	go func() {
		state, leftover := cmd.wait()
		waitedCh <- waited{state, leftover}
	}()

	var readErr error
	var w waited
	select {
	case readErr = <-read:
		if readErr != nil {
			s.stop()
		}
		// Without stdout the sidecar is of no use, so it must not stay.
		force := time.AfterFunc(s.cfg.grace, s.stop)
		w = <-waitedCh
		force.Stop()
	case w = <-waitedCh:
		if w.leftover != nil {
			// The supervisor is gone and processes may remain. One of them may
			// hold stdout open, so end the read side instead of waiting for EOF.
			_ = syscall.Shutdown(int(stdout.Fd()), syscall.SHUT_RD)
			readErr = <-read
		} else {
			// The supervisor reported that the session's processes are gone;
			// read what the sidecar sent before it ended.
			readErr = <-read
		}
	}
	stopped := ctx.Err() != nil
	switch {
	case readErr != nil:
		s.exit = readErr
	case stopped:
		s.exit = fmt.Errorf("the sidecar was stopped: %w", context.Cause(ctx))
	case w.leftover != nil: // how the sidecar ended is not known
	case w.state != "exit status 0":
		s.exit = fmt.Errorf("the sidecar died: %s", w.state)
	default:
		s.exit = errExited
	}
	if w.leftover != nil {
		s.exit = errors.Join(w.leftover, s.exit)
	}
	s.peer.fail(s.exit)
	close(s.done)
}

// serve returns the handlers of what the sidecar sends. ctx ends with the session.
func (s *Session) serve(ctx context.Context) handlers {
	return handlers{
		gate: func(call sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
			// The sidecar blocks the call at the same timeout, whatever Gate does.
			ctx, cancel := context.WithTimeout(ctx, s.cfg.GateTimeout)
			defer cancel()
			return s.cfg.Gate(ctx, call)
		},
		event: func(body events.Body) error {
			if s.cfg.OnEvent == nil {
				return nil
			}
			if err := s.cfg.OnEvent(body); err != nil {
				return notRecorded{body.Type, err}
			}
			return nil
		},
		toolAfter: func(call sidecar.ToolAfterParams) {
			if s.cfg.OnToolAfter != nil {
				s.cfg.OnToolAfter(call)
			}
		},
	}
}
