package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/bketelsen/constellation/internal/huburl"
	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// source is a bare repository beside the sandbox of a task. A program in a sandbox can
// read it and never writes to it. So git, outside, only works on what it got from the
// remote, and on the commits of an agent after it has checked them.
type source struct {
	dir    string // the bare repository
	url    string
	base   string // the branch that the work is for
	branch string // the branch to work on
	start  string // the commit to start from
	// Who the commits are by.
	name, email string
}

const (
	pushTime = 2 * time.Minute
	lookTime = 30 * time.Second
	// pushPatience is how long a push waits for a Hub or a GitHub that does not answer.
	pushPatience = 30 * time.Minute
	firstPause   = 5 * time.Second
	// maxBundle is how much an agent can add to a repository in one step.
	maxBundle = 200 << 20
)

// fetch gets what a task works on. A step comes with access from the Hub. Another task
// uses the sign-in of the runner's user.
func (e *Executor) fetch(ctx context.Context, task hubclient.Task, dir string) (source, error) {
	spec := task.Spec.Project
	s := source{dir: filepath.Join(dir, "source.git"), url: spec.Repo, base: spec.Branch, name: "Constellation", email: "agent@constellation.invalid"}
	if s.base == "" {
		s.base = "main" // the schema's default
	}
	s.branch = s.base
	step := task.Spec.Step
	if step == nil {
		if err := repourl.Check(spec.Repo); err != nil {
			return s, err
		}
		if _, err := git(ctx, dir, cloneEnv, "clone", "--quiet", "--bare", "--branch="+s.base, "--", s.url, s.dir); err != nil {
			return s, err
		}
		start, err := s.commit(ctx, "refs/heads/"+s.base)
		s.start = start
		return s, err
	}

	access, err := e.cfg.Access(ctx, task.LeaseID, false)
	if err != nil {
		return s, fmt.Errorf("get access to the repository: %w", err)
	}
	s.url, s.base, s.branch, s.name, s.email = access.Url, step.Base, step.Branch, access.AuthorName, access.AuthorEmail
	if s.base == s.branch {
		return s, fmt.Errorf("the step is to work on %s itself", s.base)
	}
	env, err := withAccess(access)
	if err != nil {
		return s, err
	}
	// An earlier attempt can have pushed before its runner was lost. The work of another one
	// could not be pushed, so the Hub has to look first.
	if step.Kind == runner.StepKindCode {
		old := tipBefore(step)
		if tip, err := s.look(ctx, dir, s.url, env); err != nil {
			return s, err
		} else if tip != old {
			return s, s.moved(tip, old)
		}
	}
	if _, err := git(ctx, dir, env, "init", "--quiet", "--bare", "--initial-branch="+s.base, s.dir); err != nil {
		return s, err
	}
	refs := []string{"+refs/heads/" + s.base + ":refs/heads/" + s.base}
	if step.Head != nil {
		// By its id: the branch can be somewhere else by now.
		refs = append(refs, "+"+string(*step.Head)+":refs/heads/"+s.branch)
	}
	if _, err := git(ctx, s.dir, env, append([]string{"fetch", "--quiet", "--no-write-fetch-head", "--", s.url}, refs...)...); err != nil {
		return s, err
	}
	if step.Head != nil {
		s.start = string(*step.Head)
		return s, nil
	}
	if s.start, err = s.commit(ctx, "refs/heads/"+s.base); err != nil {
		return s, err
	}
	_, err = git(ctx, s.dir, cleanEnv, "update-ref", "refs/heads/"+s.branch, s.start)
	return s, err
}

// commit returns the id of the commit that a name in the repository stands for.
func (s source) commit(ctx context.Context, name string) (string, error) {
	out, err := git(ctx, s.dir, cleanEnv, "rev-parse", "--verify", "--end-of-options", name+"^{commit}")
	return strings.TrimSpace(out), err
}

