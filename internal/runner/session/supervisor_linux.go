package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Each session has a supervisor: this program, started again under another
// name, between the runner and the sidecar. It is a subreaper, so a process of
// the session whose parent ends becomes its child, also one that has left the
// sidecar's process group or session. When it has no child left, nothing of
// the session is left, and it never sees a process of another session.

const (
	supervisorName = "constellation-session-supervisor"

	// The supervisor's files after stdin, stdout and stderr.
	stopFD      = 3 // its end asks the supervisor to stop; also when the runner dies
	reportFD    = 4 // receives how the session ended, once all its processes are gone
	modelAuthFD = 5 // passed on to the sidecar, as sidecarModelAuthFD

	sidecarModelAuthFD = 3

	reportEnded    = "ended "
	reportLeftover = "leftover "

	// From linux/prctl.h.
	prSetDumpable       = 4
	prSetChildSubreaper = 36
)

var (
	ptraceScope = "/proc/sys/kernel/yama/ptrace_scope" // tests change it
	// nodeOptions close Node's debugger port and keep modules in the user's
	// home directory out. The executable has them built in, see main.ts.
	nodeOptions = []string{"--disable-sigusr1", "--no-global-search-paths"}
)

// checkKeyHandoff fails when another program of this user, such as a command of
// the agent, could take the model keys from a session that starts, or could
// have changed the code that gets them.
func checkKeyHandoff(command []string) error {
	// From 1 on, no program can copy the key socket of a new supervisor.
	raw, err := os.ReadFile(ptraceScope)
	if err != nil {
		return fmt.Errorf("programs of this user may be able to trace a new session: %w", err)
	}
	value := strings.TrimSpace(string(raw))
	if scope, err := strconv.Atoi(value); err != nil || scope < 1 {
		return fmt.Errorf("programs of this user could trace a new session: kernel.yama.ptrace_scope must be 1 or more, not %q", value)
	}
	uid := uint32(os.Geteuid())
	if len(command) == 1 {
		return checkPath(command[0], uid)
	}
	if len(command) != 4 || !slices.Equal(command[1:3], nodeOptions) {
		return fmt.Errorf("the command must be the sidecar's executable or, for development only, node %s <script>", strings.Join(nodeOptions, " "))
	}
	script, root := command[3], ""
	if err := errors.Join(checkPath(command[0], uid), checkPath(script, uid)); err != nil {
		return fmt.Errorf("the sidecar from source is for development only: %w", err)
	}
	for dir := script; dir != "/"; {
		dir = filepath.Dir(dir)
		if _, err := os.Lstat(filepath.Join(dir, "node_modules")); err == nil {
			root = dir
		}
	}
	if root == "" { // the bundle, one file
		return nil
	}
	return checkTree(root, uid)
}

// checkPath fails when the user uid could change or replace the file at path.
func checkPath(path string, uid uint32) error {
	if real, err := filepath.EvalSymlinks(path); err != nil {
		return err
	} else if real != path || !filepath.IsAbs(path) {
		return fmt.Errorf("%s must be an absolute path without links", path)
	}
	for {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if err := checkFile(path, info, uid); err != nil || path == "/" {
			return err
		}
		path = filepath.Dir(path)
	}
}

// checkTree fails when the user uid could change a file below root, where a
// script and its node_modules are, or when a link leads to another place.
func checkTree(root string, uid uint32) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.Type() == fs.ModeSymlink {
			target, err := filepath.EvalSymlinks(path)
			if err != nil || !strings.HasPrefix(target, root+"/") {
				return fmt.Errorf("the link %s must lead to a file in %s", path, root)
			}
		}
		return checkFile(path, info, uid)
	})
}

// checkFile fails for an owner too: an owner can make a file writable again.
func checkFile(path string, info fs.FileInfo, uid uint32) error {
	link := info.Mode().Type() == fs.ModeSymlink // has no mode of its own
	if info.Sys().(*syscall.Stat_t).Uid == uid || !link && info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("programs of this user could change the sidecar: %s (%v) must belong to another user, such as root, and not be writable by group or others", path, info.Mode())
	}
	return nil
}

// supervisor is the runner's side of a supervisor.
type supervisor struct {
	*exec.Cmd
	stopping, report *os.File
	theirs           []*os.File // the supervisor's ends
	// beforeGroupKill runs before the process group of a supervisor that died
	// without a report is signaled; tests use it to check that the supervisor is
	// still unreaped then.
	beforeGroupKill func(pid int)
}

// HideProcess closes this process's files in /proc, such as the environment it
// started with, and its memory to the other programs of its user: a command of
// the agent is one of them. Each session does this too. A program that gets a
// credential in its environment calls it first of all.
func HideProcess() error {
	if err := prctl(prSetDumpable, 0); err != nil {
		return fmt.Errorf("hide this process from the agent's commands: %w", err)
	}
	return nil
}

