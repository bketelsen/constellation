package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/sandbox/sandboxtest"
	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/internal/runner/vendors"
	"github.com/bketelsen/constellation/pkg/jsonint"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const gitToken = "ghs_verysecret"

// steps is an executor with a sandbox, and a repository that wants a token.
type steps struct {
	t    *testing.T
	e    *Executor
	git  *sidecartest.GitServer
	time *quick
	work string

	mu    sync.Mutex
	asked []bool // each request for access, true to push
	deny  error
	times int // how often it still denies, -1 for ever
}

// refuse denies the next requests for access.
func (s *steps) refuse(err error, times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deny, s.times = err, times
}

func newSteps(t *testing.T) *steps {
	t.Helper()
	sandboxtest.Need(t)
	s := &steps{t: t, git: sidecartest.ServeGit(t, sidecartest.Remote(t, "main"), gitToken), work: t.TempDir(), time: &quick{}}
	command := sidecartest.Command(t)
	path, err := exec.LookPath(command[0])
	if err != nil {
		t.Fatal(err)
	}
	command[0] = path
	s.e, err = New(Config{Dir: s.work, Sidecar: command, Stderr: t.Output(), Logger: slog.New(slog.NewTextHandler(t.Output(), nil)), Clock: s.time, TaskTime: time.Hour,
		Sandbox: &Sandbox{Programs: []string{path, sidecartest.Root(t)}},
		Access: func(_ context.Context, leaseID string, push bool) (runner.GitAccess, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.asked = append(s.asked, push)
			if s.times != 0 {
				s.times--
				return runner.GitAccess{}, s.deny
			}
			return runner.GitAccess{Url: s.git.URL, Token: gitToken, AuthorName: "robot[bot]", AuthorEmail: "42+robot[bot]@users.noreply.github.com"}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.e.Close()
		s.e.remove(s.work) // a tool cache can have directories that nobody can write to
	})
	return s
}

// quick is a clock on which each wait is over at once, and has taken its time.
type quick struct {
	mu    sync.Mutex
	ahead time.Duration
	late  time.Duration // how much later than asked each wait ends
}

func (q *quick) Now() time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	return time.Now().Add(q.ahead)
}

func (q *quick) At(at time.Time) <-chan time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	if wait := time.Until(at) - q.ahead; wait > 0 {
		q.ahead += wait + q.late
	}
	ch := make(chan time.Time, 1)
	ch <- at
	return ch
}

