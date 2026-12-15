package main

import (
	"bufio"
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runner/sandbox/sandboxtest"
	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// A coding step goes from the Hub to the runner program, through a sandbox and back, and
// its commit is on the branch. Nothing that the agent can read has the token for the
// repository or the runner's own.
func TestStepOfADelivery(t *testing.T) {
	sandboxtest.Need(t)
	const gitToken = "ghs_verysecret"
	git := sidecartest.ServeGit(t, sidecartest.Remote(t, "main"), gitToken)
	s, _, _ := newStoppedSystem(t, 200*time.Millisecond, func(h *hub.Hub) {
		h.GitAccess = func(_ context.Context, repo string, _ bool) (runner.GitAccess, error) {
			if repo != "acme/web" {
				return runner.GitAccess{}, errors.New("another repository")
			}
			return runner.GitAccess{Url: git.URL, Token: gitToken, AuthorName: "robot", AuthorEmail: "robot@example.invalid"}, nil
		}
	})
	ctx := t.Context()
	if _, _, err := s.store.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", ""); err != nil {
		t.Fatal(err)
	}
	d, _, err := s.store.Admit(ctx, store.Approval{Key: "1", By: "me", Project: "web", Repo: "acme/web", Issue: 1, Title: "T"}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	path, err := exec.LookPath(sidecartest.Command(t)[0])
	if err != nil {
		t.Fatal(err)
	}
	// Counts the tokens in all that a program in the sandbox can read, for each place. It
	// prints numbers only, because the output of a test is public. The words are cut in two,
	// because the command finds itself too, and grep starts only afterwards.
	look := `export LC_ALL=C
		count() {
			timeout 20 "${@:2}" > /cache/seen 2>/dev/null
			status=$?
			n=$(grep -ac -e "cst_run""ner_" -e "ghs""_very" -e "$(printf 'x-access-token:ghs' | base64 | head -c 20)" /cache/seen)
			echo "$1: $n in $(stat -c %s /cache/seen) bytes, status $status, after $SECONDS s"
			sum=$((sum + n))
		}
		count variables sh -c 'env; cat /proc/[0-9]*/environ /proc/[0-9]*/cmdline'
		count descriptors sh -c 'for f in /proc/[0-9]*/fd/*; do case $(readlink "$f") in /cache/seen) ;; *) [ -f "$f" ] && cat "$f" ;; esac; done'
		# Not the programs that the test lets the sandbox read, which can be in /home: Node,
		# this repository with the sidecar, and init, which is the runner.
		files() { find /work /home /tmp /run /etc \( -path "` + path + `" -o -path "` + sidecartest.Root(t) + `" -o -path /run/constellation/init \) -prune -o -type f -exec "$@" {} +; }
		export -f files
		count files bash -c 'git config --list; files cat'
		files grep -alE "cst_run""ner_|ghs""_very" 2>/dev/null | head
		echo "found: $sum"`
	defer func() {
		if !t.Failed() {
			return
		}
		all, err := s.store.EventsAfter(context.WithoutCancel(ctx), 0, []string{"task/" + d.TaskID}, 1000)
		for _, e := range all {
			if e.Event.Type == events.EventTypeToolOutput {
				t.Logf("%s", e.Event.Data)
			}
		}
		t.Log(err)
	}()
	d.State, d.WaitsFor, d.Until, d.Trying = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, time.Now().Add(time.Hour), []string{"v"}
	d, err = s.store.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Task: &store.DeliveryTask{
		Task: api.NewTask{Project: "web", AgentID: "coder", Prompt: "go", Model: sidecartest.Scripted(
			sidecartest.Bash(look),
			sidecartest.Bash("echo more >> name.txt && git commit --quiet --all --message more"),
			sidecartest.Text(`{"title":"feat: more","body":"More."}`))},
		Step: runner.Step{DeliveryID: events.Ulid(d.ID), Kind: runner.StepKindCode, Base: "main", Branch: "constellation/1"}}})
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	s.runner(s.register("box"), s.address, work, "-sandbox", "-programs", path+","+sidecartest.Root(t))
	body := s.request("GET", "/v1/events?stream=task/"+d.TaskID+"&stream=task-state/"+d.TaskID, nil).Body
	seen := (&stream{t, body, bufio.NewScanner(body)}).until("task.state done")
	task, err := s.store.Task(ctx, d.TaskID)
	if err != nil || task.Result == nil || task.Result.Head == nil {
		t.Fatalf("%+v, %v, after %q", task.Result, err, seen)
	}
	if tip := sidecartest.Git(t, git.Dir, "rev-parse", "constellation/1"); tip != string(*task.Result.Head) || *task.Result.Title != "feat: more" {
		t.Errorf("the branch is at %s, and the result is %+v", tip, task.Result)
	}
	all, err := s.store.EventsAfter(ctx, 0, []string{"task/" + d.TaskID}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var said strings.Builder
	for _, e := range all {
		if e.Event.Type == events.EventTypeToolFinished {
			said.Write(e.Event.Data)
		}
	}
	if !strings.Contains(said.String(), "found: 0") {
		t.Errorf("the agent did not look, or it found a token: %s", said.String())
	}
	empty(t, work)
}

// A runner whose sandbox would not work does not start.
func TestSandboxFlags(t *testing.T) {
	sandboxtest.Need(t)
	const token = "cst_runner_01ARZ3NDEKTSV4RRFFQ69G5FAV_secret"
	for want, args := range map[string][]string{
		"-hosts and -programs need -sandbox": {"-hosts", "example.com", "true"},
		"-task-time must be more than 0":     {"-task-time", "0s", "true"},
		"no-such-program":                    {"-sandbox", "no-such-program"},
		"not an absolute path":               {"-sandbox", "-programs", "dir", "true"},
		"/no/such/dir":                       {"-sandbox", "-programs", "/no/such/dir", "true"},
	} {
		args = append([]string{"-hub", "http://127.0.0.1:1", "-work", t.TempDir()}, args...)
		if err := run(t.Context(), token, args, t.Output()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", args, err, want)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if err := run(t.Context(), token, []string{"-hub", "http://127.0.0.1:1", "-work", t.TempDir(), "-sandbox", "/usr/bin/true"}, t.Output()); err == nil || !strings.Contains(err.Error(), "no bubblewrap") {
		t.Errorf("without bubblewrap: %v", err)
	}
}
