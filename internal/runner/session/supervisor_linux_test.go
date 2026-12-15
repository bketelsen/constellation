package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// asRunner runs the calling test again as a process of its own, with extra
// and little else in its environment and with input on its stdin.
func asRunner(t *testing.T, input string, extra ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(environment(nil), "SIDECAR_CMD="+os.Getenv("SIDECAR_CMD"), "TMPDIR="+t.TempDir())
	cmd.Env = append(cmd.Env, extra...)
	cmd.Stdin = strings.NewReader(input)
	return cmd.CombinedOutput()
}

// The agent's commands see neither the runner's environment nor the model's
// credentials: not in their own environment, and not in /proc for any process
// from the command up to the runner.
func TestCommandsSeeNoCredentials(t *testing.T) {
	if dir := os.Getenv("TEST_RUNNER_DIR"); dir != "" { // the runner
		modelKey := make([]byte, 64)
		n, err := os.Stdin.Read(modelKey)
		if err != nil {
			t.Fatal(err)
		}
		s, err := Start(t.Context(), Config{ // no Env: the default launch
			Command: closedCommand(t), Dir: dir, Stderr: t.Output(), TaskID: taskID, AgentID: "agent",
			ModelAuth: map[string]string{"anthropic": string(modelKey[:n])},
			Model: scripted(calls(bash(`env >seen; pid=$$
				while :; do
					echo "process $pid" >>seen
					tr '\0' '\n' <"/proc/$pid/environ" >>seen
					tr '\0' '\n' <"/proc/$pid/cmdline" >>seen
					[ "$pid" = `+strconv.Itoa(os.Getpid())+` ] && break
					pid=$(sed 's/.*) . \([0-9]*\) .*/\1/' "/proc/$pid/stat")
				done
				echo reached the runner >>seen`)), text("done")),
			Gate: func(context.Context, sidecar.ToolBeforeParams) (sidecar.Verdict, error) { return allow(), nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Prompt("go"); err != nil {
			t.Error(err)
		}
		if err := s.Close(); err != nil {
			t.Error(err)
		}
		return
	}

	canary := map[string]string{"the model key": rand.Text()}
	env := []string{}
	for _, name := range []string{"ANTHROPIC_API_KEY", "GITHUB_TOKEN", "HTTPS_PROXY", "NODE_EXTRA", "A_NAME_THAT_NO_LIST_KNOWS"} {
		canary[name] = rand.Text()
		env = append(env, name+"="+canary[name])
	}
	dir := checkout(t)
	if out, err := asRunner(t, canary["the model key"], append(env, "TEST_RUNNER_DIR="+dir)...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "seen"))
	if err != nil {
		t.Fatal(err)
	}
	seen := string(raw)
	for _, want := range []string{"PATH=", "PI_SESSION_ID=", "reached the runner"} {
		if !strings.Contains(seen, want) {
			t.Errorf("the command did not print %q", want)
		}
	}
	for name, value := range canary {
		if strings.Contains(seen, value) {
			t.Errorf("the command saw %s", name)
		}
	}
}

// crashSidecar runs a runner whose core limit is as high as it can be, and in
// it a session with a model key and a command that runs script in the sidecar's
// directory in /proc, with the sidecar's program as $0, and then crashes the
// sidecar. It returns the output of script and fails the test when a core dump
// is left. In the runner, it calls later with the same session and returns false.
func crashSidecar(t *testing.T, script string, later func(Config)) (string, bool) {
	t.Helper()
	if dir := os.Getenv("TEST_RUNNER_DIR"); dir != "" { // the runner
		var limit syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
			t.Fatal(err)
		}
		limit.Cur = limit.Max
		if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
			t.Fatal(err)
		}
		key, err := io.ReadAll(os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "script"), []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		command := closedCommand(t)
		cfg := Config{
			Command: command, Dir: dir, ModelAuth: map[string]string{"anthropic": string(key)},
			Model: scripted(calls(bash(`dir=$PWD pid=$PPID; cd /proc/$pid
				bash -c "$(cat "$dir/script")" `+command[0]+` $pid >>"$dir/seen" 2>"$dir/errors"
				kill -ABRT $pid; exec sleep 600`)), text("never")), // it can take the signal late
		}
		s, _ := start(t, cfg)
		if _, err := s.Prompt("go"); err == nil || !strings.Contains(err.Error(), "signal: aborted") {
			t.Errorf("Prompt: %v, want the signal", err)
		}
		later(cfg)
		return "", false
	}

	dir, key := checkout(t), rand.Text()
	if out, err := asRunner(t, key, "TEST_RUNNER_DIR="+dir); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
	seen, err := os.ReadFile(filepath.Join(dir, "seen"))
	if err != nil {
		t.Fatal(err)
	}
	cores, err := filepath.Glob(filepath.Join(dir, "core*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range cores {
		core, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("%s has %d bytes, with the model key: %t", filepath.Base(path), len(core), bytes.Contains(core, []byte(key)))
	}
	return strings.Join(strings.Fields(string(seen)), " "), true
}

// A crash of the sidecar, which holds the model keys, leaves no core dump. The
// limits are read from the running sidecar, because some hosts give core dumps
// to a program or a socket, where this test cannot see them.
func TestSidecarDumpsNoCore(t *testing.T) {
	seen, ok := crashSidecar(t, `tr '\0' ' ' <cmdline; echo; grep core limits; cat coredump_filter`, func(Config) {})
	if !ok {
		return
	}
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		t.Fatal(err)
	}
	most := min(limit.Max, 1)
	if want := fmt.Sprintf(" --model-auth-fd=3 Max core file size %d %d bytes 00000000", most, most); !strings.HasSuffix(seen, want) {
		t.Errorf("the sidecar runs with %q, want %q", seen, want)
	}
}