// newSupervisor prepares a supervisor for the sidecar command. The caller sets
// the directory, the environment and the standard files. modelAuth is empty when
// there are no keys.
func newSupervisor(command []string, modelAuth []byte) (*supervisor, error) {
	if err := HideProcess(); err != nil {
		return nil, err
	}
	stopTheirs, stopOurs, stopErr := socketPair()
	reportTheirs, reportOurs, reportErr := socketPair()
	authTheirs, authOurs, authErr := socketPair()
	if err := errors.Join(stopErr, reportErr, authErr); err != nil {
		for _, file := range []*os.File{stopTheirs, stopOurs, reportTheirs, reportOurs, authTheirs, authOurs} {
			if file != nil {
				_ = file.Close()
			}
		}
		return nil, err
	}
	go func() {
		_, _ = authOurs.Write(modelAuth) // fails when the sidecar is gone
		_ = authOurs.Close()
	}()
	s := &supervisor{Cmd: exec.Command("/proc/self/exe"), stopping: stopOurs, report: reportOurs}
	s.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	s.Args = append([]string{supervisorName}, command...)
	if len(modelAuth) > 0 {
		s.Args = append(s.Args, fmt.Sprintf("--model-auth-fd=%d", sidecarModelAuthFD))
	}
	s.theirs = []*os.File{stopTheirs, reportTheirs, authTheirs}
	s.ExtraFiles = s.theirs
	return s, nil
}

// socketPair is like os.Pipe, for the supervisor's protocol files. The
// supervisor is open to its user's other programs until it has hidden itself.
// They could open a pipe of it through /proc/<pid>/fd and read or send its
// messages, but Linux opens no socket there.
func socketPair() (theirs, ours *os.File, err error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, os.NewSyscallError("socketpair", err)
	}
	return os.NewFile(uintptr(fds[0]), "model auth"), os.NewFile(uintptr(fds[1]), "model auth"), nil
}

// connect gives the supervisor a stdin and stdout of its own, as socket pairs:
// another program of this user can open a pipe through /proc until the
// supervisor has hidden itself, but Linux opens no socket there.
func (s *supervisor) connect() (stdin, stdout *os.File, err error) {
	childIn, parentOut, inErr := socketPair()
	childOut, parentIn, outErr := socketPair()
	if err := errors.Join(inErr, outErr); err != nil {
		for _, file := range []*os.File{childIn, parentOut, childOut, parentIn} {
			if file != nil {
				_ = file.Close()
			}
		}
		return nil, nil, err
	}
	s.Stdin, s.Stdout = childIn, childOut
	s.theirs = append(s.theirs, childIn, childOut)
	return parentOut, parentIn, nil
}

// start starts the supervisor, which starts the sidecar.
func (s *supervisor) start() error {
	err := s.Start()
	for _, file := range s.theirs {
		_ = file.Close()
	}
	if err != nil {
		s.stop()
		_ = s.report.Close()
	}
	return err
}

// stop kills all processes of the session. They get no SIGTERM first: the task
// may be about to run on another runner, and then each moment more is one in
// which a command could still push (ADR-0012).
func (s *supervisor) stop() { _ = s.stopping.Close() }

// wait returns how the sidecar ended, such as "exit status 0", when all
// processes of the session are gone. Otherwise the error is an ErrLeftover.
func (s *supervisor) wait() (string, error) {
	pid := s.Process.Pid
	var info unix.Siginfo
	var waitIDErr error
	for {
		waitIDErr = unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if waitIDErr != unix.EINTR {
			break
		}
	}
	report, _ := io.ReadAll(s.report)
	_ = s.report.Close()
	if state, ok := strings.CutPrefix(string(report), reportEnded); ok {
		_ = s.Wait()
		return state, nil
	}
	if reason, ok := strings.CutPrefix(string(report), reportLeftover); ok {
		_ = s.Wait()
		return "", fmt.Errorf("%w: %s", ErrLeftover, reason)
	}
	// The supervisor died without a report. Waitid with WNOWAIT kept it
	// unreaped, so its pid and process group id cannot belong to another process
	// yet. Kill the group it led before reaping it; then reap it.
	var killErr error
	if waitIDErr == nil {
		if s.beforeGroupKill != nil {
			s.beforeGroupKill(pid)
		}
		killErr = syscall.Kill(-pid, syscall.SIGKILL)
	}
	waitErr := s.Wait()
	if waitIDErr != nil {
		return "", fmt.Errorf("%w: wait for the supervisor: %v", ErrLeftover, errors.Join(waitIDErr, waitErr))
	}
	return "", fmt.Errorf("%w: the supervisor died: %v", ErrLeftover, errors.Join(waitErr, killErr))
}

