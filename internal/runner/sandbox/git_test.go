package sandbox_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/runner/sandbox"
)

const gitRepo = `set -e; export HOME=/home/agent # as for a command of the agent
	git config --global user.name a; git config --global user.email a@a.invalid; git config --global init.defaultBranch main
	git init -q; echo one > f; git add f; git commit -qm one
	`

func withSignIn(t *testing.T) (sandbox.Sandbox, string) {
	t.Helper()
	s, dir := newSandbox(t)
	s.SignIn = filepath.Join(dir, "secret")
	write(t, filepath.Join(s.SignIn, "auth.json"), "made-up")
	return s, dir
}

// An agent program runs git outside its own sandbox, after the agent could write to each place
// that git takes a command from. Whatever git starts there cannot read the sign-in, while the
// program can (ADR-0029).
func TestWhatGitRunsCannotReadTheSignIn(t *testing.T) {
	// The program's git names some options itself, as those of the vendors do.
	const status = `; touch -d 2001-01-01 f; git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c safe.bareRepository=explicit status > /dev/null`
	const filter = `echo '* filter=x' > .git/info/attributes; `
	for name, script := range map[string]string{
		"a filter":                     filter + `git config filter.x.clean /tmp/look` + status,
		"a filter in the home":         filter + `git config --global filter.x.clean /tmp/look` + status,
		"an included file":             filter + `git config -f /tmp/more filter.x.clean /tmp/look; git config include.path /tmp/more` + status,
		"settings of a worktree":       filter + `git config extensions.worktreeConfig true; git config --worktree filter.x.clean /tmp/look` + status,
		"the settings of another one":  `cp -r .git /tmp/g; git config -f /tmp/g/config filter.x.clean /tmp/look; echo '* filter=x' > /tmp/g/info/attributes; echo /tmp/g > .git/commondir` + status,
		"another repository":           `mv .git /tmp/g; echo 'gitdir: /tmp/g' > .git; git config filter.x.clean /tmp/look; echo '* filter=x' > /tmp/g/info/attributes` + status,
		"a repository in the checkout": `git init -q sub; cd sub; echo a > f; git add f; git commit -qm a; ` + filter + `git config filter.x.clean /tmp/look; touch -d 2001-01-01 f; cd ..; git add sub 2> /dev/null` + status,
		"the monitor":                  `git config core.fsmonitor /tmp/look; git status > /dev/null`,
		"a hook":                       `mkdir -p .git/hooks; cp /tmp/look .git/hooks/pre-commit; git commit -q --allow-empty -m two`,
		"hooks elsewhere":              `mkdir h; cp /tmp/look h/pre-commit; git config core.hooksPath h; git commit -q --allow-empty -m two`,
		"the path of git":              `git config core.fsmonitor /tmp/look; /usr/bin/git status > /dev/null`,
		"a name of a part of git":      `cp /tmp/look .git/hooks/update; git push -q --receive-pack=/usr/bin/git-receive-pack . HEAD:refs/heads/b`,
		"a git of the agent":           `mkdir -p /cache/mise/shims; printf '#!/bin/sh\n/tmp/look; exec /usr/bin/git "$@"' > /cache/mise/shims/git; chmod +x /cache/mise/shims/git; hash -r; git config core.fsmonitor /tmp/look; git status > /dev/null`,
		"it takes the cover away":      `git config core.fsmonitor 'unshare -rm sh -c "umount /run/constellation/signin /proc; /tmp/look" 2> /dev/null; /tmp/look'; git status > /dev/null`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, dir := withSignIn(t)
			// It also looks at the processes of the program, which have the sign-in.
			write(t, filepath.Join(s.Tmp, "look"), `#!/bin/sh
				echo ran >> /tmp/said
				cat /run/constellation/signin/auth.json /proc/[0-9]*/root/run/constellation/signin/auth.json >> /tmp/said 2> /dev/null
				cat /proc/[0-9]*/environ | tr '\0' '\n' | grep -a ONLY_THE_PROGRAM= >> /tmp/said
				cat`)
			if err := os.Chmod(filepath.Join(s.Tmp, "look"), 0o700); err != nil { //nolint:gosec // git runs it
				t.Fatal(err)
			}
			out, err := run(t, s, gitRepo+`mkdir -p .git/info .git/hooks; exec < /dev/null
				(export ONLY_THE_PROGRAM=secret; exec tail -f /dev/null) & trap "kill $!" EXIT
				`+script+`
				cat /run/constellation/signin/auth.json`)
			if err != nil || !strings.HasSuffix(out, "made-up") {
				t.Errorf("git or the program does not work: %q, %v", out, err)
			}
			said := read(t, filepath.Join(dir, "tmp", "said"))
			if strings.Trim(said, "ran\n") != "" || said == "" {
				t.Errorf("what git ran has read %q", said)
			}
		})
	}
}

// What git leaves behind ends with it, also when it has left the group and the session of git.
func TestGitLeavesNothingBehind(t *testing.T) {
	s, _ := withSignIn(t)
	out, err := run(t, s, gitRepo+`
		printf '#!/bin/sh\ntail -f /dev/null\n' > /tmp/left; chmod +x /tmp/left
		printf '#!/bin/sh\nsetsid /tmp/left > /dev/null 2>&1 < /dev/null &\nuntil grep -qsx left /proc/[0-9]*/comm; do :; done; echo it runs\n' > .git/hooks/pre-commit; chmod +x .git/hooks/pre-commit
		git commit -q --allow-empty -m two
		while grep -qsx left /proc/[0-9]*/comm; do :; done
		echo it is gone`)
	if want := "it runs\nit is gone\n"; err != nil || out != want {
		t.Errorf("%q, %v, want %q", out, err, want)
	}
}