const (
	// checkoutScript makes the checkout in a sandbox: what it reads can be the work of an
	// agent in an earlier round.
	checkoutScript = `set -e
git config --global user.name "$3"
git config --global user.email "$4"
git config --global advice.detachedHead false
git clone --quiet --branch="$1" ` + sandbox.Source + ` ` + sandbox.Work + `
git remote set-url origin "$2"`

	// commitsScript puts the new commits into a file, or says what is not committed. It runs
	// git where an agent could change everything, so nothing that it says counts.
	//
	// After the commit to start from, its arguments are names that git does not show to the
	// agent. A line with hiddenMark says that there is such a file or link, with something in
	// it, in the checkout or only staged, that the last commit lacks and the project does not
	// ignore.
	commitsScript = `set -e
for name in "${@:2}"; do
	if [ "$(git cat-file -t "HEAD:$name" 2> /dev/null)" = blob ]; then continue; fi
	staged=$(git cat-file -s ":$name" 2> /dev/null) || staged=0
	if [ -f "$name" ] && [ -s "$name" ] || [ -L "$name" ] || [ "$staged" -gt 0 ]; then
		case $(git check-ignore --no-index --verbose -- "$name" 2> /dev/null) in .git/info/exclude:*) echo "` + hiddenMark + `$name" ;; esac
	fi
done
if [ "$(git rev-parse --verify HEAD)" = "$1" ]; then git status --short | head -n 20; exit; fi
git bundle create --quiet ` + sandbox.Out + `/commits HEAD "^$1" --`
)

const hiddenMark = "not shown by git: "