// The supervisor's side runs from init, so that each program that can start a
// session can also be its supervisor.
func init() {
	if len(os.Args) > 1 && os.Args[0] == supervisorName {
		report := os.NewFile(reportFD, "report")
		_, _ = report.WriteString(supervise(os.Args[1:]))
		os.Exit(0)
	}
}

// supervise runs the sidecar command and returns the report.
func supervise(command []string) string {
	for _, fd := range []int{stopFD, reportFD, modelAuthFD} {
		syscall.CloseOnExec(fd)
	}
	if err := prctl(prSetChildSubreaper, 1); err != nil {
		return reportEnded + notStarted + "become a subreaper: " + err.Error()
	}
	// Before the next step, which gives this process's files in /proc to root.
	if err := forbidCoreDumps(); err != nil {
		return reportEnded + notStarted + "forbid core dumps: " + err.Error()
	}
	// The agent's commands must not write the report, through /proc.
	if err := prctl(prSetDumpable, 0); err != nil {
		return reportEnded + notStarted + "hide the supervisor: " + err.Error()
	}
	// No command may lower the sidecar's core limit either.
	if err := lockProcessLimits(); err != nil {
		return reportEnded + notStarted + "lock process limits: " + err.Error()
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)

	modelAuth := os.NewFile(modelAuthFD, "model auth")
	sidecar := exec.Command(command[0], command[1:]...)
	sidecar.Stdin, sidecar.Stdout, sidecar.Stderr = os.Stdin, os.Stdout, os.Stderr
	sidecar.ExtraFiles = []*os.File{modelAuth}
	// If this process is killed, the sidecar still stops, with the commands that
	// its tools run. The signal comes when the thread that starts the sidecar
	// ends: init runs on the main thread, which lasts as long as the process.
	sidecar.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	if err := sidecar.Start(); err != nil {
		return reportEnded + notStarted + err.Error()
	}
	// The runner must see when the sidecar closes its end.
	for _, file := range []*os.File{os.Stdin, os.Stdout, modelAuth} {
		_ = file.Close()
	}

	stop := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.NewFile(stopFD, "stop"))
		close(stop)
	}()
	go func() {
		select {
		case <-stop:
		case <-signals:
		}
		_ = sidecar.Process.Kill() // the rest follows once it is gone
	}()

	var status syscall.WaitStatus
	for {
		// Any child: processes that the session left behind end here too.
		pid, err := syscall.Wait4(-1, &status, 0, nil)
		if pid == sidecar.Process.Pid {
			break
		}
		if err != nil && err != syscall.EINTR {
			return reportLeftover + "wait for the sidecar: " + err.Error()
		}
	}
	if err := killChildren(); err != nil {
		return reportLeftover + err.Error()
	}
	return reportEnded + describe(status)
}

// forbidCoreDumps keeps the memory of this process, and of all that it starts,
// out of core dumps: the sidecar has the model keys in its memory. The sidecar
// takes the keys only when no command can change this filter, see auth.ts.
func forbidCoreDumps() error {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		return err
	}
	// A limit of 1 stops a dump to a file, which needs a page, and one to a
	// program, which a limit of 0 does not stop. It is also the hard limit, so
	// no command can raise it. A hard limit of 0 cannot become 1.
	limit.Max = min(limit.Max, 1)
	limit.Cur = limit.Max
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		return err
	}
	// For a dump that ignores the limit, such as one to a socket: no memory.
	return os.WriteFile("/proc/self/coredump_filter", []byte("0"), 0)
}

func describe(status syscall.WaitStatus) string {
	if status.Signaled() {
		return "signal: " + status.Signal().String()
	}
	return "exit status " + strconv.Itoa(status.ExitStatus())
}

// killChildren kills this process's children until it has none. The children
// of a killed process become children of this one, so the last round has seen
// every descendant. It fails when only processes are left that it may not kill.
func killChildren() error {
	for {
		pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil)
		if err == syscall.ECHILD {
			return nil
		}
		if pid > 0 || err == syscall.EINTR {
			continue
		}
		pids, err := children()
		if err != nil {
			return err
		}
		// A child keeps its pid until Wait4 has returned it, so the pid cannot
		// belong to another process by now.
		killed, refused := false, errors.New("a process that /proc does not show")
		for _, pid := range pids {
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				refused = fmt.Errorf("kill process %d: %w", pid, err)
			} else {
				killed = true
			}
		}
		if !killed {
			return refused
		}
		_, _ = syscall.Wait4(-1, nil, 0, nil)
	}
}

// children returns the pids of this process's children.
func children() ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	self := []byte(strconv.Itoa(os.Getpid()))
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue // it has ended
		}
		// pid (name) state ppid ...; the name can hold any character.
		fields := bytes.Fields(stat[bytes.LastIndexByte(stat, ')')+1:])
		if len(fields) > 1 && bytes.Equal(fields[1], self) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func prctl(option, value uintptr) error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, option, value, 0); errno != 0 {
		return errno
	}
	return nil
}
