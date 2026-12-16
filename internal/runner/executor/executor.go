// Package executor runs the tasks that the runner leases: it prepares a fresh
// checkout of the project's repository, runs the task's prompt in an agent
// session there, and removes the checkout.
package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/internal/runner/vendors"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const (
	lockFile   = "constellation-runner.lock"
	taskPrefix = "constellation-task-"
)

// Sandbox says what the sandbox of a task has beside the system.
type Sandbox struct {
	// Programs are files and directories that a task can read, such as the sidecar.
	Programs []string
	// Hosts are those that every task can reach, see sandbox.Listen.
	Hosts []string
	// Vendors are the agent programs on this machine beside pi.
	Vendors []vendors.Runtime
	// Keys has an API key for each model provider of pi, by pi's name for it.
	Keys map[string]string
}

// vendor returns the program for a kind of model.
func (s *Sandbox) vendor(kind sidecar.ModelKind) (vendors.Runtime, bool) {
	i := slices.IndexFunc(s.Vendors, func(r vendors.Runtime) bool { return r.Kind == kind })
	if i < 0 {
		return vendors.Runtime{}, false
	}
	return s.Vendors[i], true
}

// Config configures an Executor. Every field but Sandbox and Access is required.
type Config struct {
	// Dir is the runner's work directory. Each task gets a directory of its own in
	// it. New creates Dir when it does not exist.
	Dir string
	// Sidecar is the command that starts the sidecar, see session.Config.Command.
	Sidecar []string
	// Stderr receives the log of the sidecars.
	Stderr io.Writer
	Logger *slog.Logger
	Clock  clock.Clock
	// TaskTime is the most that a task may take, from its checkout to the agent's answer.
	// Reading and pushing the commits has limits of its own: a late commit is still work.
	TaskTime time.Duration
	// Sandbox puts each task into a sandbox (ADR-0019). Without it, a task runs as the
	// runner's user, and no step of a delivery runs.
	Sandbox *Sandbox
	// Access gets access to the repository of a step, see hubclient.GitAccess.
	Access func(ctx context.Context, leaseID string, push bool) (runner.GitAccess, error)
}

// Executor is the runner's hubclient.Executor.
type Executor struct {
	cfg  Config
	lock *os.File

	preparing chan struct{} // has an element while a task prepares tools
	mu        sync.Mutex
	used      map[string]int    // how many tasks use a tool cache
	newest    map[string]string // the tool cache that a project's last task took
}

// New takes the work directory for this process alone, and removes the task
// directories of a runner that was killed there.
func New(cfg Config) (*Executor, error) {
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("work directory: %w", err)
	}
	cfg.Dir = dir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("work directory: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("work directory: %w", err)
	}
	// The kernel ends this lock with the process.
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("work directory %s: another runner uses it: %w", dir, err)
	}
	e := &Executor{cfg: cfg, lock: lock, preparing: make(chan struct{}, 1), used: map[string]int{}, newest: map[string]string{}}
	// Not a glob: one would also read a pattern in dir itself, such as a[bc], and
	// find the tasks of another runner.
	entries, err := os.ReadDir(dir)
	if err != nil {
		e.Close()
		return nil, fmt.Errorf("work directory: %w", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), taskPrefix) {
			e.remove(filepath.Join(dir, entry.Name()))
		}
	}
	return e, nil
}

// Close gives the work directory free. No task may run.
func (e *Executor) Close() { _ = e.lock.Close() }

// because returns err with the reason why ctx ended, if it has. What the end of the context cuts
// short can fail in its own way before anybody looks at the context.
func because(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
		return fmt.Errorf("%w; %w", cause, err)
	}
	return err
}

// Execute runs one task. The result is done, with the agent's last answer, only
// when all of it worked: the clone, the turn, the record of each event, and the
// end of the session with nothing left running.
func (e *Executor) Execute(ctx context.Context, task hubclient.Task, emit func(events.Body) error) (hubclient.Result, error) {
	log := e.cfg.Logger.With("task", task.ID, "attempt", task.Attempt)
	log.Info("task started", "project", task.Spec.Project.Project)
	result, err := e.run(ctx, task, emit)
	if err != nil {
		log.Warn("task did not finish", "error", err)
		result = hubclient.Result{Step: result.Step}
		if limit, ok := errors.AsType[*vendors.LimitError](err); ok {
			result.LimitedUntil = limit.Until
		}
		return result, err
	}
	log.Info("task done")
	return result, nil
}