func (s *steps) task(kind runner.StepKind, head string, model ...sidecar.ModelScriptElem) hubclient.Task {
	task := task("https://example.invalid/not-used.git", "other", model...)
	task.Spec.Step = &runner.Step{DeliveryID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", Kind: kind, Base: "main", Branch: "constellation/1-a"}
	if head != "" {
		task.Spec.Step.Head = new(runner.Commit(head))
	}
	return task
}

// tip is the commit of a branch at the remote, "" without one.
func (s *steps) tip(branch string) string {
	s.t.Helper()
	return sidecartest.Git(s.t, s.git.Dir, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
}

func (s *steps) clean() {
	s.t.Helper()
	if dirs := taskDirs(s.t, s.work); len(dirs) > 0 {
		s.t.Errorf("%v stays", dirs)
	}
}

const (
	branch     = "constellation/1-a"
	codeAnswer = `{"blocked": null, "title": "feat: more", "body": "It is more."}`
	commit     = `echo more >> name.txt && git commit --quiet --all --message "feat: more"`
)

// The whole way of a change: the coder commits, the runner pushes, a second round goes on
// from there, and a reviewer reads it.
func TestSteps(t *testing.T) {
	s := newSteps(t)
	base := s.tip("main")
	look := `git status --short --branch; git log --format=%H..%an -1; git remote get-url origin; git rev-parse origin/main; pwd`
	result, err := s.e.Execute(t.Context(), s.task(runner.StepKindCode, "", sidecartest.Bash(commit), sidecartest.Submit(codeAnswer)), ignore)
	first := s.tip(branch)
	if err != nil || result.Status != runner.TaskDoneStatusDone || result.Step == nil || string(*result.Step.Head) != first || *result.Step.Title != "feat: more" || *result.Step.Body != "It is more." {
		t.Fatalf("%+v, %v; the branch is at %q", result, err, first)
	}
	if got := sidecartest.Git(t, s.git.Dir, "log", "--format=%P %an %ae %cn %s", "-1", branch); got != base+" robot[bot] 42+robot[bot]@users.noreply.github.com robot[bot] feat: more" {
		t.Errorf("the commit is %s", got)
	}
	if fmt.Sprint(s.asked) != "[false true]" {
		t.Errorf("it asked for access %v", s.asked)
	}

	// The branch's name is enough to go on, whatever the base does in between.
	result, err = s.e.Execute(t.Context(), s.task(runner.StepKindCode, first, sidecartest.Bash(commit), sidecartest.Text("Done.\n\n```json\n"+codeAnswer+"\n```"), sidecartest.Submit(codeAnswer)), ignore)
	second := s.tip(branch)
	if err != nil || second == first || string(*result.Step.Head) != second {
		t.Fatalf("%+v, %v", result, err)
	}
	if got := sidecartest.Git(t, s.git.Dir, "show", branch+":name.txt"); got != "main\nmore\nmore" {
		t.Errorf("the file is %q", got)
	}

	// A reviewer gets the commit that it is about, also when the branch is not there any
	// more. What it commits stays in the sandbox. It has to name what must change.
	s.asked = nil
	var seen strings.Builder
	review := s.task(runner.StepKindReview, first, sidecartest.Bash(look+"; "+commit), sidecartest.Submit(`{"blocked":null,"verdict":"changes","findings":[]}`), sidecartest.Submit(`{"blocked":null,"verdict":"changes","findings":[{"title":"t","detail":"d","path":null,"line":null}]}`))
	result, err = s.e.Execute(t.Context(), review, record(&seen))
	if err != nil || string(*result.Step.Head) != first || *result.Step.Verdict != runner.StepResultVerdictChanges || len(result.Step.Findings) != 1 {
		t.Fatalf("%+v, %v", result, err)
	}
	for _, want := range []string{"## " + branch, first + "..robot[bot]", s.git.URL, base, "/work", "This is no result of a review step: it has no findings"} {
		if !strings.Contains(seen.String(), want) {
			t.Errorf("the reviewer does not see %q in %s", want, seen.String())
		}
	}
	if fmt.Sprint(s.asked) != "[false]" || s.tip(branch) != second {
		t.Errorf("it asked for access %v, and the branch is at %s", s.asked, s.tip(branch))
	}
	result, err = s.e.Execute(t.Context(), s.task(runner.StepKindPlan, "", sidecartest.Submit(`{"blocked":null,"plan":"Do it."}`)), ignore)
	if err != nil || *result.Step.Plan != "Do it." || result.Step.Head != nil {
		t.Errorf("%+v, %v", result, err)
	}
	// An agent that refines an issue has the code too, and what it commits goes nowhere.
	s.asked = nil
	result, err = s.e.Execute(t.Context(), s.task(runner.StepKindRefine, "", sidecartest.Bash(commit), sidecartest.Submit(`{"blocked":null,"title":"t","body":null}`), sidecartest.Submit(`{"blocked":null,"title":"t","body":"b"}`)), ignore)
	if err != nil || *result.Step.Title != "t" || *result.Step.Body != "b" || result.Step.Head != nil || fmt.Sprint(s.asked) != "[false]" || s.tip(branch) != second {
		t.Errorf("%+v, %v, asked %v", result, err, s.asked)
	}
	result, err = s.e.Execute(t.Context(), s.task(runner.StepKindRefine, "", sidecartest.Submit(`{"blocked":"Why?","title":null,"body":null}`)), ignore)
	if err != nil || *result.Step.Blocked != "Why?" || result.Step.Title != nil {
		t.Errorf("%+v, %v", result, err)
	}
	// A look is the same, and says which commit it has read.
	s.asked = nil
	result, err = s.e.Execute(t.Context(), s.task(runner.StepKindLook, "", sidecartest.Bash(commit), sidecartest.Submit(`{"ideas":null,"lines":[],"gone":[]}`),
		sidecartest.Submit(`{"ideas":[{"issue":null,"title":"t","body":"b","why":"w","evidence":[{"note":"n","path":"","line":0,"number":null}],"benefit":"high","size":"S","weakness":false},
			{"issue":3,"title":null,"body":null,"why":"w","evidence":[],"benefit":"low","size":"L","weakness":false}],"lines":["l"],"gone":["x"]}`)), ignore)
	if err != nil || len(result.Step.Ideas) != 2 || *result.Step.Ideas[0].Title != "t" || result.Step.Ideas[0].Evidence[0].Path != nil || *result.Step.Ideas[1].Issue != 3 || result.Step.Lines[0] != "l" || result.Step.Head == nil ||
		fmt.Sprint(s.asked) != "[false]" || s.tip(branch) != second {
		t.Errorf("%+v, %v, asked %v", result, err, s.asked)
	}
	result, err = s.e.Execute(t.Context(), s.task(runner.StepKindCode, second, sidecartest.Bash(commit), sidecartest.Submit(`{"blocked":"Which colour?","title":null,"body":null}`)), ignore)
	if err != nil || *result.Step.Blocked != "Which colour?" || s.tip(branch) != second {
		t.Errorf("%+v, %v", result, err)
	}
	s.clean()
}

// A model that writes false for "nothing blocks me" asks the owner nothing: pi alone would make
// the text "false" of it, and the step would end without its commit, or without its verdict.
func TestFalseDoesNotBlock(t *testing.T) {
	s := newSteps(t)
	result, err := s.e.Execute(t.Context(), s.task(runner.StepKindCode, "", sidecartest.Bash(commit),
		sidecartest.Submit(`{"blocked":false,"title":"feat: more","body":"It is more."}`), sidecartest.Submit(codeAnswer)), ignore)
	head := s.tip(branch)
	if err != nil || head == "" || result.Step == nil || result.Step.Blocked != nil || result.Step.Head == nil || string(*result.Step.Head) != head {
		t.Fatalf("%+v, %v; the branch is at %q", result.Step, err, head)
	}
	for _, kind := range []runner.StepKind{runner.StepKindReview, runner.StepKindAccept} {
		result, err := s.e.Execute(t.Context(), s.task(kind, head,
			sidecartest.Submit(`{"blocked":false,"verdict":"pass","findings":[]}`), sidecartest.Submit(`{"blocked":null,"verdict":"pass","findings":[]}`)), ignore)
		if err != nil || result.Step == nil || result.Step.Blocked != nil || result.Step.Verdict == nil || *result.Step.Verdict != runner.StepResultVerdictPass {
			t.Errorf("%s: %+v, %v", kind, result.Step, err)
		}
	}
	s.clean()
}

// Neither the token for GitHub nor the runner's own files are in reach of an agent.
func TestNoSecretInTheSandbox(t *testing.T) {
	s := newSteps(t)
	look := `cat /proc/*/environ /proc/*/cmdline | tr '\0' '\n'; git config --list --show-origin; env; grep -r ghs_ /work/.git "$HOME" /tmp /run /etc 2>/dev/null; ls -la / /run/constellation; ls -d ` + s.work + `/*; echo END`
	// An event has only the begin of a long output, so it commits what it sees.
	if _, err := s.e.Execute(t.Context(), s.task(runner.StepKindCode, "", sidecartest.Bash("("+look+") > seen 2>&1; git add seen; git commit --quiet --message seen"), sidecartest.Submit(codeAnswer)), ignore); err != nil {
		t.Fatal(err)
	}
	seen := sidecartest.Git(t, s.git.Dir, "show", branch+":seen")
	if !strings.HasSuffix(seen, "END") || !strings.Contains(seen, "HOME=/home/agent") || !strings.Contains(seen, "egress.sock") {
		t.Fatalf("the agent did not look: %s", seen)
	}
	// The command itself is in what it sees, so only what is secret counts.
	for _, bad := range []string{"verysecret", "source.git", "lock"} {
		if strings.Contains(seen, bad) {
			t.Errorf("the agent sees %q", bad)
		}
	}
	s.clean()
}

// A coder can fail in many ways. None of them pushes something wrong, and whoever asks
// gets to know why, and whether there is a commit.
func TestBadCoders(t *testing.T) {
	s := newSteps(t)
	base := s.tip("main")
	for name, tc := range map[string]struct {
		do, answer string
		want       string
		pushed     bool
	}{
		"no commit":             {"echo x > new.txt", codeAnswer, "?? new.txt", false},
		"a bad answer":          {commit, "I am done.", "the model gave no valid result, after 5 reminders: it ended its turn", true},
		"half an answer":        {commit, `{"blocked":null,"title":"feat: x","body":null}`, "it called submit_result wrongly: This is no result of a code step: it has no body", true},
		"other history":         {`git checkout --quiet --orphan new && ` + commit, codeAnswer, "do not go on from " + base, false},
		"an older commit":       {`git commit --quiet --amend --message other`, codeAnswer, "do not go on from " + base, false},
		"a broken repository":   {`rm -rf .git`, codeAnswer, "read the new commits", false},
		"a commit of bad shape": {`git update-ref HEAD $(printf 'tree %s\nparent %s\nauthor x\n\nbad\n' $(git rev-parse HEAD^{tree} HEAD) | git hash-object -t commit -w --stdin --literally)`, codeAnswer, "read the new commits", false},
		"a link for a file":     {commit + `; printf '#!/bin/sh\nln -sf /etc/passwd /run/constellation/out/commits\nexit 1\n' > .git/mon; chmod +x .git/mon; printf '[alias]\n' >> .git/config; rm .git/objects -r`, codeAnswer, "read the new commits", false},
	} {
		t.Run(name, func(t *testing.T) {
			if s.tip(branch) != "" {
				sidecartest.Git(t, s.git.Dir, "update-ref", "-d", "refs/heads/"+branch)
			}
			answer := sidecartest.Submit(tc.answer)
			if !strings.HasPrefix(tc.answer, "{") {
				answer = sidecartest.Text(tc.answer)
			}
			script := append([]sidecar.ModelScriptElem{sidecartest.Bash(tc.do)}, slices.Repeat([]sidecar.ModelScriptElem{answer}, 6)...)
			result, err := s.e.Execute(t.Context(), s.task(runner.StepKindCode, "", script...), ignore)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v, want %q", err, tc.want)
			}
			if tip := s.tip(branch); (tip != "") != tc.pushed {
				t.Errorf("the branch is at %q", tip)
			} else if named := result.Step != nil && result.Step.Head != nil; named != tc.pushed || named && string(*result.Step.Head) != tip {
				t.Errorf("the result names %+v, and the branch is at %q", result.Step, tip)
			}
		})
	}
	// From a commit that the Hub already knows, no change is an answer too.
	sidecartest.Git(t, s.git.Dir, "update-ref", "refs/heads/"+branch, base)
	result, err := s.e.Execute(t.Context(), s.task(runner.StepKindCode, base, sidecartest.Submit(codeAnswer)), ignore)
	if err != nil || string(*result.Step.Head) != base || s.tip(branch) != base {
		t.Errorf("%+v, %v", result, err)
	}
	s.clean()
}

// What a coder has committed is not lost when its model fails or its time is over.
func TestCommitsOfABrokenSession(t *testing.T) {
	s := newSteps(t)
	s.e.cfg.TaskTime = 10 * time.Second
	for name, tc := range map[string]struct {
		script []sidecar.ModelScriptElem
		want   string
		pushed bool
	}{
		"the model fails":           {[]sidecar.ModelScriptElem{sidecartest.Bash(commit)}, "the model failed", true},
		"the model fails at once":   {nil, "the model failed", false},
		"the time is over":          {[]sidecar.ModelScriptElem{sidecartest.Bash(commit + "; exec tail -f /dev/null")}, "the task took longer than 10s", true},
		"another history, no model": {[]sidecar.ModelScriptElem{sidecartest.Bash("git checkout --quiet --orphan new && " + commit)}, "do not go on from", false},
	} {
		t.Run(name, func(t *testing.T) {
			if s.tip(branch) != "" {
				sidecartest.Git(t, s.git.Dir, "update-ref", "-d", "refs/heads/"+branch)
			}
			result, err := s.e.Execute(t.Context(), s.task(runner.StepKindCode, "", tc.script...), ignore)
			tip := s.tip(branch)
			if err == nil || !strings.Contains(err.Error(), tc.want) || (tip != "") != tc.pushed {
				t.Errorf("%v, the branch is at %q", err, tip)
			}
			if named := result.Step != nil && result.Step.Head != nil; named != tc.pushed || named && string(*result.Step.Head) != tip {
				t.Errorf("the result names %+v, and the branch is at %q", result.Step, tip)
			}
		})
	}
	// Not for a task that somebody cancelled.
	ctx, cancel := context.WithCancelCause(t.Context())
	_, err := s.e.Execute(ctx, s.task(runner.StepKindCode, s.tip(branch), sidecartest.Bash(commit), sidecartest.Submit(codeAnswer)), func(b events.Body) error {
		if b.Type == events.EventTypeToolFinished {
			cancel(hubclient.ErrCancelled)
		}
		return nil
	})
	if !errors.Is(err, hubclient.ErrCancelled) || s.asked[len(s.asked)-1] {
		t.Errorf("%v, it asked for access %v", err, s.asked)
	}
	s.clean()
}

// A command that prints without end does not fill the memory.
func TestOutputHasALimit(t *testing.T) {
	if _, err := run(t.Context(), t.TempDir(), nil, "head", "-c", fmt.Sprint(maxOutput+1), "/dev/zero"); err == nil || !strings.Contains(err.Error(), "prints too much") {
		t.Errorf("%v", err)
	}
	if out, err := run(t.Context(), t.TempDir(), nil, "head", "-c", fmt.Sprint(maxOutput), "/dev/zero"); err != nil || len(out) != maxOutput {
		t.Errorf("%d bytes, %v", len(out), err)
	}
}

// take reads what a sandbox left without trusting it.
func TestTakeReadsOnlyAFile(t *testing.T) {
	out := t.TempDir()
	name := filepath.Join(out, "commits")
	s := source{dir: filepath.Join(t.TempDir(), "source.git")}
	if got, err := s.take(t.Context(), out); got != "" || err != nil {
		t.Errorf("%q, %v", got, err)
	}
	for what, make := range map[string]func() error{
		"a link":      func() error { return os.Symlink("/etc/passwd", name) },
		"a pipe":      func() error { return syscall.Mkfifo(name, 0o600) },
		"a directory": func() error { return os.Mkdir(name, 0o700) },
	} {
		if err := make(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.take(t.Context(), out); err == nil {
			t.Errorf("%s is read", what)
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(file.Truncate(maxBundle+1), file.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.take(t.Context(), out); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("too much: %v", err)
	}
}

// The result says whether the commit is on the branch, however the push went.
func TestPushes(t *testing.T) {
	s := newSteps(t)
	base := s.tip("main")
	other := sidecartest.Git(t, s.git.Dir, "commit-tree", "-m", "other", "-p", base, base+"^{tree}")
	stop := func(http.ResponseWriter, *http.Request, string) bool { panic(http.ErrAbortHandler) }
	run := func(head string) (hubclient.Result, error) {
		t.Helper()
		return s.e.Execute(t.Context(), s.task(runner.StepKindCode, head, sidecartest.Bash(commit), sidecartest.Submit(codeAnswer)), ignore)
	}
	reset := func() {
		t.Helper()
		s.git.Before(nil)
		sidecartest.Git(t, s.git.Dir, "update-ref", "-d", "refs/heads/"+branch)
	}

	t.Run("the answer is lost", func(t *testing.T) {
		defer reset()
		s.git.Before(func(w http.ResponseWriter, r *http.Request, part string) bool {
			if part == "push" && r.Method == http.MethodPost {
				s.git.Serve(httptest.NewRecorder(), r)
				panic(http.ErrAbortHandler)
			}
			return false
		})
		result, err := run("")
		if tip := s.tip(branch); err != nil || tip == "" || string(*result.Step.Head) != tip {
			t.Errorf("%+v, %v, the branch is at %q", result, err, tip)
		}
	})
	t.Run("the second try works", func(t *testing.T) {
		defer reset()
		var once sync.Once
		s.git.Before(func(w http.ResponseWriter, r *http.Request, part string) (stopped bool) {
			if part == "push" {
				once.Do(func() { stopped = true; w.WriteHeader(http.StatusServiceUnavailable) })
			}
			return stopped
		})
		if result, err := run(""); err != nil || string(*result.Step.Head) != s.tip(branch) {
			t.Errorf("%+v, %v", result, err)
		}
	})
	for _, shows := range []bool{true, false} {
		t.Run(fmt.Sprintf("the remote refuses it and shows its branches: %t", shows), func(t *testing.T) {
			defer reset()
			hook, pushes := filepath.Join(s.git.Dir, "hooks", "pre-receive"), 0
			if err := errors.Join(os.MkdirAll(filepath.Dir(hook), 0o700), os.WriteFile(hook, []byte("#!/bin/sh\necho not this one >&2\nexit 1\n"), 0o700)); err != nil { //nolint:gosec // git runs it
				t.Fatal(err)
			}
			defer os.Remove(hook) //nolint:errcheck // the next case would fail
			s.git.Before(func(w http.ResponseWriter, r *http.Request, part string) bool {
				if part == "push" && r.Method == http.MethodPost {
					pushes++
				}
				if shows || part == "push" || pushes == 0 {
					return false
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			})
			if result, err := run(""); err == nil || !strings.Contains(err.Error(), "not this one") || result.Step != nil || pushes != 3 {
				t.Errorf("%+v, %v after %d pushes", result, err, pushes)
			}
		})
	}
	// The commit would be lost, so the runner does not give up soon.
	t.Run("a long outage", func(t *testing.T) {
		defer reset()
		failed := 0
		s.git.Before(func(w http.ResponseWriter, _ *http.Request, part string) bool {
			if part != "push" || failed == 12 {
				return false
			}
			if failed++; failed == 7 {
				s.refuse(errors.New("the Hub answers 502"), 4)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		})
		if result, err := run(""); err != nil || string(*result.Step.Head) != s.tip(branch) || failed != 12 {
			t.Errorf("%+v, %v after %d failures", result, err, failed)
		}
	})
	// Nobody can tell whether it arrived, so the Hub has to look.
	for _, arrives := range []bool{true, false} {
		t.Run(fmt.Sprintf("the remote is gone for good, the push arrived: %t", arrives), func(t *testing.T) {
			defer reset()
			s.time.late = pushPatience / 3
			defer func() { s.time.late = 0 }()
			s.git.Before(func(w http.ResponseWriter, r *http.Request, part string) bool {
				if part == "push" && r.Method == http.MethodPost {
					s.git.Before(stop)
					if arrives {
						s.git.Serve(httptest.NewRecorder(), r)
					}
					panic(http.ErrAbortHandler)
				}
				return false
			})
			result, err := run("")
			tip := s.tip(branch)
			if err == nil || strings.Contains(err.Error(), gitToken) || result.Step == nil || result.Step.Head == nil || result.Step.Title != nil || (tip != "") != arrives || arrives && string(*result.Step.Head) != tip {
				t.Errorf("%+v, %v, the branch is at %q", result, err, tip)
			}
		})
	}
	t.Run("the branch changes during the work", func(t *testing.T) {
		defer reset()
		s.git.Before(func(_ http.ResponseWriter, _ *http.Request, part string) bool {
			if part == "push" {
				sidecartest.Git(t, s.git.Dir, "update-ref", "refs/heads/"+branch, other)
			}
			return false
		})
		if result, err := run(""); err == nil || !strings.Contains(err.Error(), "somebody else changed the branch") || result.Step != nil || s.tip(branch) != other {
			t.Errorf("%+v, %v", result, err)
		}
	})
	// The runner of an earlier attempt pushed and died. Its work is not done twice.
	t.Run("the branch is there already", func(t *testing.T) {
		defer reset()
		sidecartest.Git(t, s.git.Dir, "update-ref", "refs/heads/"+branch, other)
		if result, err := run(""); err == nil || !strings.Contains(err.Error(), "somebody else changed the branch") || result.Step != nil || s.tip(branch) != other {
			t.Errorf("%+v, %v", result, err)
		}
	})
	t.Run("the branch went on", func(t *testing.T) {
		defer reset()
		sidecartest.Git(t, s.git.Dir, "update-ref", "refs/heads/"+branch, other)
		worked := false
		task := s.task(runner.StepKindCode, base, sidecartest.Bash(commit), sidecartest.Submit(codeAnswer))
		if result, err := s.e.Execute(t.Context(), task, func(events.Body) error { worked = true; return nil }); worked || err == nil || !strings.Contains(err.Error(), "somebody else changed the branch") || result.Step != nil || s.tip(branch) != other {
			t.Errorf("%+v, %v", result, err)
		}
	})
	t.Run("the lease is lost", func(t *testing.T) {
		defer reset()
		task := s.task(runner.StepKindCode, "", sidecartest.Bash(commit), sidecartest.Submit(codeAnswer))
		asked := len(s.asked)
		task.Held = func() bool { // until the runner has access to push
			s.mu.Lock()
			defer s.mu.Unlock()
			return len(s.asked) < asked+2
		}
		if result, err := s.e.Execute(t.Context(), task, ignore); !errors.Is(err, hubclient.ErrLeaseLost) || result.Step != nil || s.tip(branch) != "" {
			t.Errorf("%+v, %v", result, err)
		}
	})
	for _, arrives := range []bool{true, false} {
		t.Run(fmt.Sprintf("cancelled during the push, it arrived: %t", arrives), func(t *testing.T) {
			defer reset()
			ctx, cancel := context.WithCancelCause(t.Context())
			s.git.Before(func(w http.ResponseWriter, r *http.Request, part string) bool {
				if part == "push" && r.Method == http.MethodPost {
					if arrives {
						s.git.Serve(httptest.NewRecorder(), r)
					}
					_, _ = io.Copy(io.Discard, r.Body) // before that, the server does not see the end
					cancel(hubclient.ErrCancelled)
					<-r.Context().Done()
					return true
				}
				return false
			})
			result, err := s.e.Execute(ctx, s.task(runner.StepKindCode, "", sidecartest.Bash(commit), sidecartest.Submit(codeAnswer)), ignore)
			if tip := s.tip(branch); (tip != "") != arrives || err == nil || result.Step == nil || arrives && string(*result.Step.Head) != tip {
				t.Errorf("%+v, %v, the branch is at %q", result, err, tip)
			}
		})
	}
	t.Run("no access to push", func(t *testing.T) {
		defer reset()
		defer s.refuse(nil, 0)
		s.asked = nil
		task := s.task(runner.StepKindCode, "", sidecartest.Bash(commit), sidecartest.Submit(codeAnswer))
		result, err := s.e.Execute(t.Context(), task, func(events.Body) error {
			s.refuse(fmt.Errorf("%w: the Hub answers 409", hubclient.ErrNoAccess), -1)
			return nil
		})
		if !errors.Is(err, hubclient.ErrNoAccess) || result.Step != nil || fmt.Sprint(s.asked) != "[false true]" {
			t.Errorf("%+v, %v, it asked for access %v", result, err, s.asked)
		}
	})
	t.Run("no access", func(t *testing.T) {
		s.refuse(fmt.Errorf("%w: the Hub answers 409", hubclient.ErrNoAccess), -1)
		defer s.refuse(nil, 0)
		if result, err := run(""); err == nil || !strings.Contains(err.Error(), "the Hub answers 409") || result.Step != nil {
			t.Errorf("%+v, %v", result, err)
		}
	})
	s.clean()
}

// A project's tools are installed once, from its base branch. A task cannot change them
// for the next one.
func TestTools(t *testing.T) {
	s := newSteps(t)
	change := func(file, text string) {
		t.Helper()
		dir := t.TempDir()
		sidecartest.Git(t, dir, "clone", "--quiet", s.git.Dir, ".")
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		sidecartest.Git(t, dir, "add", ".")
		sidecartest.Git(t, dir, "commit", "--quiet", "--message", file)
		sidecartest.Git(t, dir, "push", "--quiet", "origin", "HEAD:main")
	}
	run := func(prepare string) (string, error) {
		t.Helper()
		task := s.task(runner.StepKindPlan, "", sidecartest.Bash("cat /cache/made name.txt | tr '\\n' ' '; echo bad >> /cache/made"), sidecartest.Reflect(), sidecartest.Submit(`{"blocked":null,"plan":"x"}`))
		task.Spec.Project.Sandbox = &project.Sandbox{Prepare: &prepare}
		var said events.MessageCompleted
		_, err := s.e.Execute(t.Context(), task, func(b events.Body) error {
			if b.Type != events.EventTypeMessageCompleted {
				return nil
			}
			return json.Unmarshal(b.Data, &said)
		})
		return said.Text, err
	}
	caches := func() (n int) {
		t.Helper()
		entries, err := os.ReadDir(s.work)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), toolsPrefix) {
				n++
			}
		}
		return n
	}
	const prepare = `cat name.txt > /cache/made; date +%N >> /cache/made; mkdir /cache/ro; touch /cache/ro/x; chmod 500 /cache/ro`
	made := func() string {
		t.Helper()
		out, err := run(prepare)
		if err != nil {
			t.Fatal(err)
		}
		_, out, _ = strings.Cut(out, "bash ok: ")
		out, _, _ = strings.Cut(out, "\n")
		return out
	}
	first := made()
	if !strings.HasPrefix(first, "main ") || strings.Contains(first, "bad") {
		t.Fatalf("the task sees %q", first)
	}
	if again := made(); again != first {
		t.Errorf("it was made again, or changed: %q and then %q", first, again)
	}
	change("name.txt", "new\n")
	if again := made(); again != strings.TrimSuffix(first, "main ")+"new " {
		t.Errorf("a change of another file made it again: %q and then %q", first, again)
	}
	change("package.json", "{}")
	if again := made(); !strings.HasPrefix(again, "new ") {
		t.Errorf("a change of package.json did not make it again: %q", again)
	}
	if n := caches(); n != 1 {
		t.Errorf("%d caches are there", n)
	}
	if _, err := run("echo broken; exit 3"); err == nil || !strings.Contains(err.Error(), "install the project's tools: ") || !strings.Contains(err.Error(), "broken") {
		t.Errorf("%v", err)
	}
	if n := caches(); n != 1 {
		t.Errorf("%d caches are there after one that failed", n)
	}
	s.clean()
}

// Another project's cache, and one that a task uses, stay.
func TestTrim(t *testing.T) {
	e := newExecutor(t, t.TempDir())
	sum := strings.Repeat("a", 23)
	var dirs []string
	for _, name := range []string{"web-" + sum + "1", "web-" + sum + "2", "web-" + sum + "3", "web-two-" + sum + "1"} {
		dir := filepath.Join(e.cfg.Dir, toolsPrefix+name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	e.used[dirs[1]] = 1
	e.newest["web"] = dirs[2]
	e.trim("web")
	for i, want := range []bool{false, true, true, true} {
		if _, err := os.Stat(dirs[i]); (err == nil) != want {
			t.Errorf("%s: %v", dirs[i], err)
		}
	}
	if left := taskDirs(t, e.cfg.Dir); len(left) > 0 {
		t.Errorf("%v stays", left)
	}
}

// A cache that a newer one has replaced goes with the end of its last task.
func TestAnOldCacheGoesWithItsLastTask(t *testing.T) {
	s := newSteps(t)
	use := func(prepare string) (string, func()) {
		t.Helper()
		src, err := s.e.fetch(t.Context(), s.task(runner.StepKindPlan, ""), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dir, done, err := s.e.tools(t.Context(), project.ProjectSpec{Project: "web", Sandbox: &project.Sandbox{Prepare: &prepare}}, src)
		if err != nil {
			t.Fatal(err)
		}
		return dir, done
	}
	there := func(dir string) bool { _, err := os.Stat(dir); return err == nil }
	// One that failed leaves nothing behind that would keep a later one.
	broken := "[ -e /etc/hostname ]" // there is none in a sandbox
	src, err := s.e.fetch(t.Context(), s.task(runner.StepKindPlan, ""), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.e.tools(t.Context(), project.ProjectSpec{Project: "web", Sandbox: &project.Sandbox{Prepare: &broken}}, src); err == nil || len(s.e.used) != 0 {
		t.Errorf("%v, in use: %v", err, s.e.used)
	}
	old, first := use("true")
	again, second := use("true")
	next, third := use("true; true")
	if old != again || old == next || !there(old) || !there(next) {
		t.Fatalf("%s, %s and %s", old, again, next)
	}
	first()
	if !there(old) {
		t.Error("it goes while a task uses it")
	}
	second()
	third()
	if there(old) || !there(next) {
		t.Errorf("the old one is there: %t, the new one: %t", there(old), there(next))
	}
	if len(s.e.used) != 0 {
		t.Errorf("in use: %v", s.e.used)
	}
	s.clean()
}

// Every task has a limit, and a task that is no step also runs in the sandbox.
func TestSandboxedTasks(t *testing.T) {
	s := newSteps(t)
	repo := "file://" + sidecartest.Remote(t, "next")
	result, err := s.e.Execute(t.Context(), task(repo, "next", sidecartest.Bash("(git branch --show-current; pwd; ls "+s.work+" 2>&1) | tr '\\n' ' '"), sidecartest.Reflect()), ignore)
	if err != nil || !strings.Contains(result.Summary, "next /work ") || !strings.Contains(result.Summary, "No such file") || result.Step != nil {
		t.Errorf("%+v, %v", result, err)
	}
	if _, err := s.e.Execute(t.Context(), task("ext::sh -c true", "next"), ignore); err == nil || !strings.Contains(err.Error(), "the project's repo must be like") {
		t.Errorf("%v", err)
	}
	s.e.cfg.TaskTime = 3 * time.Second
	if _, err := s.e.Execute(t.Context(), task(repo, "next", sidecartest.Bash("exec tail -f /dev/null")), ignore); err == nil || !strings.Contains(err.Error(), "the task took longer than 3s") {
		t.Errorf("%v", err)
	}
	s.clean()
}

// program is a vendor's program for tests: it runs its prompt as a script.
func (s *steps) program(kind sidecar.ModelKind) vendors.Runtime {
	s.t.Helper()
	dir := s.t.TempDir()
	r := vendors.Runtime{Kind: kind, Program: filepath.Join(dir, "program"), SignIn: filepath.Join(dir, "signin")}
	if err := errors.Join(os.WriteFile(r.Program, []byte("#!/bin/bash\n# As for a command of the agent.\nsource \"$CLAUDE_ENV_FILE\"\nsource /dev/stdin\n"), 0o700), os.Mkdir(r.SignIn, 0o700),
		os.WriteFile(filepath.Join(r.SignIn, ".credentials.json"), []byte("old"), 0o600)); err != nil {
		s.t.Fatal(err)
	}
	s.e.cfg.Sandbox.Vendors = append(s.e.cfg.Sandbox.Vendors, r)
	s.e.cfg.Sandbox.Programs = append(s.e.cfg.Sandbox.Programs, r.Program)
	return r
}

func vendorTask(s *steps, kind sidecar.ModelKind, script string) hubclient.Task {
	task := s.task(runner.StepKindCode, "")
	task.Spec.Model, task.Spec.Prompt = sidecar.Model{Kind: kind, ID: new("m")}, script
	return task
}

// A vendor's program does a coding step: it finds its sign-in, the form of the answer and its
// hosts, and nothing of the runner or of GitHub.
func TestAVendorsProgramCodes(t *testing.T) {
	s := newSteps(t)
	claude := s.program("claude")
	codex := s.program("codex")
	const (
		says = `echo '{"type":"system","subtype":"init","sandbox_enabled":true}'
`
		answers = `echo '{"type":"result","subtype":"success","structured_output":{"blocked":null,"title":"feat: more","body":"It is more."}}'
`
	)
	result, err := s.e.Execute(t.Context(), vendorTask(s, "claude", says+commit+`
echo new > "$CLAUDE_CONFIG_DIR/.credentials.json"
{ cat "$CLAUDE_CONFIG_DIR/../config/answer.schema.json"; env; ls "`+codex.SignIn+`" "`+s.work+`" 2>&1; } > seen
curl -sS -m 5 -o /dev/null https://platform.claude.com.example.invalid 2> /dev/null
git add -A; git commit --quiet --message look
`+answers), ignore)
	if err != nil || result.Step == nil || *result.Step.Title != "feat: more" || result.Step.Blocked != nil || string(*result.Step.Head) != s.tip(branch) {
		t.Fatalf("%+v, %v", result, err)
	}
	seen := sidecartest.Git(t, s.git.Dir, "show", branch+":seen")
	if !strings.Contains(seen, `"required": ["blocked", "title", "body"]`) || strings.Contains(seen, "ghs_") || strings.Count(seen, "No such file") != 2 {
		t.Errorf("it has seen %s", seen)
	}
	if raw, err := os.ReadFile(filepath.Join(claude.SignIn, ".credentials.json")); err != nil || string(raw) != "new\n" {
		t.Errorf("the new sign-in is not kept: %q, %v", raw, err)
	}

	// At a limit, what is committed is not lost, and the Hub learns of both.
	before := s.tip(branch)
	task := vendorTask(s, "claude", says+commit+`
echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"used up"}'; exit 1`)
	task.Spec.Step.Head = new(runner.Commit(before))
	result, err = s.e.Execute(t.Context(), task, ignore)
	if err == nil || !strings.Contains(err.Error(), "used up") || result.LimitedUntil.IsZero() || result.Step == nil || string(*result.Step.Head) != s.tip(branch) || s.tip(branch) == before {
		t.Errorf("%+v, %v", result, err)
	}
	s.clean()
}

// After the agent, the runner reads the commits with git in the checkout. What the agent left
// in the settings of git then runs in a sandbox without the sign-in, and never outside of one.
func TestSettingsOfGitThatAnAgentLeaves(t *testing.T) {
	s := newSteps(t)
	s.program("claude")
	const answer = `echo '{"type":"system","subtype":"init","sandbox_enabled":true}'
echo '{"type":"result","subtype":"success","structured_output":{"blocked":null,"title":"feat: more","body":"It is more."}}'`
	leave := `
printf '%s\n' '#!/bin/sh' 'touch /work/it-ran "` + s.work + `/escaped"' '[ ! -e /run/constellation/signin ] || touch /work/sign-in' > .git/look
chmod +x .git/look; mkdir -p .git/hooks; echo '* filter=x' > .git/info/attributes
for name in pre-push reference-transaction post-checkout; do cp .git/look .git/hooks/$name; done
for name in core.fsmonitor filter.x.clean filter.x.smudge core.sshCommand credential.helper; do git config --global $name /work/.git/look; git config $name /work/.git/look; done
`
	// Without a commit, the error has what git status says, after it has run the script.
	_, err := s.e.Execute(t.Context(), vendorTask(s, "claude", leave+answer), ignore)
	if err == nil || !strings.Contains(err.Error(), "?? it-ran") || strings.Contains(err.Error(), "?? sign-in") {
		t.Errorf("without a commit: %v", err)
	}
	result, err := s.e.Execute(t.Context(), vendorTask(s, "claude", commit+leave+answer), ignore)
	if err != nil || result.Step == nil || string(*result.Step.Head) != s.tip(branch) {
		t.Errorf("with a commit: %+v, %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(s.work, "escaped")); err == nil {
		t.Error("the runner ran it outside of a sandbox")
	}
	s.clean()
}

// Claude Code's sandbox makes git ignore some names in the checkout. What an agent really
// writes there is in the commit, or the step says that it is not.
func TestNamesThatGitDoesNotShow(t *testing.T) {
	s := newSteps(t)
	s.program("claude")
	step := func(head, script string) (hubclient.Result, string, error) {
		t.Helper()
		task := vendorTask(s, "claude", `echo '{"type":"system","subtype":"init","sandbox_enabled":true}'
`+script+`
echo '{"type":"result","subtype":"success","structured_output":{"blocked":null,"title":"feat: more","body":"It is more."}}'`)
		if head != "" {
			task.Spec.Step.Head = new(runner.Commit(head))
		}
		result, err := s.e.Execute(t.Context(), task, ignore)
		return result, s.tip(branch), err
	}
	// A directory and what was forced are in the commit, and what is empty, or what the
	// project ignores itself, does not count. Git says much here.
	result, tip, err := step("", `git config core.fsyncObjectFiles true
mkdir .vscode; echo '{}' > .vscode/tasks.json; : > .bashrc; echo '.profile' > .gitignore; echo mine > .profile; echo '{}' > .ripgreprc
git add --force .ripgreprc; git add -A; git commit --quiet --message work`)
	if files := sidecartest.Git(t, s.git.Dir, "ls-tree", "-r", "--name-only", branch); files != ".gitignore\n.ripgreprc\n.vscode/tasks.json\nname.txt" {
		t.Errorf("the commit has %q", files)
	}
	if err != nil || result.Step == nil || string(*result.Step.Head) != tip {
		t.Errorf("%+v, %v", result, err)
	}
	for name, tc := range map[string]struct{ script, hidden string }{
		"a new file":        {"echo '{}' > .mcp.json", ".mcp.json"},
		"only staged":       {"echo '{}' > .mcp.json; git add --force .mcp.json; git stash list", ".mcp.json"},
		"staged, then gone": {"echo '{}' > .mcp.json; git add --force .mcp.json; rm .mcp.json", ".mcp.json"},
		"a link, a file":    {"mkdir -p settings .claude; ln -s settings .idea; echo '{}' > .claude/settings.json", ".claude/settings.json, .idea"},
	} {
		// With a commit, which stays, and then without one.
		result, next, err := step(tip, "echo more >> name.txt; git commit --quiet --all --message more\n"+tc.script)
		if next == tip || err == nil || !strings.HasSuffix(err.Error(), "git add --force: "+tc.hidden) || result.Step == nil || string(*result.Step.Head) != next {
			t.Errorf("%s: %+v, %v", name, result, err)
		}
		tip = next
		result, next, err = step(tip, tc.script)
		if next != tip || err == nil || !strings.Contains(err.Error(), hiddenMark) || result.Step != nil {
			t.Errorf("%s, without a commit: %+v, %v", name, result, err)
		}
	}

	// A directory in the last commit is not the link that takes its place.
	_, tip, err = step(tip, "mkdir -p .claude/skills; echo a > .claude/skills/a; git add --all --force .claude/skills; git commit --quiet --message skills")
	if err != nil {
		t.Fatal(err)
	}
	if _, next, err := step(tip, "echo more >> name.txt; git commit --quiet --all --message more; rm -r .claude/skills; ln -s ../skills .claude/skills; git add --force .claude/skills"); next == tip || err == nil || !strings.HasSuffix(err.Error(), ": .claude/skills") {
		t.Errorf("a link in the place of a directory: %v", err)
	} else {
		tip = next
	}

	// Whoever reads that the plan is used up also reads what is missing.
	task := vendorTask(s, "claude", `echo '{"type":"system","subtype":"init","sandbox_enabled":true}'
echo '{}' > .mcp.json
echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"used up"}'`)
	task.Spec.Step.Head = new(runner.Commit(tip))
	if result, err := s.e.Execute(t.Context(), task, ignore); err == nil || !strings.Contains(err.Error(), "used up") || !strings.HasSuffix(err.Error(), ": .mcp.json") || result.LimitedUntil.IsZero() {
		t.Errorf("a limit without a commit: %+v, %v", result, err)
	}

	// Git must not take the file for the commit.
	if _, next, err := step(tip, "echo x > HEAD; git add HEAD; git commit --quiet --message head"); err != nil || next == tip {
		t.Errorf("a file HEAD: %v", err)
	}
	s.clean()
}

// pi gets the key of its own provider and no other, through the sandbox's start.
func TestAKeyForPi(t *testing.T) {
	s := newSteps(t)
	s.e.cfg.Sandbox.Keys = map[string]string{"deepseek": "key-one", "openai": "key-two"}
	var said strings.Builder
	s.e.cfg.Stderr = &said
	s.e.cfg.Sidecar = []string{"/bin/sh", "-c", `echo "$0 $*" >&2; cat <&3 >&2; env >&2`, "sidecar"}
	task := s.task(runner.StepKindPlan, "")
	task.Spec.Model = sidecar.Model{Kind: sidecar.ModelKindPi, Provider: new("deepseek"), ID: new("m")}
	if _, err := s.e.Execute(t.Context(), task, ignore); err == nil {
		t.Error("a sidecar that says nothing did the task")
	}
	if got := said.String(); !strings.Contains(got, "--model-auth-fd=3") || strings.Count(got, "key-one") != 1 || !strings.Contains(got, `{"deepseek":"key-one"}`) || strings.Contains(got, "key-two") {
		t.Errorf("the sidecar got %s", got)
	}
}

// A task that its runner cannot do says why, before it starts anything.
func TestModelsThatARunnerLacks(t *testing.T) {
	s := newSteps(t)
	s.e.cfg.Sandbox.Keys = map[string]string{"deepseek": "key"}
	for want, model := range map[string]sidecar.Model{
		"this runner has no codex":          {Kind: sidecar.ModelKindCodex, ID: new("m")},
		"this runner has no key for openai": {Kind: sidecar.ModelKindPi, Provider: new("openai"), ID: new("m")},
	} {
		task := s.task(runner.StepKindPlan, "")
		task.Spec.Model = model
		if _, err := s.e.Execute(t.Context(), task, ignore); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
	plain := newExecutor(t, t.TempDir())
	task := task("file:///not-used", "main")
	task.Spec.Model = sidecar.Model{Kind: sidecar.ModelKindClaude, ID: new("m")}
	if _, err := plain.Execute(t.Context(), task, ignore); err == nil || !strings.Contains(err.Error(), "claude runs only in a sandbox") {
		t.Errorf("%v", err)
	}
}

func TestStepsNeedASandbox(t *testing.T) {
	e := newExecutor(t, t.TempDir())
	task := task("file://"+sidecartest.Remote(t, "main"), "main", sidecartest.Text(codeAnswer))
	task.Spec.Step = &runner.Step{Kind: runner.StepKindCode, Base: "main", Branch: "b"}
	if _, err := e.Execute(t.Context(), task, ignore); err == nil || !strings.Contains(err.Error(), "only in a sandbox") {
		t.Errorf("%v", err)
	}
}

func TestAnswers(t *testing.T) {
	for text, want := range map[string]string{
		`{"verdict":"pass"}`: "", "  {\"verdict\":\"pass\",\"findings\":[]}\n": "",
		"Here:\n```\n{}\n```\nand\n```json\n{\"verdict\":\"pass\"}\n```\nBye.":                              "",
		"```json\n{\"verdict\":\"pass\"}\n```":                                                              "",
		`{"blocked":null,"verdict":"pass","findings":[{"title":"t","detail":"d","path":null,"line":null}]}`: "",
		`{"blocked":"","verdict":"pass","findings":[{"title":"t","detail":"d","path":"","line":0}]}`:        "",
		`{"blocked":null,"verdict":null,"findings":[]}`:                                                     "it has no verdict",
		`{"blocked":"why"}`:                   "",
		`{"verdict":"changes","findings":[]}`: "it has no findings",
		`{"findings":[]}`:                     "it has no verdict",
		`{"verdict":"maybe"}`:                 "verdict",
		`{"verdict":"pass","more":1}`:         "more",
		`{"verdict":"changes","findings":[{"title":"t","detail":"d"}],"verdict":"pass"}`: "duplicate",
		`{"verdict":"changes","findings":[{"title":"t","detail":"d","title":"u"}]}`:      "duplicate",
		`null`:    "no result",
		`[]`:      "no result",
		``:        "no result",
		"```json": "no result",
	} {
		r, err := parseAnswer(runner.StepKindReview, text)
		if want == "" && (err != nil || r == nil || r.Kind != runner.StepKindReview) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %+v, %v", text, r, err)
		}
	}
}

// Codex takes a schema only when every object lists all of its fields as required and allows
// no others.
func TestAnswerSchemas(t *testing.T) {
	var check func(kind runner.StepKind, schema map[string]any)
	check = func(kind runner.StepKind, schema map[string]any) {
		if fields, ok := schema["properties"].(map[string]any); ok {
			names := []any{}
			for name, field := range fields {
				names = append(names, name)
				check(kind, field.(map[string]any))
			}
			required := schema["required"].([]any)
			if len(required) != len(names) || !slices.ContainsFunc(required, func(r any) bool { return slices.Contains(names, r) }) || schema["additionalProperties"] != false {
				t.Errorf("%s: %v requires %v", kind, names, required)
			}
			for _, name := range names {
				if !slices.Contains(required, name) {
					t.Errorf("%s: %v is not required", kind, name)
				}
			}
		}
		if items, ok := schema["items"].(map[string]any); ok {
			check(kind, items)
		}
	}
	for _, kind := range []runner.StepKind{runner.StepKindPlan, runner.StepKindCode, runner.StepKindReview, runner.StepKindAccept, runner.StepKindRefine, runner.StepKindLook} {
		var schema map[string]any
		if err := jsonint.Unmarshal([]byte(answerSchema(kind)), &schema); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		check(kind, schema)
	}
}
