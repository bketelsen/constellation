package executor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// A gate says what is true about the pushed commit, and not about what the coder left in its
// own checkout. It sees no token and no sign-in.
func TestGates(t *testing.T) {
	s := newSteps(t)
	task := s.task(runner.StepKindCode, "", sidecartest.Bash("touch helper; echo changed > ~/state; "+commit), sidecartest.Submit(codeAnswer))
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
	again := s.task(runner.StepKindCode, s.tip(branch), sidecartest.Submit(codeAnswer))
	again.Spec.Project.Gates = task.Spec.Project.Gates[:2]
	result, err = s.e.Execute(t.Context(), again, ignore)
	if err != nil || len(result.Step.Gates) != 2 || !result.Step.Gates[0].Passed || result.Step.Gates[1].Passed {
		t.Errorf("without a new commit: %+v, %v", result.Step, err)
	}
	for _, kind := range []runner.StepKind{runner.StepKindPlan, runner.StepKindReview} {
		answer, head := `{"blocked":null,"plan":"x"}`, ""
		if kind == runner.StepKindReview {
			answer, head = `{"blocked":null,"verdict":"pass","findings":[]}`, s.tip(branch)
		}
		other := s.task(kind, head, sidecartest.Submit(answer))
		other.Spec.Project.Gates = task.Spec.Project.Gates
		if result, err := s.e.Execute(t.Context(), other, ignore); err != nil || result.Step.Gates != nil {
			t.Errorf("%s runs gates: %+v, %v", kind, result.Step, err)
		}
	}
}

func TestAGateHasALimit(t *testing.T) {
	s := newSteps(t)
	task := s.task(runner.StepKindCode, "", sidecartest.Bash(commit), sidecartest.Submit(codeAnswer))
	task.Spec.Project.Gates = []project.Gate{{Name: new("slow"), Run: new("echo begins; sleep 600 & wait"), Timeout: new(project.Duration("1s"))}, {Name: new("after"), Run: new("true")}}
	result, err := s.e.Execute(t.Context(), task, ignore)
	if err != nil || len(result.Step.Gates) != 2 || !result.Step.Gates[1].Passed {
		t.Fatalf("%+v, %v", result.Step, err)
	}
	if g := result.Step.Gates[0]; g.Passed || !strings.Contains(*g.Output, "longer than 1s") || !strings.Contains(*g.Output, "begins") {
		t.Errorf("%+v", g)
	}

	// When the task itself ends, nobody knows what the gate says. The pushed commit is not lost.
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	stopped := errors.New("stopped while the gate ran")
	task = s.task(runner.StepKindCode, s.tip(branch), sidecartest.Bash(commit), sidecartest.Submit(codeAnswer))
	task.Spec.Project.Gates = []project.Gate{{Name: new("slow"), Run: new("curl --silent https://it-runs.invalid/; sleep 600")}}
	before := s.tip(branch)
	s.e.cfg.Logger = slog.New(slog.NewTextHandler(writer(func(line string) {
		if strings.Contains(line, "it-runs.invalid") {
			cancel(stopped)
		}
	}), nil))
	result, err = s.e.Execute(ctx, task, ignore)
	if !errors.Is(err, stopped) || result.Step == nil || s.tip(branch) == before || string(*result.Step.Head) != s.tip(branch) || result.Step.Title != nil || len(result.Step.Gates) != 0 {
		t.Errorf("%+v, %v", result.Step, err)
	}
	s.clean()
}

