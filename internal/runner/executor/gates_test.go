package executor

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// A gate says what is true about the pushed commit, and not about what the coder left in its
// own checkout. It sees no token and no sign-in.
func TestGates(t *testing.T) {
	s := newSteps(t)
	task := s.task(runner.StepKindCode, "", sidecartest.Bash("touch helper; echo changed > ~/state; "+commit), sidecartest.Text(codeAnswer))
	task.Spec.Project.Gates = []project.Gate{
		{Name: new("good"), Run: new("grep -q more name.txt && git diff --quiet origin/main~0 origin/main && echo fine")},
		{Name: new("needs a file"), Run: new("echo first; test -e helper || { echo 'helper is missing' >&2; exit 3; }")},
		{Name: new("state"), Run: new("test ! -e ~/state && ! env | grep -i verysecret && touch left")},
		{Name: new("the next one"), Run: new("test ! -e left && git status --short | wc -l | grep -qx 0")},
		{Name: new("long"), Run: new("seq 100000; false"), Required: new(false)},
		{Name: new("the net"), Run: new("curl --silent --show-error https://elsewhere.invalid/")},
	}
	result, err := s.e.Execute(t.Context(), task, ignore)
	if err != nil || string(*result.Step.Head) != s.tip(branch) {
		t.Fatalf("%+v, %v", result, err)
	}
	gates := result.Step.Gates
	if len(gates) != 6 {
		t.Fatalf("%d gates ran", len(gates))
	}
	for i, want := range []bool{true, false, true, true, false, false} {
		if gates[i].Name != *task.Spec.Project.Gates[i].Name || gates[i].Passed != want || (gates[i].Output == nil) != want {
			t.Errorf("gate %d: %+v", i, gates[i])
		}
	}
	if out := *gates[1].Output; !strings.Contains(out, "exit status 3") || !strings.Contains(out, "first\nhelper is missing") {
		t.Errorf("the coder does not see why: %s", out)
	}
	if out := *gates[4].Output; len(out) > 9000 || !strings.HasSuffix(out, "\n100000") {
		t.Errorf("%d bytes of output, the end is %q", len(out), out[max(0, len(out)-20):])
	}
	if out := *gates[5].Output; !strings.Contains(out, "may not reach: elsewhere.invalid") {
		t.Errorf("the refused host is not named: %s", out)
	}
	s.clean()

	// The coder has nothing to add to its commit. The gates still say what they say about it.
	again := s.task(runner.StepKindCode, s.tip(branch), sidecartest.Text(codeAnswer))
	again.Spec.Project.Gates = task.Spec.Project.Gates[:2]
	result, err = s.e.Execute(t.Context(), again, ignore)
	if err != nil || len(result.Step.Gates) != 2 || !result.Step.Gates[0].Passed || result.Step.Gates[1].Passed {
		t.Errorf("without a new commit: %+v, %v", result.Step, err)
	}
	for _, kind := range []runner.StepKind{runner.StepKindPlan, runner.StepKindReview} {
		answer, head := `{"plan":"x"}`, ""
		if kind == runner.StepKindReview {
			answer, head = `{"verdict":"pass","findings":[]}`, s.tip(branch)
		}
		other := s.task(kind, head, sidecartest.Text(answer))
		other.Spec.Project.Gates = task.Spec.Project.Gates
		if result, err := s.e.Execute(t.Context(), other, ignore); err != nil || result.Step.Gates != nil {
			t.Errorf("%s runs gates: %+v, %v", kind, result.Step, err)
		}
	}
}

func TestAGateHasALimit(t *testing.T) {
	s := newSteps(t)
	task := s.task(runner.StepKindCode, "", sidecartest.Bash(commit), sidecartest.Text(codeAnswer))
	task.Spec.Project.Gates = []project.Gate{{Name: new("slow"), Run: new("echo begins; sleep 600 & wait"), Timeout: new(project.Duration("1s"))}, {Name: new("after"), Run: new("true")}}
	result, err := s.e.Execute(t.Context(), task, ignore)
	if err != nil || len(result.Step.Gates) != 2 || !result.Step.Gates[1].Passed {
		t.Fatalf("%+v, %v", result.Step, err)
	}
	if g := result.Step.Gates[0]; g.Passed || !strings.Contains(*g.Output, "longer than 1s") || !strings.Contains(*g.Output, "begins") {
		t.Errorf("%+v", g)
	}

	// When the task itself ends, nobody knows what the gate says. The pushed commit is not lost.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	task = s.task(runner.StepKindCode, s.tip(branch), sidecartest.Bash(commit), sidecartest.Text(codeAnswer))
	task.Spec.Project.Gates = []project.Gate{{Name: new("slow"), Run: new("curl --silent https://it-runs.invalid/; sleep 600")}}
	before := s.tip(branch)
	s.e.cfg.Logger = slog.New(slog.NewTextHandler(writer(func(line string) {
		if strings.Contains(line, "it-runs.invalid") {
			cancel()
		}
	}), nil))
	result, err = s.e.Execute(ctx, task, ignore)
	if err == nil || result.Step == nil || s.tip(branch) == before || string(*result.Step.Head) != s.tip(branch) || result.Step.Title != nil || result.Step.Gates != nil {
		t.Errorf("%+v, %v", result.Step, err)
	}
	s.clean()
}

type writer func(string)

func (w writer) Write(p []byte) (int, error) {
	w(string(p))
	return len(p), nil
}

func TestGatesNote(t *testing.T) {
	if got := gatesNote(nil); got != "" {
		t.Errorf("a project without gates: %q", got)
	}
	got := gatesNote([]project.Gate{{Name: new("a"), Run: new("make verify")}, {Name: new("b"), Run: new("make docs"), Required: new(false)}})
	if !strings.Contains(got, "- `make verify`\n- `make docs` (only a hint)\n") {
		t.Errorf("%s", got)
	}
}
