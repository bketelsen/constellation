package main

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/chief"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runner/executor"
	"github.com/bketelsen/constellation/internal/runner/sandbox/sandboxtest"
	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// A coding step goes from the Hub to the runner program, through a sandbox and back, and
// its commit is on the branch. Nothing that the agent can read has the token for the
// repository or the runner's own.
func TestStepOfADelivery(t *testing.T) {
	sandboxtest.Need(t)
	const gitToken = "ghs_verysecret"
	git := sidecartest.ServeGit(t, sidecartest.Remote(t, "main"), gitToken)
	s, _, _ := newStoppedSystem(t, time.Minute, func(h *hub.Hub) {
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
			sidecartest.Submit(`{"blocked":null,"title":"feat: more","body":"More."}`))},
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
		"-hosts, -programs and -signin need -sandbox": {"-hosts", "example.com", "true"},
		"-programs and -signin need -sandbox":         {"-signin", "/tmp", "true"},
		"-task-time must be more than 0":              {"-task-time", "0s", "true"},
		"no-such-program":                             {"-sandbox", "no-such-program"},
		"not an absolute path":                        {"-sandbox", "-programs", "dir", "true"},
		"/no/such/dir":                                {"-sandbox", "-programs", "/no/such/dir", "true"},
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

// A question goes to the runner program, through a sandbox to Claude Code and back. When the
// runner is killed in the middle, its program ends with it, and the next start gives an answer.
func TestChiefOfTheRunner(t *testing.T) {
	sandboxtest.Need(t, "socat")
	s, _, _ := newStoppedSystem(t, time.Minute, func(h *hub.Hub) { h.Chief = "sonnet" })
	signIn, bin, alive := t.TempDir(), t.TempDir(), newPipe(t)
	claude := filepath.Join(bin, "claude")
	var names []string
	for _, tool := range chief.Tools() {
		names = append(names, `"mcp__hub__`+tool.Name+`"`)
	}
	write := func(answer string) {
		t.Helper()
		err := os.WriteFile(claude, []byte(`#!/bin/bash
			[ "$1" = --version ] && { echo '2.1.346 (Claude Code)'; exit; }
			prompt=$(cat)
			echo '{"type":"system","subtype":"init","sandbox_enabled":true,"tools":[`+strings.Join(names, ",")+`]}'
			[[ $prompt == *"What needs me?"* ]] || exit 1
			`+answer+"\n"), 0o700)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Mkdir(filepath.Join(signIn, "claude"), 0o700), os.WriteFile(filepath.Join(signIn, "claude", ".credentials.json"), []byte("{}"), 0o600)); err != nil {
		t.Fatal(err)
	}
	write("exec 9>" + alive.path + "; echo started >&9; exec tail -f /dev/null")
	_, token, _ := strings.Cut(s.hubd("token", "runner", "-db", s.db, "-isolation", "sandbox", "-chief", "box"), "\n")
	work := t.TempDir()
	start := func() *program {
		return s.runner(token, s.address, work, "-sandbox", "-programs", filepath.Dir(alive.path), "-signin", signIn, "-claude", claude, "-chief")
	}
	id := ulid.Make().String()
	if _, err := s.store.AskChief(t.Context(), id, "", "What needs me?", false); err != nil {
		t.Fatal(err)
	}
	box := start()
	wait(t, alive.started, "the program")
	if err := box.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	wait(t, box.ended, "the runner")
	wait(t, alive.gone, "the end of the program")

	// A call of a tool goes from the sandbox through the runner to the Hub and back.
	write(`coproc tools { /run/constellation/init constellation-sandbox-tools; }
			echo '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"projects","arguments":{}}}' >&${tools[1]}
			read -r line <&${tools[0]}
			[[ $line == *'"isError":false'* && $line == *cannotBeRead* ]] || exit 1
			echo '{"type":"result","subtype":"success","result":"One needs you.","usage":{"output_tokens":4}}'`)
	again := start()
	var turn store.ChiefTurn
	for end := time.Now().Add(patience); ; {
		all, err := s.store.ChiefTurns(t.Context(), 1)
		if err != nil || time.Now().After(end) {
			t.Fatalf("%+v, %v", all, err)
		}
		if turn = all[0]; !turn.Open() {
			break
		}
	}
	if turn.State != api.ChiefTurnStateDone || turn.Answer != "One needs you." || turn.Calls != 1 {
		t.Errorf("%+v", turn)
	}
	if err := again.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	wait(t, again.ended, "the runner")
	if again.err != nil {
		t.Errorf("the stopped runner: %v", again.err)
	}
}

// The runner offers what it has a sign-in and a program for, and no more.
func TestAgents(t *testing.T) {
	sandboxtest.Need(t, "socat") // Claude Code's own sandbox uses it
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), mode)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	claude := write("bin/claude", "#!/bin/sh\necho '2.1.346 (Claude Code)'\n", 0o700)
	write("signin/claude/.credentials.json", "{}", 0o600)
	write("signin/pi/auth.json", `{"deepseek":{"type":"api_key","key":"secret"}}`, 0o600)
	start := func(files map[sidecar.ModelKind]string) (*executor.Sandbox, []string, runner.FactsTools, error) {
		box, tools := &executor.Sandbox{}, runner.FactsTools{}
		labels, err := agents(t.Context(), box, filepath.Join(dir, "signin"), files, tools)
		return box, labels, tools, err
	}
	box, labels, tools, err := start(map[sidecar.ModelKind]string{"claude": claude, "codex": ""})
	if err != nil || !slices.Equal(labels, []string{"runtime:claude", "provider:deepseek"}) || tools["claude"] != "2.1.346" || len(tools) != 1 ||
		!slices.Equal(box.Programs, []string{claude}) || len(box.Vendors) != 1 || box.Keys["deepseek"] != "secret" {
		t.Errorf("%+v, %q, %v, %v", box, labels, tools, err)
	}
	if _, _, _, err := start(map[sidecar.ModelKind]string{"codex": claude}); err == nil || !strings.Contains(err.Error(), "codex has no sign-in") {
		t.Errorf("without a sign-in: %v", err)
	}
	if _, _, _, err := start(map[sidecar.ModelKind]string{"claude": filepath.Join(dir, "nothing")}); err == nil {
		t.Error("a program that is not there")
	}
	if err := os.Chmod(filepath.Join(dir, "signin/pi/auth.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := start(nil); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("keys that everybody can read: %v", err)
	}
}
