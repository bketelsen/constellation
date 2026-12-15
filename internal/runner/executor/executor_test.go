package executor

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

func newExecutor(t *testing.T, dir string) *Executor {
	t.Helper()
	e, err := New(Config{Dir: dir, Sidecar: sidecartest.Command(t), Stderr: t.Output(), Logger: slog.New(slog.NewTextHandler(t.Output(), nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}

func task(repo, branch string, steps ...sidecar.ModelScriptElem) hubclient.Task {
	return hubclient.Task{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", LeaseID: "01ARZ3NDEKTSV4RRFFQ69G5FAW", Attempt: 1, Held: func() bool { return true },
		Spec: runner.TaskSpec{AgentID: "coder", Prompt: "go", ProjectVersion: 1, Model: sidecartest.Scripted(steps...),
			Project: project.ProjectSpec{Project: "web", Owner: "acme", Repo: repo, Branch: branch}}}
}

// taskDirs returns the directories of tasks in a work directory.
func taskDirs(t *testing.T, work string) (dirs []string) {
	t.Helper()
	entries, err := os.ReadDir(work)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), taskPrefix) {
			dirs = append(dirs, entry.Name())
		}
	}
	return dirs
}

func ignore(events.Body) error { return nil }

// The agent works in a checkout of the project's branch, its events go to emit,
// and nothing of the task stays, also not what it made read-only.
func TestExecute(t *testing.T) {
	remote, work := sidecartest.Remote(t, "main", "next"), t.TempDir()
	e := newExecutor(t, work)
	for branch, want := range map[string]string{"next": "next", "": "main"} {
		var types []events.EventType
		result, err := e.Execute(t.Context(), task("file://"+remote, branch,
			sidecartest.Bash(`echo $(cat name.txt; git branch --show-current; pwd) "$TMPDIR"; mkdir -p "$TMPDIR/a/b"; chmod 500 "$TMPDIR/a/b" "$TMPDIR/a"`), sidecartest.Reflect()),
			func(body events.Body) error {
				types = append(types, body.Type)
				return nil
			})
		if err != nil || result.Status != runner.TaskDoneStatusDone {
			t.Fatalf("%+v, %v", result, err)
		}
		_, answer, _ := strings.Cut(result.Summary, "bash ok: ")
		lines := strings.Fields(answer)
		if len(lines) != 4 || lines[0] != want || lines[1] != want || !strings.HasPrefix(lines[2], work+"/") || filepath.Dir(lines[2]) != filepath.Dir(lines[3]) {
			t.Errorf("the agent saw %q", lines)
		}
		for _, want := range []events.EventType{events.EventTypeTurnStarted, events.EventTypeToolFinished, events.EventTypeTurnFinished} {
			if !slices.Contains(types, want) {
				t.Errorf("no %s in %v", want, types)
			}
		}
		if dirs := taskDirs(t, work); len(dirs) > 0 {
			t.Errorf("%v stays", dirs)
		}
	}
}

// Each way in which a task can fail ends it with a reason, leaves nothing
// behind, and lets the next task run.
func TestFailures(t *testing.T) {
	repo, work := "file://"+sidecartest.Remote(t, "main"), t.TempDir()
	e := newExecutor(t, work)
	ran := filepath.Join(t.TempDir(), "ran")
	ok := sidecartest.Text("done")
	lost := task(repo, "main", sidecartest.Bash("touch "+ran), sidecartest.Reflect())
	lost.Held = func() bool { return false }
	for name, tc := range map[string]struct {
		task hubclient.Task
		emit func(events.Body) error
		want string
	}{
		"no such branch":     {task(repo, "nope", ok), ignore, "Remote branch nope not found"},
		"no such repository": {task(repo+"x", "main", ok), ignore, "clone: git: exit status 128"},
		"a forbidden URL":    {task("ext::sh -c touch% "+ran, "main", ok), ignore, "the project's repo must be like"},
		"an option as URL":   {task("--upload-pack=touch "+ran, "main", ok), ignore, "the project's repo must be like"},
		"an option as branch": {task(repo, "--upload-pack=touch "+ran, ok), ignore,
			"Remote branch --upload-pack=touch " + ran + " not found"},
		"an event that is not recorded": {task(repo, "main", ok), func(events.Body) error { return hubclient.ErrBufferFull }, "turn.started was not recorded: the event buffer is full"},
		"a crash of the sidecar":        {task(repo, "main", sidecartest.Bash("kill -KILL $PPID; exec tail -f /dev/null"), ok), ignore, "the sidecar died: signal: killed"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := e.Execute(t.Context(), tc.task, tc.emit); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v, want %q", err, tc.want)
			}
		})
	}
	// Right after a machine sleep the context can still be alive.
	if result, err := e.Execute(t.Context(), lost, ignore); err != nil || !strings.Contains(result.Summary, "the lease was lost") {
		t.Errorf("a command without the lease: %+v, %v", result, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("a command ran that must not")
	}
	if dirs := taskDirs(t, work); len(dirs) > 0 {
		t.Errorf("%v stays", dirs)
	}
	if result, err := e.Execute(t.Context(), task(repo, "main", ok), ignore); err != nil || result.Summary != "done" {
		t.Errorf("the next task: %+v, %v", result, err)
	}
}

