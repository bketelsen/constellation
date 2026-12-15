// Package executor runs the tasks that the runner leases: it prepares a fresh
// checkout of the project's repository, runs the task's prompt in an agent
// session there, and removes the checkout.
package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const (
	lockFile   = "constellation-runner.lock"
	taskPrefix = "constellation-task-"
)

// Config configures an Executor. Every field is required.
type Config struct {
	// Dir is the runner's work directory. Each task gets a directory of its own in
	// it. New creates Dir when it does not exist.
	Dir string
	// Sidecar is the command that starts the sidecar, see session.Config.Command.
	Sidecar []string
	// Stderr receives the log of the sidecars.
	Stderr io.Writer
	Logger *slog.Logger
}

// Executor is the runner's hubclient.Executor.
type Executor struct {
	cfg  Config
	lock *os.File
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
	e := &Executor{cfg: cfg, lock: lock}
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

// Execute runs one task. The result is done, with the agent's last answer, only
// when all of it worked: the clone, the turn, the record of each event, and the
// end of the session with nothing left running.
func (e *Executor) Execute(ctx context.Context, task hubclient.Task, emit func(events.Body) error) (hubclient.Result, error) {
	log := e.cfg.Logger.With("task", task.ID, "attempt", task.Attempt)
	log.Info("task started", "project", task.Spec.Project.Project)
	answer, err := e.run(ctx, task, emit)
	if err != nil {
		log.Warn("task did not finish", "error", err)
		return hubclient.Result{}, err
	}
	log.Info("task done")
	return hubclient.Result{Status: runner.TaskDoneStatusDone, Summary: answer}, nil
}

func (e *Executor) run(ctx context.Context, task hubclient.Task, emit func(events.Body) error) (string, error) {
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
	s, err := session.Start(ctx, session.Config{
		Command: e.cfg.Sidecar, Dir: checkout, Env: env, Stderr: e.cfg.Stderr,
		TaskID: task.ID, AgentID: task.Spec.AgentID, Model: task.Spec.Model,
		Gate: gate(task), OnEvent: emit,
	})
	if err != nil {
		return "", err
	}
	answer, err := s.Prompt(task.Spec.Prompt)
	closeErr := s.Close()
	if err == nil || errors.Is(closeErr, session.ErrLeftover) && !errors.Is(err, session.ErrLeftover) {
		err = errors.Join(err, closeErr)
	}
	return answer, err
}

// gate allows each tool call as long as the runner surely holds the task's
// lease. The project's hooks and gates come later; until then the Hub gives no
// project that has some to a runner.
func gate(task hubclient.Task) session.Gate {
	return func(ctx context.Context, _ sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
		if ctx.Err() != nil {
			return sidecar.Verdict{}, context.Cause(ctx)
		}
		if !task.Held() {
			return sidecar.Verdict{}, hubclient.ErrLeaseLost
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