// A command cannot bring the memory of a sidecar with model keys into a core
// dump and cannot read it, also after it has made the sidecar's program
// readable. It can lower the core limit, which does not help it. A later
// sidecar, which would be open to all this, refuses the keys.
func TestCommandsCannotOpenSidecar(t *testing.T) {
	seen, ok := crashSidecar(t, `
		chmod 755 $0 && echo program readable
		echo 0x33 >coredump_filter && echo filter written
		for file in environ maps mem; do head -c0 $file && echo $file open; done
		ls fd/ >/dev/null && echo fd open
		prlimit --pid $1 --core=0:0 && echo limit lowered
		grep core limits; cat coredump_filter`, func(cfg Config) {
		var log bytes.Buffer
		cfg.TaskID, cfg.AgentID, cfg.Stderr = taskID, "agent", &log
		cfg.Gate = func(context.Context, sidecar.ToolBeforeParams) (sidecar.Verdict, error) { return allow(), nil }
		s, err := Start(t.Context(), cfg)
		if err == nil {
			_, err = s.Prompt("go") // the same attack
			t.Errorf("a sidecar with a readable program took the keys; then: %v", err)
		} else if !strings.Contains(log.String(), "refusing the model keys: other programs") {
			t.Errorf("Start: %v, and the sidecar said: %s", err, &log)
		}
	})
	if want := "program readable limit lowered Max core file size 0 0 bytes 00000000"; ok && seen != want {
		t.Errorf("the commands got %q, want %q", seen, want)
	}
}

// A command that waits for the supervisors of other sessions gets no model key
// from them, and those sessions work. Their keys are more than a socket holds
// at once, so this also shows that all of them arrive.
func TestCommandsCannotTakeKeysAtStart(t *testing.T) {
	if os.Getenv("TEST_ATTACK") != "" { // the command
		attackSupervisors(t)
		return
	}
	const sessions = 100
	dir := checkout(t)
	attack, _ := start(t, Config{Dir: dir, Model: scripted(
		calls(bash("TEST_ATTACK=1 "+os.Args[0]+" -test.run='^"+t.Name()+"$' 2>&1")), reflect)})
	result := make(chan string, 1)
	go func() {
		answer, err := attack.Prompt("go")
		result <- fmt.Sprint(answer, err)
	}()
	for end := time.Now().Add(time.Minute); !exists(t, filepath.Join(dir, "ready")); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the command does not start")
		}
	}

	cfg := Config{
		Command: closedCommand(t), Dir: dir, TaskID: taskID, AgentID: "agent", Model: scripted(text("done")),
		ModelAuth: map[string]string{"anthropic": "canary-" + rand.Text(), "other": strings.Repeat("x", 1<<19)},
		Gate:      func(context.Context, sidecar.ToolBeforeParams) (sidecar.Verdict, error) { return allow(), nil },
	}
	var failed atomic.Int32
	var running sync.WaitGroup
	free := make(chan struct{}, 4) // sessions at a time
	for range sessions {
		free <- struct{}{}
		running.Go(func() {
			defer func() { <-free }()
			s, err := Start(t.Context(), cfg)
			if err == nil {
				_, err = s.Prompt("go")
				err = errors.Join(err, s.Close())
			}
			if err != nil && failed.Add(1) == 1 {
				t.Errorf("the first session that failed: %v", err)
			}
		})
	}
	running.Wait()
	if err := os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	report := <-result
	_, counts, _ := strings.Cut(report, "attack: ")
	var inTime, taken, sockets int
	if _, err := fmt.Sscanf(counts, "%d in time, %d keys, %d sockets", &inTime, &taken, &sockets); err != nil {
		t.Fatalf("%v: %s", err, report)
	}
	t.Logf("%d sessions, %d failed; the command reached %d supervisors in time, got the keys of %d and inherited %d sockets",
		sessions, failed.Load(), inTime, taken, sockets)
	if taken > 0 || sockets > 0 {
		t.Error("the command got keys or sockets of other sessions")
	}
	if inTime < sessions/2 {
		t.Error("the command was too late for most supervisors, so this proves nothing")
	}
}