// When a gate has failed, one after it that cannot run does not hide that.
func TestAGateFailsAndAnotherCannotRun(t *testing.T) {
	s := newSteps(t)
	broken := project.Gate{Name: new("broken"), Run: new("true"), Timeout: new(project.Duration("no time"))}
	task := s.task(runner.StepKindCode, "", sidecartest.Bash(commit), sidecartest.Submit(codeAnswer))
	task.Spec.Project.Gates = []project.Gate{{Name: new("red"), Run: new("false")}, broken, {Name: new("green"), Run: new("true")}}
	result, err := s.e.Execute(t.Context(), task, ignore)
	if err != nil || len(result.Step.Gates) != 3 || result.Step.Gates[0].Passed || result.Step.Gates[1].Passed || !result.Step.Gates[2].Passed {
		t.Fatalf("%+v, %v", result.Step, err)
	}
	if out := *result.Step.Gates[1].Output; !strings.Contains(out, "it could not run") {
		t.Errorf("the second one says %q", out)
	}
	// Without a required gate that failed, nobody knows whether the commit passes.
	task = s.task(runner.StepKindCode, s.tip(branch), sidecartest.Bash(commit), sidecartest.Submit(codeAnswer))
	task.Spec.Project.Gates = []project.Gate{{Name: new("hint"), Run: new("false"), Required: new(false)}, broken}
	if result, err = s.e.Execute(t.Context(), task, ignore); err == nil || len(result.Step.Gates) != 1 || string(*result.Step.Head) != s.tip(branch) {
		t.Errorf("%+v, %v", result.Step, err)
	}
	// The same without a new commit.
	head := s.tip(branch)
	task = s.task(runner.StepKindCode, head, sidecartest.Submit(codeAnswer))
	task.Spec.Project.Gates = []project.Gate{{Name: new("green"), Run: new("true")}, broken}
	if result, err = s.e.Execute(t.Context(), task, ignore); err == nil || len(result.Step.Gates) != 1 || string(*result.Step.Head) != head || result.Step.Title != nil {
		t.Errorf("%+v, %v", result.Step, err)
	}
	s.clean()
}

// A gate that could not start is no finding about the change.
func TestAGateThatDoesNotRun(t *testing.T) {
	err := session.Run(t.Context(), t.TempDir(), nil, io.Discard, "/does/not/exist")
	if how, kept := howFailed(t.Context(), time.Minute, err, "", "mark"); err == nil || kept == nil {
		t.Errorf("%v counts as %q", err, how)
	}
	err = session.Run(t.Context(), t.TempDir(), nil, io.Discard, "sh", "-c", "exit 4")
	if how, kept := howFailed(t.Context(), time.Minute, err, "", "mark"); how != "exit status 4" || kept != nil {
		t.Errorf("%v counts as %q, %v", err, how, kept)
	}
	// The sandbox that could not start its own program says so with a status of its own.
	err = session.Run(t.Context(), t.TempDir(), nil, io.Discard, "sh", "-c", "exit 199")
	if how, kept := howFailed(t.Context(), time.Minute, err, "sandbox: no\nmark\n", "mark"); kept == nil {
		t.Errorf("a sandbox that did not start counts as %q", how)
	}
	// A gate that returns that status itself has failed, and the commit gets the finding.
	if how, kept := howFailed(t.Context(), time.Minute, err, "", "mark"); how != "exit status 199" || kept != nil {
		t.Errorf("a gate that exits 199 counts as %q, %v", how, kept)
	}
}

// What a gate writes to the tool cache is gone for the next one, and only a coder reads which
// gates there are.
func TestGatesAndTheirSurroundings(t *testing.T) {
	s := newSteps(t)
	s.program("claude")
	// The prompt is the script that runs. What the runner adds to it ends up in the file.
	task := vendorTask(s, "claude", `echo '{"type":"system","subtype":"init","sandbox_enabled":true}'
trap 'git add seen; git commit --quiet --message seen; echo "{\"type\":\"result\",\"subtype\":\"success\",\"structured_output\":{\"blocked\":null,\"title\":\"feat: more\",\"body\":\"x\"}}"' EXIT
cat > seen <<'END'
`)
	once := "test -e /cache/made && test ! -e /cache/left && touch /cache/left"
	task.Spec.Project.Sandbox = &project.Sandbox{Prepare: new("touch /cache/made")}
	task.Spec.Project.Gates = []project.Gate{{Name: new("one"), Run: &once}, {Name: new("two"), Run: &once}}
	result, err := s.e.Execute(t.Context(), task, ignore)
	if err != nil || len(result.Step.Gates) != 2 || !result.Step.Gates[0].Passed || !result.Step.Gates[1].Passed {
		t.Fatalf("%+v, %v", result.Step, err)
	}
	if seen := sidecartest.Git(t, s.git.Dir, "show", branch+":seen"); strings.Count(seen, "- `"+once+"`") != 2 {
		t.Errorf("the coder does not see the gates: %s", seen)
	}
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