// The end of the context ends the task, in the clone and in the turn.
func TestCancel(t *testing.T) {
	e := newExecutor(t, t.TempDir())
	repo := "file://" + sidecartest.Remote(t, "main")
	t.Run("turn", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		_, err := e.Execute(ctx, task(repo, "main", sidecartest.Bash("exec tail -f /dev/null")), func(body events.Body) error {
			if body.Type == events.EventTypeToolStarted {
				cancel(hubclient.ErrCancelled)
			}
			return nil
		})
		if !errors.Is(err, hubclient.ErrCancelled) {
			t.Errorf("%v, want ErrCancelled", err)
		}
	})
	t.Run("clone", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(hubclient.ErrCancelled)
		if _, err := e.Execute(ctx, task(repo, "main"), ignore); !errors.Is(err, hubclient.ErrCancelled) || !strings.HasPrefix(err.Error(), "clone: ") {
			t.Errorf("%v, want ErrCancelled", err)
		}
	})
	if dirs := taskDirs(t, e.cfg.Dir); len(dirs) > 0 {
		t.Errorf("%v stays", dirs)
	}
}

// One runner has the work directory. The next one removes what a killed runner
// left there, and nothing else.
func TestWorkDirectory(t *testing.T) {
	work := filepath.Join(t.TempDir(), "new", "work")
	first := newExecutor(t, work)
	old, other := filepath.Join(work, taskPrefix+"old", "repo"), filepath.Join(work, "mine")
	for _, dir := range []string{old, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Dir(old), 0o500); err != nil {
		t.Fatal(err)
	}
	if _, err := New(first.cfg); err == nil || !strings.Contains(err.Error(), "another runner uses it") {
		t.Errorf("a second runner: %v", err)
	}
	if len(taskDirs(t, work)) != 1 {
		t.Error("the second runner removed a task of the first")
	}
	first.Close()
	newExecutor(t, work)
	if dirs := taskDirs(t, work); len(dirs) > 0 {
		t.Errorf("%v stays", dirs)
	}
	if _, err := os.Stat(other); err != nil {
		t.Error(err)
	}
}

// The path of a work directory is not a pattern. Each of these, read as one, also
// matches the directory of another runner.
func TestWorkDirectoryIsNoPattern(t *testing.T) {
	for _, name := range []string{"work[12]", "work?", "work*", `work\1`} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			own, other := filepath.Join(parent, name), filepath.Join(parent, "work1")
			for _, work := range []string{own, other} {
				if err := os.MkdirAll(filepath.Join(work, taskPrefix+"old", "repo"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			newExecutor(t, own)
			if dirs := taskDirs(t, own); len(dirs) > 0 {
				t.Errorf("%v stays in the runner's own directory", dirs)
			}
			if len(taskDirs(t, other)) != 1 {
				t.Error("the runner removed a task of another runner")
			}
		})
	}
}

func TestCheckRepo(t *testing.T) {
	for _, repo := range []string{"https://example.com/a/b.git", "https://example.com:8443/b", "ssh://git@example.com/b.git", "ssh://example.com:22/b", "git@example.com:a/b.git", "file:///srv/git/b.git"} {
		if err := checkRepo(repo); err != nil {
			t.Errorf("%s: %v", repo, err)
		}
	}
	const secret = "hunter2"
	for _, repo := range []string{"", "-u", "--upload-pack=x", "ext::sh -c x", "EXT::x", "a@b::x", "fd::17", "http://example.com/b", "git://example.com/b", "ftp://example.com/b",
		"/srv/git/b", "../b", "b", "file://host/b", "file:b", "https:///b", "https:b", "ssh://-oProxyCommand=x/b", "ssh://-x@host/b", "-oProxyCommand=x@host:b", "a@-host:b", "a@b:-x", "a@b: x",
		"https://" + secret + "@example.com/b", "https://u:" + secret + "@example.com/b", "ssh://u:" + secret + "@example.com/b",
		"https://example.com/b?token=" + secret, "https://example.com/b#" + secret, "https://u:" + secret + "@%zz/b", "https://example.com/\n" + secret} {
		if err := checkRepo(repo); err == nil {
			t.Errorf("%q is allowed", repo)
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%q: the error repeats the credential: %v", repo, err)
		}
	}
}

func TestTail(t *testing.T) {
	var got tail
	for _, text := range []string{"lost", strings.Repeat("x", 1990), "the reason"} {
		if n, err := got.Write([]byte(text)); n != len(text) || err != nil {
			t.Fatal(n, err)
		}
	}
	if len(got) != 2000 || !bytes.HasSuffix(got, []byte("xthe reason")) {
		t.Errorf("%d bytes, %q", len(got), got)
	}
}
