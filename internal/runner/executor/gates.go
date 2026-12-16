package executor

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// gateTime is the most that a gate takes when the project does not say it.
const gateTime = 30 * time.Minute

// gates runs each gate of the project on a commit, and returns what it said. The agent's
// session is over: a gate gets a new checkout of the commit, in a sandbox of its own with no
// sign-in, so nothing counts that the agent did not commit. An error means that nobody
// knows whether the commit passes. The results beside it are those of the gates before.
func (e *Executor) gates(ctx context.Context, task hubclient.Task, src source, cache, commit string) ([]runner.GateResult, error) {
	list := task.Spec.Project.Gates
	if len(list) == 0 {
		return nil, nil
	}
	if _, err := git(ctx, src.dir, cleanEnv, "update-ref", "refs/heads/"+src.branch, commit); err != nil {
		return nil, err
	}
	results, failed := make([]runner.GateResult, 0, len(list)), false
	for _, gate := range list {
		// The Hub offers no task with another one.
		if gate.Name == nil || gate.Run == nil {
			return nil, errors.New("a gate of the project has no name or no command")
		}
		e.cfg.Logger.Info("gate started", "task", task.ID, "gate", *gate.Name)
		result, err := e.gate(ctx, task, src, cache, gate)
		if err != nil && (!failed || ctx.Err() != nil || errors.Is(err, session.ErrLeftover)) {
			return results, fmt.Errorf("gate %s: %w", *gate.Name, err)
		} else if err != nil {
			// The commit has failed already, and that must not get lost with this gate.
			result = runner.GateResult{Name: *gate.Name, Output: new("it could not run: " + err.Error())}
		}
		failed = failed || !result.Passed && (gate.Required == nil || *gate.Required)
		e.cfg.Logger.Info("gate ended", "task", task.ID, "gate", *gate.Name, "passed", result.Passed)
		results = append(results, result)
	}
	return results, nil
}

func (e *Executor) gate(ctx context.Context, task hubclient.Task, src source, cache string, gate project.Gate) (result runner.GateResult, err error) {
	most := gateTime
	if gate.Timeout != nil {
		if most, err = time.ParseDuration(string(*gate.Timeout)); err != nil {
			return result, err
		}
	}
	dir, box, err := e.newSandbox(src)
	if err != nil {
		return result, err
	}
	defer e.remove(dir)
	box.Cache, box.Layer = cache, filepath.Join(dir, "layer")
	if _, err := inside(ctx, box, dir, checkoutScript, src.branch, src.url, src.name, src.email); err != nil {
		return result, fmt.Errorf("checkout: %w", err)
	}
	box.Source, box.Proxy = "", filepath.Join(dir, "net")
	box.StartMark = "sandbox did not start " + rand.Text()
	proxy, err := sandbox.Listen(box.Proxy, e.hosts(task), e.cfg.Logger.With("task", task.ID, "gate", *gate.Name))
	if err != nil {
		return result, err
	}
	defer proxy.Close()
	command, err := box.Command("bash", "-c", *gate.Run)
	if err != nil {
		return result, err
	}

	limited, cancel := context.WithTimeout(ctx, most)
	defer cancel()
	var out gateOutput
	err = session.Run(limited, dir, nil, &out, command...)
	if ctx.Err() != nil || errors.Is(err, session.ErrLeftover) {
		return result, errors.Join(context.Cause(ctx), err)
	}
	result = runner.GateResult{Name: *gate.Name, Passed: err == nil}
	if err == nil {
		return result, nil
	}
	how, err := howFailed(limited, most, err, string(out), box.StartMark)
	if err != nil {
		return result, err
	}
	if denied := proxy.Denied(); len(denied) > 0 {
		how += "\nit asked for hosts that it may not reach: " + strings.Join(denied, ", ")
	}
	result.Output = new(fmt.Sprintf("%s: %s\n\n%s", *gate.Run, how, strings.ToValidUTF8(strings.TrimSpace(string(out)), "?")))
	return result, nil
}

// howFailed says how a command ended that did not pass. One that did not run says nothing
// about the commit, and so its error stays one.
// A program may return the status of a sandbox that did not start, so that one counts only
// with the mark that the sandbox printed.
func howFailed(limited context.Context, most time.Duration, err error, out, mark string) (string, error) {
	if exit, ok := errors.AsType[*session.ExitError](err); ok {
		if exit.State == sandbox.StartFailedState && strings.Contains(out, mark) {
			return "", fmt.Errorf("the sandbox did not start: %w", err)
		}
		return exit.State, nil
	}
	if limited.Err() != nil {
		return fmt.Sprintf("it took longer than %s", most), nil
	}
	return "", err
}

// hosts are those that the commands of a task can reach.
func (e *Executor) hosts(task hubclient.Task) []string {
	hosts := append([]string(nil), e.cfg.Sandbox.Hosts...)
	if own := task.Spec.Project.Sandbox; own != nil {
		for _, host := range own.Hosts {
			hosts = append(hosts, string(host))
		}
	}
	return hosts
}

// gatesNote tells a coder what its work has to pass.
func gatesNote(gates []project.Gate) string {
	if len(gates) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n# What your commits have to pass\n\nWhen you are done, each of these runs in a new checkout of your last commit:\n\n")
	for _, gate := range gates {
		if gate.Run == nil {
			continue
		}
		b.WriteString("- `" + *gate.Run + "`")
		if gate.Required != nil && !*gate.Required {
			b.WriteString(" (only a hint)")
		}
		b.WriteString("\n")
	}
	b.WriteString("\nRun them yourself first. If one needs something that your shell here does not allow, say so in your text, and do not change it.\n")
	return b.String()
}

// gateOutput keeps the end of what a gate prints.
type gateOutput []byte

func (o *gateOutput) Write(p []byte) (int, error) {
	const most = 8000
	*o = append(*o, p...)
	*o = (*o)[max(0, len(*o)-most):]
	return len(p), nil
}