func (e *Executor) run(ctx context.Context, task hubclient.Task, emit func(events.Body) error) (_ hubclient.Result, err error) {
	work, cancel := context.WithTimeoutCause(ctx, e.cfg.TaskTime, fmt.Errorf("the task took longer than %s", e.cfg.TaskTime))
	defer cancel()
	defer func() {
		if err != nil {
			err = because(work, err)
		}
	}()
	if e.cfg.Sandbox != nil {
		return e.runSandboxed(ctx, work, task, emit)
	}
	if task.Spec.Step != nil {
		return hubclient.Result{}, errors.New("a step of a delivery runs only in a sandbox")
	}
	if kind := task.Spec.Model.Kind; kind == sidecar.ModelKindClaude || kind == sidecar.ModelKindCodex {
		return hubclient.Result{}, fmt.Errorf("%s runs only in a sandbox", kind)
	}
	answer, err := e.runPlain(work, task, emit)
	return hubclient.Result{Status: runner.TaskDoneStatusDone, Summary: answer}, err
}

func (e *Executor) runPlain(ctx context.Context, task hubclient.Task, emit func(events.Body) error) (string, error) {
	dir, err := os.MkdirTemp(e.cfg.Dir, taskPrefix)
	if err != nil {
		return "", fmt.Errorf("task directory: %w", err)
	}
	defer e.remove(dir)
	// The sidecar and the agent's commands get a TMPDIR that goes with the task.
	tmp, checkout := filepath.Join(dir, "tmp"), filepath.Join(dir, "repo")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return "", fmt.Errorf("task directory: %w", err)
	}
	env := []string{"TMPDIR=" + tmp}
	if err := clone(ctx, task.Spec.Project, dir, checkout, env); err != nil {
		return "", err
	}
	return converse(ctx, session.Config{
		Command: e.cfg.Sidecar, Dir: checkout, Env: env, Stderr: e.cfg.Stderr,
		TaskID: task.ID, AgentID: task.Spec.AgentID, Model: task.Spec.Model,
		Gate: gate(task), OnEvent: emit,
	}, task.Spec.Prompt)
}

// converse runs a session with one prompt and returns the agent's last answer.
func converse(ctx context.Context, cfg session.Config, prompt string) (string, error) {
	s, err := session.Start(ctx, cfg)
	if err != nil {
		return "", err
	}
	answer, err := s.Prompt(prompt)
	closeErr := s.Close()
	if err == nil || errors.Is(closeErr, session.ErrLeftover) && !errors.Is(err, session.ErrLeftover) {
		err = errors.Join(err, closeErr)
	}
	return answer, err
}

// gate allows each tool call as long as the runner surely holds the task's
// lease. The project's hooks and gates come later; until then the Hub gives no
// project that has some to a runner.
//
// A result that the schema of a step allows, but the Hub would refuse, such as a review that
// asks for changes and names none, goes back to the model here.
func gate(task hubclient.Task) session.Gate {
	return func(ctx context.Context, call sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
		if ctx.Err() != nil {
			return sidecar.Verdict{}, context.Cause(ctx)
		}
		if !task.Held() {
			return sidecar.Verdict{}, hubclient.ErrLeaseLost
		}
		if step := task.Spec.Step; step != nil && call.Name == session.ResultTool {
			args, err := json.Marshal(call.Args)
			if err == nil {
				_, err = readAnswer(step.Kind, string(args))
			}
			if err != nil {
				return sidecar.Verdict{Verdict: sidecar.VerdictVerdictDeny, Reason: new(fmt.Sprintf("This is no result of a %s step: %v", step.Kind, err))}, nil
			}
		}
		return sidecar.Verdict{Verdict: sidecar.VerdictVerdictAllow}, nil
	}
}

// remove deletes a task's directory. A task can leave directories that are not
// writable, such as Go's module cache, which RemoveAll cannot empty.
func (e *Executor) remove(dir string) {
	err := os.RemoveAll(dir)
	if err != nil {
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
		err = os.RemoveAll(dir)
	}
	if err != nil {
		e.cfg.Logger.Warn("task directory stays", "error", err)
	}
}
