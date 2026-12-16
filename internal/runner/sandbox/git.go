package sandbox

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// An agent program runs git itself, outside the sandbox that it has for the commands of its
// agent, and git runs what the settings of a checkout or of the home say. The agent writes
// those, under any name and in any repository. So in a sandbox with a sign-in this program
// is git: it runs the real one where the sign-in is not (ADR-0029).
const (
	systemGit = "/usr/bin/git"
	gitDir    = "/run/constellation/bin" // the first in PATH, before what the agent can write to
	realGit   = "/run/constellation/git"
	realBwrap = "/run/constellation/bwrap"
)

// gitMounts puts this program in the place of git.
func gitMounts(bwrap string) ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return []string{"--ro-bind", systemGit, realGit, "--ro-bind", bwrap, realBwrap, "--ro-bind", self, systemGit, "--ro-bind", self, gitDir + "/git"}, nil
}

func init() {
	// git is also started by names such as git-upload-pack.
	name := filepath.Base(os.Args[0])
	sub, isSub := strings.CutPrefix(name, "git-")
	if name != "git" && !isSub {
		return
	}
	args := os.Args[1:]
	if isSub {
		args = append([]string{sub}, args...)
	}
	fmt.Fprintln(os.Stderr, "git without the sign-in:", becomeGit(args))
	os.Exit(128) // as git does for an error of its own
}

// becomeGit replaces this process with the real git.
func becomeGit(args []string) error {
	command := []string{realGit}
	if !signInClosed() {
		// No process of the agent program is in it either, whose memory and files git could reach.
		command = []string{realBwrap, "--dev-bind", "/", "/", "--tmpfs", SignIn, "--unshare-all", "--proc", "/proc", "--die-with-parent", "--", realGit}
	}
	return syscall.Exec(command[0], append(command, args...), os.Environ())
}

// signInClosed says that there is nothing to keep from git, as in the sandbox of the agent
// program, where another one often cannot start.
func signInClosed() bool {
	dir, err := os.Open(SignIn)
	if err != nil {
		return errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist)
	}
	defer dir.Close() //nolint:errcheck // it was only read
	_, err = dir.Readdirnames(1)
	return errors.Is(err, io.EOF)
}
