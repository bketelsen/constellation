package executor

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/mcp"
	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/internal/runner/vendors"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// Chief answers one question for the chief (ADR-0030), see hubclient.Chief. The program gets a sandbox
// with nothing in it and no tools but those of the turn, and reaches only the hosts of its vendor.
func (e *Executor) Chief(ctx context.Context, turn runner.ChiefTurn, say func(text string), call mcp.Call) (answer hubclient.ChiefAnswer, err error) {
	program, ok := e.cfg.Sandbox.vendor(sidecar.ModelKindClaude)
	if !ok {
		return answer, fmt.Errorf("this runner has no %s", sidecar.ModelKindClaude)
	}
	dir, box, err := e.newSandbox(source{})
	if err != nil {
		return answer, err
	}
	defer e.remove(dir)
	box.Proxy = filepath.Join(dir, "net")
	proxy, err := sandbox.Listen(box.Proxy, program.Hosts(), e.cfg.Logger.With("run", turn.Run))
	if err != nil {
		return answer, err
	}
	defer proxy.Close()
	var names []string
	if len(turn.Tools) > 0 {
		var tools []mcp.Tool
		for _, t := range turn.Tools {
			names = append(names, t.Name)
			tools = append(tools, mcp.Tool{Name: t.Name, Description: t.Description, Input: t.Input})
		}
		box.Tools = filepath.Join(dir, "tools")
		server, err := mcp.Listen(box.Tools, tools, call)
		if err != nil {
			return answer, err
		}
		defer server.Close()
	}
	answer.Text, answer.Usage, err = program.Answer(ctx, vendors.Question{Box: box, Dir: dir, Model: turn.Model, System: turn.System, Prompt: turn.Prompt,
		Tools: names, Say: say, Clock: e.cfg.Clock})
	if limit, ok := errors.AsType[*vendors.LimitError](err); ok {
		answer.LimitedUntil = limit.Until
	}
	if denied := proxy.Denied(); err != nil && len(denied) > 0 {
		err = fmt.Errorf("%w\nthe program asked for hosts that it may not reach: %s", err, strings.Join(denied, ", "))
	}
	return answer, err
}