// hidden returns those of the names that commitsScript found.
func hidden(said string, names []string) error {
	var found []string
	for _, name := range names {
		if slices.Contains(strings.Split(said, "\n"), hiddenMark+name) {
			found = append(found, name)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("new files are in no commit, because git ignores these names here without git add --force: %s", strings.Join(found, ", "))
}

// take reads the commits that commitsScript left in out. It returns the newest one, or
// "" when there is none.
func (s source) take(ctx context.Context, out string) (string, error) {
	// Whatever a program in the sandbox made there: a link to a file of this user, a pipe
	// that nobody writes to.
	in, err := os.OpenFile(filepath.Join(out, "commits"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	defer in.Close() //nolint:errcheck // it was only read
	if info, err := in.Stat(); err != nil {
		return "", err
	} else if !info.Mode().IsRegular() {
		return "", errors.New("the commits are no file")
	}
	bundle := s.dir + ".commits"
	file, err := os.OpenFile(bundle, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(file, io.LimitReader(in, maxBundle+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	if n > maxBundle {
		return "", fmt.Errorf("the new commits are larger than %d MiB", maxBundle>>20)
	}
	const name = "refs/constellation/new"
	env := append(cleanEnv[:len(cleanEnv):len(cleanEnv)], "GIT_ALLOW_PROTOCOL=file")
	if _, err := git(ctx, s.dir, env, "-c", "fetch.fsckObjects=true", "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--", bundle, "+HEAD:"+name); err != nil {
		return "", err
	}
	commit, err := s.commit(ctx, name)
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, s.dir, cleanEnv, "merge-base", "--is-ancestor", s.start, commit); err != nil {
		return "", fmt.Errorf("the new commits do not go on from %s, where the task started", s.start)
	}
	return commit, nil
}

// tipBefore is where the branch must be before a push: "" when the step begins it.
func tipBefore(step *runner.Step) string {
	if step.Head == nil {
		return ""
	}
	return string(*step.Head)
}

// push brings a commit to the branch, which must still be where the task found it. While
// nobody answers, it goes on for a while, as long as the task has its lease: the commit is
// nowhere else. maybe says that the
// commit is on the branch, or that it can be there, now or in a moment.
func (e *Executor) push(ctx context.Context, task hubclient.Task, s source, commit string) (maybe bool, err error) {
	old := tipBefore(task.Spec.Step)
	refusals, pause, giveUp := 0, firstPause, e.cfg.Clock.Now().Add(pushPatience)
	for {
		access, err := e.cfg.Access(ctx, task.LeaseID, true)
		if errors.Is(err, hubclient.ErrNoAccess) {
			return maybe, fmt.Errorf("get access to push: %w", err)
		} else if err == nil {
			var env []string
			if env, err = withAccess(access); err != nil {
				return maybe, err
			}
			if !task.Held() {
				return maybe, hubclient.ErrLeaseLost
			}
			limited, cancel := context.WithTimeout(ctx, pushTime)
			_, err = git(limited, s.dir, env, "push", "--quiet", "--no-verify", "--force-with-lease=refs/heads/"+s.branch+":"+old, "--", access.Url, commit+":refs/heads/"+s.branch)
			cancel()
			if err == nil {
				return true, nil
			}
			// git says so when the remote has answered. Otherwise the push can have arrived,
			// or still be on its way, whatever the branch shows now.
			refused := strings.Contains(err.Error(), "rejected]")
			maybe = maybe || !refused
			if refused {
				refusals++
			}
			if ctx.Err() != nil {
				return maybe, fmt.Errorf("push: %w", err)
			}
			tip, lookErr := s.look(ctx, s.dir, access.Url, env)
			switch {
			case lookErr != nil:
				err = errors.Join(err, lookErr)
			case tip == commit:
				return true, nil
			case tip != old:
				return maybe, s.moved(tip, old)
			}
		}
		if ctx.Err() != nil || refusals == 3 || !e.cfg.Clock.Now().Before(giveUp) {
			return maybe, fmt.Errorf("push: %w", err)
		}
		e.cfg.Logger.Warn("the push did not work, trying again", "task", task.ID, "error", err)
		select {
		case <-ctx.Done():
		case <-e.cfg.Clock.At(e.cfg.Clock.Now().Add(pause)):
		}
		pause = min(2*pause, time.Minute)
	}
}

func (s source) moved(tip, old string) error {
	return fmt.Errorf("somebody else changed the branch %s: it is at %q and not at %q", s.branch, tip, old)
}

// look returns the commit of the branch at the remote, "" without a branch.
func (s source) look(ctx context.Context, dir, url string, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	out, err := git(ctx, dir, env, "ls-remote", "--quiet", "--", url, "refs/heads/"+s.branch)
	if err != nil {
		return "", err
	}
	if m := regexp.MustCompile(`(?m)^([0-9a-f]{40,64})\trefs/heads/` + regexp.QuoteMeta(s.branch) + `$`).FindStringSubmatch(out); m != nil {
		return m[1], nil
	}
	return "", nil
}

// cleanEnv keeps the settings of the runner's user and of the machine away from git, and
// every transport. Its messages are in English, because push reads them.
var cleanEnv = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_ALLOW_PROTOCOL="}

// withAccess returns the environment in which git reaches the repository with the token
// from the Hub. The environment of a process is not in the list of processes, as its
// arguments are, and no program of an agent runs where it could read it.
func withAccess(access runner.GitAccess) ([]string, error) {
	u, err := huburl.Parse(access.Url)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.User != nil {
		return nil, errors.New("the Hub gives an address for the repository that the runner does not use")
	}
	secret := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + access.Token))
	return append(cleanEnv[:len(cleanEnv):len(cleanEnv)], "GIT_ALLOW_PROTOCOL="+u.Scheme, "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=http."+access.Url+".extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+secret,
		"GIT_CONFIG_KEY_1=http.followRedirects", "GIT_CONFIG_VALUE_1=false"), nil
}

// git runs git as a session runs its sidecar, so none of its processes outlives the
// lease. It returns all that git prints, up to 16 MiB.
func git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	return run(ctx, dir, env, append([]string{"git"}, args...)...)
}

// run runs a command. An error has the end of what it printed.
func run(ctx context.Context, dir string, env []string, command ...string) (string, error) {
	var out limited
	err := session.Run(ctx, dir, env, &out, command...)
	if err == nil && out.full {
		err = fmt.Errorf("%s prints too much", filepath.Base(command[0]))
	}
	if err != nil {
		var end tail
		_, _ = end.Write(out.buf.Bytes())
		return "", fmt.Errorf("%w\n%s", err, strings.ToValidUTF8(string(bytes.TrimSpace(end)), "?"))
	}
	return out.buf.String(), nil
}

const maxOutput = 16 << 20

// limited keeps the end of what is written to it, at most maxOutput.
// The buffer has a name, because its ReadFrom would get around Write.
type limited struct {
	buf  bytes.Buffer
	full bool
}

func (l *limited) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > maxOutput {
		l.buf.Reset()
		l.full = true
	}
	return l.buf.Write(p)
}
