package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// saveTime is for the new commits of an agent, from the sandbox into the clean repository.
const saveTime = 5 * time.Minute

// newSandbox makes a task directory with what a sandbox needs. The caller removes it.
func (e *Executor) newSandbox(s source) (dir string, box sandbox.Sandbox, err error) {
	if dir, err = os.MkdirTemp(e.cfg.Dir, taskPrefix); err != nil {
		return "", box, fmt.Errorf("task directory: %w", err)
	}
	box = sandbox.Sandbox{Work: filepath.Join(dir, "repo"), Home: filepath.Join(dir, "home"), Tmp: filepath.Join(dir, "tmp"),
		Source: s.dir, Programs: e.cfg.Sandbox.Programs}
	for _, name := range []string{box.Work, box.Home, box.Tmp} {
		if err := os.Mkdir(name, 0o700); err != nil {
			e.remove(dir)
			return "", box, fmt.Errorf("task directory: %w", err)
		}
	}
	return dir, box, nil
}

// inside runs a script with arguments in a sandbox.
func inside(ctx context.Context, box sandbox.Sandbox, dir, script string, args ...string) (string, error) {
	command, err := box.Command(append([]string{"bash", "-c", script, "bash"}, args...)...)
	if err != nil {
		return "", err
	}
	return run(ctx, dir, nil, command...)
}

// runSandboxed runs one task in a sandbox. For a step of a delivery, the result has what
// the step ended with. Beside an error it can have a commit that is, or may be, pushed.
// work ends before ctx does, when the task has taken too long.
func (e *Executor) runSandboxed(ctx, work context.Context, task hubclient.Task, emit func(events.Body) error) (result hubclient.Result, err error) {
	// Outside of the task's own directory, which the sandbox sees parts of.
	clean, err := os.MkdirTemp(e.cfg.Dir, taskPrefix)
	if err != nil {
		return result, fmt.Errorf("task directory: %w", err)
	}
	defer e.remove(clean)
	src, err := e.fetch(work, task, clean)
	if err != nil {
		return result, fmt.Errorf("clone: %w", err)
	}
	cache, done, err := e.tools(work, task.Spec.Project, src)
	if err != nil {
		return result, err
	}
	defer done()
	dir, box, err := e.newSandbox(src)
	if err != nil {
		return result, err
	}
	defer e.remove(dir)
	box.Cache, box.Layer = cache, filepath.Join(dir, "layer")
	if _, err := inside(work, box, dir, checkoutScript, src.branch, src.url, src.name, src.email); err != nil {
		return result, fmt.Errorf("checkout: %w", err)
	}

	answer, failure := e.session(work, task, box, dir, emit)
	step := task.Spec.Step
	if failure != nil && (step == nil || step.Kind != runner.StepKindCode || ctx.Err() != nil || errors.Is(failure, session.ErrLeftover)) {
		return result, failure
	}
	if step == nil {
		return hubclient.Result{Status: runner.TaskDoneStatusDone, Summary: answer}, nil
	}
	var said *runner.StepResult
	badAnswer := failure
	if failure == nil {
		said, badAnswer = parseAnswer(step.Kind, answer)
	}
	result = hubclient.Result{Status: runner.TaskDoneStatusDone, Summary: answer, Step: said}
	switch {
	case badAnswer == nil && said.Blocked != nil:
		return result, nil
	case step.Kind == runner.StepKindPlan:
		return result, badAnswer
	case step.Kind != runner.StepKindCode:
		if badAnswer == nil {
			said.Head = new(runner.Commit(src.start))
		}
		return result, badAnswer
	}

	// Nothing that the agent started runs any more. Its commits count also when its answer
	// does not, or when its model failed or its time was over: the next coder goes on from
	// there.
	result.Step = nil
	save, cancel := context.WithTimeoutCause(ctx, saveTime, fmt.Errorf("that took longer than %s", saveTime))
	defer cancel()
	box.Out = filepath.Join(dir, "out")
	if err := os.Mkdir(box.Out, 0o700); err != nil {
		return result, err
	}
	open, err := inside(save, box, dir, commitsScript, src.start)
	if err != nil {
		return result, errors.Join(failure, fmt.Errorf("read the new commits: %w", err))
	}
	commit, err := src.take(save, box.Out)
	if err != nil {
		return result, errors.Join(failure, fmt.Errorf("read the new commits: %w", err))
	}
	if commit == "" || commit == src.start {
		if badAnswer == nil && step.Head != nil {
			// The Hub asks the owner, with what the coder says about it.
			said.Head, result.Step = step.Head, said
			return result, nil
		}
		if failure != nil {
			return result, failure
		}
		return result, fmt.Errorf("the coder made no commit\nnot committed: %s\nit says: %s", strings.TrimSpace(open), clip(answer))
	}
	maybe, err := e.push(ctx, task, src, commit)
	if maybe {
		result.Step = &runner.StepResult{Kind: step.Kind, Head: new(runner.Commit(commit))}
	}
	if err = errors.Join(err, badAnswer); err == nil {
		said.Head, result.Step = new(runner.Commit(commit)), said
	}
	return result, err
}

// session runs the agent in the sandbox, with the network that the project has.
func (e *Executor) session(ctx context.Context, task hubclient.Task, box sandbox.Sandbox, dir string, emit func(events.Body) error) (string, error) {
	hosts := e.cfg.Sandbox.Hosts
	if own := task.Spec.Project.Sandbox; own != nil {
		for _, host := range own.Hosts {
			hosts = append(hosts[:len(hosts):len(hosts)], string(host))
		}
	}
	box.Proxy, box.Source = filepath.Join(dir, "net"), ""
	proxy, err := sandbox.Listen(box.Proxy, hosts, e.cfg.Logger.With("task", task.ID))
	if err != nil {
		return "", err
	}
	defer proxy.Close()
	command, err := box.Command(e.cfg.Sidecar...)
	if err != nil {
		return "", err
	}
	prompt := task.Spec.Prompt
	if step := task.Spec.Step; step != nil {
		prompt += answerFormat(step.Kind)
	}
	answer, err := converse(ctx, session.Config{Command: command, Dir: dir, Cwd: sandbox.Work, Stderr: e.cfg.Stderr,
		TaskID: task.ID, AgentID: task.Spec.AgentID, Model: task.Spec.Model, Gate: gate(task), OnEvent: emit}, prompt)
	if denied := proxy.Denied(); err != nil && len(denied) > 0 {
		err = fmt.Errorf("%w\nthe task asked for hosts that it may not reach: %s", err, strings.Join(denied, ", "))
	}
	return answer, err
}