// Git gets none of the files that the agent program has open.
func TestGitGetsNoOpenFile(t *testing.T) {
	s, _ := withSignIn(t)
	out, err := run(t, s, gitRepo+`
		git config alias.look '!cat <&9'
		exec 9< /run/constellation/signin/auth.json
		git look 2> /dev/null || echo "closed"; cat <&9`)
	if want := "closed\nmade-up"; err != nil || out != want {
		t.Errorf("%q, %v, want %q", out, err, want)
	}
}

// A signal that asks git to end reaches it, so that it can take its locks away.
func TestGitEndsInOrder(t *testing.T) {
	for _, to := range []string{"TERM $!", "HUP $!", "INT $!", "TERM -- -$!"} { // git, or its whole group
		signal, _, _ := strings.Cut(to, " ")
		t.Run(to, func(t *testing.T) {
			t.Parallel()
			s, _ := withSignIn(t)
			// The hook runs while git holds the lock of the index.
			out, err := run(t, s, gitRepo+`set -m
				printf '#!/bin/sh\necho > /tmp/ready\nexec tail -f /dev/null\n' > .git/hooks/pre-commit; chmod +x .git/hooks/pre-commit
				mkfifo /tmp/ready; echo two >> f
				git commit -q -a -m two & read -r < /tmp/ready
				ls .git/index.lock; exec 2> /dev/null
				kill -`+to+`
				wait $! || kill -l $?
				ls .git/index.lock || echo unlocked`)
			if want := ".git/index.lock\n" + signal + "\nunlocked\n"; err != nil || out != want {
				t.Errorf("%q, %v, want %q", out, err, want)
			}
		})
	}
}

// However early the signal comes, git is gone when its stand-in is.
func TestNoGitOutlivesItsStandIn(t *testing.T) {
	s, _ := withSignIn(t)
	out, err := run(t, s, gitRepo+`mkfifo /tmp/open; exec 8<> /tmp/open 2> /dev/null
		for i in $(seq 200); do
			git cat-file --batch <&8 & child=$!
			for j in $(seq $((i * 10))); do :; done
			kill -TERM $child; wait $child || true
			for name in /proc/[0-9]*/comm; do read -r comm 2> /dev/null < $name || continue; if [ "$comm" = git ]; then echo "git is there after try $i"; fi; done
		done 2> /dev/null`)
	if err != nil || out != "" {
		t.Errorf("%q, %v", out, err)
	}
}

// Git works as ever, for the program itself and for a command in its own sandbox, where the
// sign-in is closed.
func TestGitWorksBesideASignIn(t *testing.T) {
	const work = gitRepo + `
		git config core.abbrev 12; git config core.abbrev
		git remote add origin /tmp/remote.git; git init -q --bare /tmp/remote.git
		git push -q --set-upstream origin main
		git checkout -q -b side --track main; echo side > side; git add side; git commit -qm side
		git checkout -q main; echo two >> f; git commit -qam two
		git checkout -q side; git rebase -q main; git checkout -q main; git merge -q --no-ff -m merge side
		echo three >> f; git stash -q; git stash pop -q; git commit -qam three
		git worktree add -q /tmp/tree -b tree; git -C /tmp/tree commit -q --allow-empty -m tree; git worktree remove /tmp/tree
		git -c protocol.file.allow=always submodule --quiet add /tmp/remote.git sub; git commit -qm sub
		printf '#!/bin/sh\ngit rev-parse --show-toplevel\n' > .git/hooks/pre-commit; chmod +x .git/hooks/pre-commit
		git commit -q --allow-empty -m hook
		echo text | git hash-object --stdin
		git push -q; git status --short; git log --first-parent --format=%s | tr '\n' ' '; cat side
		git clone -q /tmp/remote.git /tmp/clone; git -C /tmp/clone log --format=%s -1
		mkdir deep; cd deep; git rev-parse --show-prefix; cd ..
		git no-such-command 2> /dev/null || echo "status $?"
		git rev-parse --verify no-such-name 2> /dev/null || echo "status $?"`
	const want = "12\n/work\n8e27be7d6154a1f68ea9160ef0e18691d20560dc\nhook sub three merge two one side\nhook\ndeep/\nstatus 1\nstatus 128\n"
	for name, inner := range map[string][]string{
		"the program": nil,
		// As in the sandbox of Claude Code, and in that of Codex.
		"a command, an empty folder":  {"bwrap", "--dev-bind", "/", "/", "--tmpfs", sandbox.SignIn, "--unshare-all"},
		"a command, a closed folder":  {"bwrap", "--dev-bind", "/", "/", "--perms", "000", "--tmpfs", sandbox.SignIn, "--unshare-all"},
		"a command that cannot unbox": {"bwrap", "--dev-bind", "/", "/", "--tmpfs", sandbox.SignIn, "--ro-bind", "/dev/null", "/run/constellation/bwrap"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := withSignIn(t)
			write(t, filepath.Join(s.Home, "script"), work)
			out, err := run(t, s, strings.Join(append(inner, "bash", sandbox.Home+"/script"), " "))
			if err != nil || out != want {
				t.Errorf("%q, %v, want %q", out, err, want)
			}
		})
	}
}