// attackSupervisors tries to open the model keys of each new supervisor, until
// the file stop exists. An attempt is in time when the supervisor was still
// open: the kernel then gives the file, or says that it is of a kind that it
// cannot open (ENXIO). Once the supervisor has hidden itself, it says EACCES.
func attackSupervisors(t *testing.T) {
	inTime, taken, sockets := 0, 0, openSockets(t)
	done := map[string]bool{}
	for first := true; !exists(t, "stop"); first = false {
		processes, err := filepath.Glob("/proc/[0-9]*")
		if err != nil {
			t.Fatal(err)
		}
		for _, process := range processes {
			if first { // not of a session that this can attack
				done[process] = true
			}
			if done[process] {
				continue
			}
			command, _ := os.ReadFile(process + "/cmdline")
			if !bytes.HasPrefix(command, []byte(supervisorName)) {
				continue // can become one
			}
			done[process] = true
			file, err := os.Open(fmt.Sprintf("%s/fd/%d", process, modelAuthFD))
			if err == nil || errors.Is(err, syscall.ENXIO) {
				inTime++
			}
			if err == nil {
				if keys, _ := io.ReadAll(file); bytes.Contains(keys, []byte("canary-")) {
					taken++
				}
				_ = file.Close()
			}
		}
		if first {
			if err := os.WriteFile("ready", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	fmt.Printf("attack: %d in time, %d keys, %d sockets\n", inTime, taken, sockets)
}

// openSockets counts the sockets of this process, without its standard files.
func openSockets(t *testing.T) (n int) {
	t.Helper()
	files, err := filepath.Glob("/proc/self/fd/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		target, _ := os.Readlink(file)
		if len(filepath.Base(file)) > 1 || filepath.Base(file) > "2" {
			n += strings.Count(target, "socket:")
		}
	}
	return n
}

// The sockets for the model keys stay within their session, and do not hold the
// runner up when a sidecar ends without reading its keys.
func TestModelKeySockets(t *testing.T) {
	before := openSockets(t)
	keys := bytes.Repeat([]byte("k"), 1<<20) // more than a socket holds
	launch := func(script string, out io.Writer) *supervisor {
		s, err := newSupervisor([]string{"sh", "-c", script}, time.Second, keys)
		if err != nil {
			t.Fatal(err)
		}
		s.Stdout = out
		if err := s.start(); err != nil {
			t.Fatal(err)
		}
		return s
	}
	var out bytes.Buffer
	unread := launch("exec sleep 600", nil)
	_, err := launch("ls -l /proc/$$/fd | grep -c socket:; wc -c <&3", &out).wait()
	if got := strings.Join(strings.Fields(out.String()), " "); err != nil || got != "1 1048576" {
		t.Errorf("sockets and bytes of keys in another session: %s, want 1 and all; %v", got, err)
	}
	unread.stop()
	if state, err := unread.wait(); err != nil || state != "signal: terminated" {
		t.Errorf("%s, %v", state, err)
	}
	for end := time.Now().Add(10 * time.Second); openSockets(t) != before; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the runner still writes the keys")
		}
	}
}

// SIGUSR1 would make Node open its debugger, through which a command could read
// the model keys. The sidecar never takes the signal, and the session goes on.
func TestSignalOpensNoDebugger(t *testing.T) {
	s, got := start(t, Config{
		Dir:   checkout(t),
		Env:   []string{"NODE_OPTIONS=--inspect-port=0"}, // any free port, so a debugger cannot fail to open
		Model: scripted(calls(bash(`kill -USR1 $PPID && printf "$PPID"`)), text("sent"), calls(bash("echo next")), reflect),
	})
	if answer, err := s.Prompt("go"); err != nil || answer != "sent" {
		t.Fatalf("Prompt: %q, %v", answer, err)
	}
	if state := afterSIGUSR1(t, "/proc/"+got.after[0].Output); state != "pending" {
		t.Errorf("after SIGUSR1 the sidecar %s, want the signal pending", state)
	}
	if answer, err := s.Prompt("again"); err != nil || !strings.Contains(answer, "bash ok: next") {
		t.Errorf("the next call: %q, %v", answer, err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// afterSIGUSR1 waits until it is certain what a process does with a SIGUSR1
// that it was sent. "pending" is final: the signal is there, but each thread
// blocks it and it has no handler, so nothing can act on it. To see no open
// port would prove less, because a debugger takes some time to open one.
func afterSIGUSR1(t *testing.T, proc string) string {
	t.Helper()
	has := func(path, field string) bool {
		raw, err := os.ReadFile(path)
		if err != nil {
			return false // a thread that has ended
		}
		_, rest, _ := strings.Cut(string(raw), "\n"+field+":")
		value, _, _ := strings.Cut(rest, "\n")
		set, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
		if err != nil {
			t.Fatalf("%s of %s: %v", field, path, err)
		}
		return set&(1<<(syscall.SIGUSR1-1)) != 0
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if address := listens(t, proc); address != "" {
			return "listens on " + address
		}
		threads, err := filepath.Glob(proc + "/task/*/status")
		if err != nil || len(threads) == 0 {
			t.Fatalf("no threads in %s: %v", proc, err)
		}
		blocked := !slices.ContainsFunc(threads, func(thread string) bool { return !has(thread, "SigBlk") })
		if blocked && has(proc+"/status", "ShdPnd") && !has(proc+"/status", "SigCgt") {
			return "pending"
		}
	}
	return "can act on it"
}

// listens returns the address, in hex, of a TCP port that a process has open.
func listens(t *testing.T, proc string) string {
	t.Helper()
	files, err := filepath.Glob(proc + "/fd/*")
	if err != nil || len(files) == 0 {
		t.Fatalf("no open files of %s: %v", proc, err)
	}
	sockets := map[string]bool{}
	for _, file := range files {
		if target, err := os.Readlink(file); err == nil { // otherwise closed by now
			sockets[target] = true
		}
	}
	for _, table := range []string{"tcp", "tcp6"} {
		raw, err := os.ReadFile(proc + "/net/" + table)
		if err != nil && !errors.Is(err, os.ErrNotExist) { // a host without IPv6
			t.Fatal(err)
		}
		for line := range strings.Lines(string(raw)) {
			// sl local_address rem_address st ... inode; 0A is LISTEN.
			if f := strings.Fields(line); len(f) > 9 && f[3] == "0A" && sockets["socket:["+f[9]+"]"] {
				return f[1]
			}
		}
	}
	return ""
}

// lifeline is a named pipe in a checkout that the test reads and that leave's
// processes hold open for writing.
type lifeline struct{ *os.File }

func newLifeline(t *testing.T, dir string) lifeline {
	t.Helper()
	path := filepath.Join(dir, "alive")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	pipe, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pipe.Close() })
	return lifeline{pipe}
}

// held reports whether a process holds the pipe at this moment.
func (l lifeline) held(t *testing.T) bool {
	t.Helper()
	conn, err := l.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var readErr error
	if err := conn.Read(func(fd uintptr) bool {
		_, readErr = syscall.Read(int(fd), make([]byte, 1))
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if readErr != nil && readErr != syscall.EAGAIN {
		t.Fatal(readErr)
	}
	return readErr == syscall.EAGAIN
}

// leave starts two processes that hold the lifeline, ignore SIGTERM and
// SIGHUP, and are out of reach of the sidecar: one in a session of its own, and
// its child in another one, whose own parent has ended.
const leave = `exec 3>alive 4>&1 >/dev/null 2>&1 </dev/null; trap "" TERM HUP
	setsid sh -c '(setsid sleep 600 4>&- &); exec sleep 600 4>&-' & echo left >&4`

// All that the agent started is gone when the session has ended, whatever ends it.
func TestNoProcessOutlivesSession(t *testing.T) {
	for name, c := range map[string]struct {
		next string         // the command after leave
		end  func(*Session) // runs at the gate of next
		want string         // in the error of the prompt; "" for none
	}{
		"close":           {next: "true"},
		"cancel":          {next: "exec sleep 600", end: func(s *Session) { s.stop() }, want: "stopped"},
		"lost connection": {next: "true", end: func(s *Session) { _ = s.stdin.Close() }, want: "exited"},
		"sidecar crashes": {next: "kill -SEGV $PPID; exec sleep 600", want: "signal: segmentation fault"},
		"sidecar killed":  {next: "kill -KILL $PPID", want: "signal: killed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := checkout(t)
			alive := newLifeline(t, dir)
			var s *Session
			s, _ = start(t, Config{
				Dir: dir, Model: scripted(calls(bash(leave)), calls(bash(c.next)), text("done")),
				Gate: func(_ context.Context, call sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
					if call.Args["command"] == c.next {
						if !alive.held(t) {
							t.Error("the command left no process")
						}
						if c.end != nil {
							c.end(s)
						}
					}
					return allow(), nil
				},
			})
			_, err := s.Prompt("go")
			if c.want == "" {
				if err != nil || !alive.held(t) {
					t.Errorf("Prompt: %v, or the processes are gone before Close", err)
				}
				err = s.Close()
			}
			if alive.held(t) {
				t.Error("a process is left when the session has ended")
			}
			if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrLeftover) {
				t.Errorf("the session ended with %v, want %q", err, c.want)
			}
		})
	}
}

// The cleanup of one session leaves the processes of another one alone.
func TestCleanupKeepsOtherSession(t *testing.T) {
	var sessions [2]*Session
	var alive [2]lifeline
	for i := range sessions {
		dir := checkout(t)
		alive[i] = newLifeline(t, dir)
		sessions[i], _ = start(t, Config{Dir: dir, Model: scripted(calls(bash(leave)), text("left"), calls(bash("kill -KILL $PPID")), text("never"))})
		if _, err := sessions[i].Prompt("go"); err != nil {
			t.Fatal(err)
		}
	}
	for i, s := range sessions {
		for j := range alive {
			if alive[j].held(t) != (j >= i) {
				t.Errorf("with %d sessions ended, the processes of session %d run: %t", i, j, j < i)
			}
		}
		if _, err := s.Prompt("again"); err == nil || !strings.Contains(err.Error(), "signal: killed") {
			t.Errorf("session %d: %v, want the signal", i, err)
		}
	}
	if alive[1].held(t) {
		t.Error("a process is left when both sessions have ended")
	}
}

// When the runner is killed, its sessions end with all their processes.
func TestNoProcessOutlivesRunner(t *testing.T) {
	if dir := os.Getenv("TEST_RUNNER_DIR"); dir != "" { // the runner
		s, _ := start(t, Config{Dir: dir, Model: scripted(calls(bash(leave)), text("left"))})
		if _, err := s.Prompt("go"); err != nil {
			t.Fatal(err)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	}
	dir := checkout(t)
	alive := newLifeline(t, dir)
	out, err := asRunner(t, "", "TEST_RUNNER_DIR="+dir)
	if err == nil || err.Error() != "signal: killed" {
		t.Fatalf("the runner ended with %v\n%s", err, out)
	}
	// Nobody waits for the cleanup here, so the test waits for the last process.
	if err := alive.SetReadDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(alive); err != nil {
		t.Errorf("a process is left after the runner: %v", err)
	}
}

// Without its supervisor, a session cannot know what is left, and says so.
func TestSupervisorKilled(t *testing.T) {
	s, _ := start(t, Config{Dir: checkout(t), Model: scripted(
		calls(bash(`kill -KILL $(sed 's/.*) . \([0-9]*\) .*/\1/' /proc/$PPID/stat); exec sleep 600`)), text("never"))})
	if _, err := s.Prompt("go"); !errors.Is(err, ErrLeftover) {
		t.Errorf("Prompt: %v, want ErrLeftover", err)
	}
	if err := s.Close(); !errors.Is(err, ErrLeftover) {
		t.Errorf("Close: %v, want ErrLeftover", err)
	}
}
