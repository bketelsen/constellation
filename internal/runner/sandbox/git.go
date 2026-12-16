package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
)

// An agent program runs git itself, outside the sandbox that it has for the commands of its
// agent, and git runs what the settings of a repository say. The agent writes those, under any
// name and in any repository. So in a sandbox with a sign-in this program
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
	var err error
	if signInClosed() {
		err = syscall.Exec(realGit, append([]string{realGit}, args...), os.Environ())
	} else {
		var code int
		if code, err = boxedGit(args); err == nil {
			os.Exit(code)
		}
	}
	fmt.Fprintln(os.Stderr, "git without the sign-in:", err)
	os.Exit(128) // as git does for an error of its own
}

// boxedGit runs the real git where the sign-in is not, and returns its exit status. No process
// of the agent program is in there either, whose memory and files git could reach, and what git
// leaves behind ends with it.
func boxedGit(args []string) (int, error) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	// A file that the agent program has open is not for git.
	files, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0, err
	}
	for _, file := range files {
		if fd, err := strconv.Atoi(file.Name()); err == nil && fd > 2 {
			syscall.CloseOnExec(fd)
		}
	}
	info, theirs, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(realBwrap, append([]string{"--dev-bind", "/", "/", "--tmpfs", SignIn, "--unshare-all", "--proc", "/proc", "--die-with-parent", "--info-fd", "3", "--", realGit}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = os.Stdin, os.Stdout, os.Stderr, []*os.File{theirs}
	// In a group of its own, a signal for the whole group comes here first, and so to git before
	// the sandbox around it is gone.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	_ = theirs.Close()
	var sent atomic.Int32
	go func() {
		var box struct {
			Pid int `json:"child-pid"`
		}
		_ = json.NewDecoder(info).Decode(&box)
		for got := range signals {
			// Git takes its locks away when it gets a signal. When it does not run yet, nothing
			// is lost with the sandbox.
			sent.Store(int32(got.(syscall.Signal)))
			if tellChildren(box.Pid, got.(syscall.Signal)) {
				continue
			}
			// The end of its first process takes everything in the sandbox with it, before bwrap
			// returns. After the end of bwrap itself, git could go on for a moment.
			if box.Pid == 0 || syscall.Kill(box.Pid, syscall.SIGKILL) != nil {
				_ = cmd.Process.Kill()
			}
		}
	}()
	err = cmd.Wait()
	if _, ended := errors.AsType[*exec.ExitError](err); err != nil && !ended {
		return 0, err
	}
	code := cmd.ProcessState.ExitCode()
	if got := syscall.Signal(sent.Load()); got != 0 && (code == -1 || code > 128) {
		// It ended by a signal, and so does this process.
		signal.Reset(got)
		_ = syscall.Kill(os.Getpid(), got)
		code = 128 + int(got)
	}
	return code, nil
}

// tellChildren sends a signal to the children of a process, and says whether it has some.
func tellChildren(pid int, got syscall.Signal) bool {
	list, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%[1]d/children", pid))
	told := false
	for _, field := range strings.Fields(string(list)) {
		if child, err := strconv.Atoi(field); err == nil {
			told = syscall.Kill(child, got) == nil || told
		}
	}
	return err == nil && told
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
