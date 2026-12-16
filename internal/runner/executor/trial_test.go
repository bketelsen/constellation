package executor

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/internal/runner/vendors"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// How often a real model of pi gives a review in the right form: make test-pi-result, see
// docs/design/runner-sidecar.md. It costs money, so nothing else runs it.
func TestPiReviews(t *testing.T) {
	name := os.Getenv("PI_TRIAL_MODEL")
	if name == "" {
		t.Skip("PI_TRIAL_MODEL is not set: this asks a real model")
	}
	provider, id, ok := strings.Cut(name, "/")
	if !ok {
		t.Fatalf("PI_TRIAL_MODEL is provider/id, not %q", name)
	}
	keys, err := vendors.ReadKeys(os.Getenv("PI_TRIAL_KEYS"))
	if err != nil {
		t.Fatal(err)
	}
	const runs = 20
	s := newSteps(t)
	// The sidecar takes a key only when nobody can read its program.
	program := filepath.Join(t.TempDir(), "sidecar")
	if out, err := exec.Command("cp", s.e.cfg.Sidecar[0], program).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := os.Chmod(program, 0o111); err != nil {
		t.Fatal(err)
	}
	s.e.cfg.Sidecar[0] = program
	s.e.cfg.Sandbox.Programs, s.e.cfg.Sandbox.Keys = append(s.e.cfg.Sandbox.Programs, program), keys

	dir := t.TempDir()
	sidecartest.Git(t, dir, "clone", "--quiet", s.git.Dir, ".")
	if err := os.WriteFile(filepath.Join(dir, "mean.py"), []byte("def mean(numbers):\n    \"\"\"The mean of a list, 0 for an empty one.\"\"\"\n    return sum(numbers) / (len(numbers) - 1)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecartest.Git(t, dir, "add", ".")
	sidecartest.Git(t, dir, "commit", "--quiet", "--message", "feat: add the mean of a list")
	sidecartest.Git(t, dir, "push", "--quiet", "origin", "HEAD:"+branch)

	valid := 0
	for i := range runs {
		task := s.task(runner.StepKindReview, s.tip(branch))
		task.Spec.Model = sidecar.Model{Kind: sidecar.ModelKindPi, Provider: &provider, ID: &id}
		task.Spec.Prompt = "Review the last commit of this repository: `git diff origin/main HEAD` shows it. Look for mistakes that give a wrong result, and say for each what must change, with its file and line."
		calls, refused := map[string]bool{}, 0
		result, err := s.e.Execute(t.Context(), task, func(b events.Body) error {
			var call struct{ CallID, Name, Status string }
			if err := json.Unmarshal(b.Data, &call); err != nil {
				return err
			}
			switch {
			case b.Type == events.EventTypeToolStarted && call.Name == session.ResultTool:
				calls[call.CallID] = true
			case b.Type == events.EventTypeToolFinished && calls[call.CallID] && call.Status != string(events.ToolFinishedStatusOk):
				refused++
			}
			return nil
		})
		if err != nil || result.Step == nil || result.Step.Verdict == nil {
			t.Errorf("run %d: %d calls, %d refused, no verdict: %v", i+1, len(calls), refused, err)
			continue
		}
		valid++
		t.Logf("run %d: %d calls, %d refused, the verdict is %s with %d findings", i+1, len(calls), refused, *result.Step.Verdict, len(result.Step.Findings))
	}
	t.Logf("%s: %d of %d runs gave a valid result", name, valid, runs)
}
