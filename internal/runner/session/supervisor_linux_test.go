package session

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/runner/sidecartest"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"golang.org/x/sys/unix"
)

// asRunner runs the calling test again as a process of its own, with extra
// and little else in its environment and with input on its stdin.
func asRunner(t *testing.T, input string, extra ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	env, _ := environment(nil, false)
	cmd.Env = append(env, "SIDECAR_CMD="+os.Getenv("SIDECAR_CMD"), "SIDECAR_KEYS_CMD="+os.Getenv("SIDECAR_KEYS_CMD"), "TMPDIR="+t.TempDir())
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
		s, err := Start(t.Context(), withKeys(t, Config{ // no Env: the default launch
			Dir: dir, Stderr: t.Output(), TaskID: taskID, AgentID: "agent",
			Model: scripted(calls(bash(`env >seen; pid=$$
				while :; do
					echo "process $pid" >>seen
					tr '\0' '\n' <"/proc/$pid/environ" >>seen
					tr '\0' '\n' <"/proc/$pid/cmdline" >>seen
					[ "$pid" = `+strconv.Itoa(os.Getpid())+` ] && break
					pid=$(sed 's/.*) . \([0-9]*\) .*/\1/' "/proc/$pid/stat")
					[ -n "$pid" ] || { echo "lost the way" >>seen; exit; }
				done
				echo reached the runner >>seen`)), text("done")), Gate: allowAll,
		}, map[string]string{"anthropic": string(modelKey[:n])}))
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

	sidecartest.SeesProcesses(t)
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
	for _, want := range []string{"PATH=", "PI_SESSION_ID="} {
		if !strings.Contains(seen, want) {
			t.Errorf("the command did not print %q", want)
		}
	}
	// Only the end says it: the words of the command itself are in its cmdline.
	if !strings.HasSuffix(seen, "\nreached the runner\n") {
		t.Error("the command did not go up to the runner")
	}
	for name, value := range canary {
		if strings.Contains(seen, value) {
			t.Errorf("the command saw %s", name)
		}
	}
}

// A command cannot bring the memory of a sidecar with model keys into a core
// dump and cannot read it, also after a chmod of the sidecar's program, which
// an installed one refuses. It cannot lower the sidecar's core limit or change
// its filter, and the crash leaves no dump. The limits are read from the
// running sidecar too: some hosts give dumps to a program or a socket, where no
// test sees them.
func TestCommandsCannotOpenSidecar(t *testing.T) {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("TEST_RUNNER_DIR"); dir != "" { // the runner
		limit.Cur = limit.Max
		if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
			t.Fatal(err)
		}
		key, err := io.ReadAll(os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		cfg := withKeys(t, Config{Dir: dir}, map[string]string{"anthropic": string(key)})
		cfg.Model = scripted(calls(bash(`exec >seen 2>errors; pid=$PPID; cd /proc/$pid
			tr '\0' ' ' <cmdline; echo; grep core limits; cat coredump_filter
			chmod 755 `+cfg.Command[0]+`
			(echo 0x33 >coredump_filter) && echo filter written
			for file in environ maps mem; do head -c0 $file && echo $file open; done
			ls fd/ >/dev/null && echo fd open
			(prlimit --pid $pid --core=0:0 2>/dev/null && echo limit lowered) || echo limit locked
			grep core limits; cat coredump_filter
			kill -ABRT $pid; exec sleep 600`)), text("never")) // it can take the signal late
		s, _ := start(t, cfg)
		if _, err := s.Prompt("go"); err == nil || !strings.Contains(err.Error(), "signal: aborted") {
			t.Errorf("Prompt: %v, want the signal", err)
		}
		return
	}

	sidecartest.SeesProcesses(t)
	dir, key := checkout(t), rand.Text()
	if out, err := asRunner(t, key, "TEST_RUNNER_DIR="+dir); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "seen"))
	if err != nil {
		t.Fatal(err)
	}
	most := min(limit.Max, 1)
	want := fmt.Sprintf(" --model-auth-fd=3 Max core file size %d %d bytes 00000000 limit locked Max core file size %d %d bytes 00000000", most, most, most, most)
	if seen := strings.Join(strings.Fields(string(raw)), " "); !strings.HasSuffix(seen, want) {
		t.Errorf("the command got %q, want %q", seen, want)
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
}

//go:noinline
func growTestStack(depth int) byte {
	var pad [1024]byte
	pad[depth&1023] = byte(depth)
	if depth == 0 {
		return pad[0]
	}
	return growTestStack(depth-1) ^ pad[0]
}

func forceStackGrowth() { _ = growTestStack(1024) }

// The kernel reads the filter descriptor and program while the syscall runs.
// Grow the stack between preparing the pointer and the syscall so a stack copy
// would move it if either lived on the stack.
func TestLockProcessLimitsSurvivesStackGrowth(t *testing.T) {
	if os.Getenv("TEST_STACK_GROWTH") != "" {
		// Seccomp is per thread; keep the install and the check on the same one.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := lockProcessLimitsAround(forceStackGrowth); err != nil {
			t.Fatal(err)
		}
		status, err := os.ReadFile("/proc/thread-self/status")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(status), "Seccomp:\t2") {
			t.Fatalf("seccomp filter not installed:\n%s", status)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), "TEST_STACK_GROWTH=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Start hands no keys over, and starts nothing, when the commands of another
// session could trace the new one or change its sidecar.
func TestStartRefusesKeys(t *testing.T) {
	if root, err := os.Stat("/"); err != nil || root.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid()) && os.Getuid() != 0 {
		t.Skip("the root directory belongs to this user, as in the sandbox of a task, so no program can get keys")
	}
	out, err := exec.Command("sh", "-c", "readlink -f $(command -v sh) $(command -v env)").Output()
	system := strings.Fields(string(out)) // two files of root
	if err != nil || len(system) != 2 {
		t.Fatalf("%q, %v", system, err)
	}
	dir := t.TempDir()
	own, link := filepath.Join(dir, "own"), filepath.Join(dir, "link")
	if err := errors.Join(os.WriteFile(own, []byte("#!/bin/sh\ntouch "+dir+"/started"), 0o555), os.Symlink(system[0], link)); err != nil {
		t.Fatal(err)
	}
	source := func(node, script string) []string { return append(append([]string{node}, nodeOptions...), script) }
	defer func(path string) { ptraceScope = path }(ptraceScope)
	for _, c := range []struct {
		scope   string // "" for no file
		command []string
		want    string // "" when the keys can go to the command
	}{
		{"1", system[:1], ""},
		{"3", source(system[0], system[1]), ""},
		{"0", system[:1], `ptrace_scope must be 1 or more, not "0"`},
		{"", system[:1], "scope: no such file"},
		{"?", system[:1], "ptrace_scope must be 1 or more"},
		{"1", []string{own}, "could change the sidecar: " + own},
		{"1", source(own, system[1]), "for development only: programs of this user could change the sidecar: " + own},
		{"1", source(system[0], own), "for development only: programs of this user could change the sidecar: " + own},
		{"1", []string{link}, "without links"},
		{"1", []string{"sh"}, "sh"},
		{"1", []string{system[0], nodeOptions[0], system[1]}, "the command must be"},
		{"1", []string{system[0], nodeOptions[0], "--import=" + own, system[1]}, "the command must be"},
	} {
		ptraceScope = filepath.Join(dir, "scope"+c.scope)
		if c.scope != "" {
			if err := os.WriteFile(ptraceScope, []byte(c.scope+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		err := checkKeyHandoff(c.command)
		if c.want != "" {
			_, err = Start(t.Context(), Config{Command: c.command, Dir: dir, ModelAuth: map[string]string{"anthropic": "key"}, Gate: allowAll})
		}
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("scope %q, %q: %v, want %q", c.scope, c.command, err, c.want)
		}
	}
	if exists(t, filepath.Join(dir, "started")) {
		t.Error("a refused sidecar was started")
	}
}

// With keys, the caller cannot add a variable that loads code into the sidecar,
// here from a file of the runner's user. The same file loads without keys.
func TestStartRefusesVariables(t *testing.T) {
	dir := t.TempDir()
	planted, loaded := filepath.Join(dir, "planted.cjs"), filepath.Join(dir, "loaded")
	if err := os.WriteFile(planted, []byte(`require("fs").writeFileSync(__dirname + "/loaded", "")`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"NODE_OPTIONS=--require=" + planted, "NODE_OPTIONS=--import=" + planted, "LD_PRELOAD=" + planted, "ANTHROPIC_BASE_URL=x", "node_options", "=", ""} {
		cfg := withKeys(t, Config{Dir: dir, Env: []string{"LANG=C", entry}, Gate: allowAll}, map[string]string{"anthropic": "key"})
		name, _, _ := strings.Cut(entry, "=")
		if _, err := Start(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("model keys: Config.Env sets %q", name)) {
			t.Errorf("%q: %v, want a refusal", entry, err)
		}
		if exists(t, loaded) {
			t.Fatalf("%q: the planted code ran", entry)
		}
	}
	s, _ := start(t, Config{Dir: dir, Env: []string{"NODE_OPTIONS=--require=" + planted}, Model: scripted(text("done"))})
	if err := s.Close(); err != nil || !exists(t, loaded) {
		t.Errorf("without keys: %v, and the planted code must run", err)
	}
}

// All code next to a script counts, also what it imports from node_modules.
func TestSourceTreeIsChecked(t *testing.T) {
	other := uint32(os.Geteuid() + 1) // for which the files here are another user's
	for name, c := range map[string]struct {
		change string
		uid    uint32
		want   string
	}{
		"closed":         {"true", other, ""},
		"own files":      {"true", other - 1, "must belong to another user"},
		"others' write":  {"chmod o+w node_modules/dep/index.js", other, "dep/index.js"},
		"group's write":  {"chmod g+w node_modules/dep", other, "node_modules/dep ("},
		"link out of it": {"ln -s /tmp node_modules/out", other, "node_modules/out must lead to"},
	} {
		root := t.TempDir()
		cmd := exec.Command("sh", "-c", "umask 022; chmod 755 .; mkdir -p src node_modules/dep; touch node_modules/dep/index.js; ln -s ../src node_modules/self; "+c.change)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if err := checkTree(root, c.uid); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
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
	// On a busy machine the command is late for many sessions, so their number depends on it.
	const enough = 50
	dir := checkout(t)
	marker := "constellation-attack-" + rand.Text()
	attack, _ := start(t, Config{Dir: dir, Env: []string{"TZ=" + marker}, Model: scripted(
		calls(bash("TEST_ATTACK=1 "+os.Args[0]+" -test.run='^"+t.Name()+"$' 2>&1")), reflect)})
	result := make(chan string, 1)
	var ended atomic.Bool
	go func() {
		answer, err := attack.Prompt("go")
		ended.Store(true)
		result <- fmt.Sprint(answer, err)
	}()
	for end := time.Now().Add(time.Minute); !exists(t, filepath.Join(dir, "ready")); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the command does not start")
		}
	}

	cfg := withKeys(t, Config{
		Dir: dir, Env: []string{"TZ=" + marker}, TaskID: taskID, AgentID: "agent", Model: scripted(text("done")), Gate: allowAll,
	}, map[string]string{"anthropic": "canary-" + rand.Text(), "other": strings.Repeat("x", 1<<19)})
	var failed atomic.Int32
	var running sync.WaitGroup
	free := make(chan struct{}, 4) // sessions at a time
	sessions := 0
	// CI runs this three times in a job of 10 minutes.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for ; ctx.Err() == nil && !ended.Load(); sessions++ {
		info, err := os.Stat(filepath.Join(dir, "in-time"))
		if err != nil {
			t.Error(err)
			break
		}
		if info.Size() >= enough {
			break
		}
		free <- struct{}{}
		running.Go(func() {
			defer func() { <-free }()
			s, err := Start(ctx, cfg)
			if err == nil {
				_, err = s.Prompt("go")
				err = errors.Join(err, s.Close())
			}
			if err != nil && ctx.Err() == nil && failed.Add(1) == 1 {
				t.Errorf("the first session that failed: %v", err)
				cancel()
			}
		})
	}
	running.Wait()
	late := errors.Is(ctx.Err(), context.DeadlineExceeded)
	if err := os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	report := <-result
	_, counts, _ := strings.Cut(report, "attack: ")
	var inTime, taken, sockets, protocol int
	if _, err := fmt.Sscanf(counts, "%d in time, %d keys, %d sockets, %d protocol", &inTime, &taken, &sockets, &protocol); err != nil {
		t.Fatalf("%v: %s", err, report)
	}
	t.Logf("%d sessions, %d failed; the command reached %d supervisors in time, got the keys of %d, inherited %d sockets and opened %d protocol files",
		sessions, failed.Load(), inTime, taken, sockets, protocol)
	if taken > 0 || sockets > 0 || protocol > 0 {
		t.Error("the command got keys, sockets or protocol files of other sessions")
	}
	if inTime < enough {
		t.Errorf("the command was in time for fewer than %d supervisors, so this proves nothing", enough)
	} else if late {
		t.Error("a session did not end")
	}
}

// attackSupervisors tries to open the model keys of each new supervisor, until
// the file stop exists. An attempt is in time when the supervisor was still
// open: the kernel then gives the file, or says that it is of a kind that it
// cannot open (ENXIO). Once the supervisor has hidden itself, it says EACCES.
// The file in-time has as many bytes as attempts were in time.
func attackSupervisors(t *testing.T) {
	progress, err := os.Create("in-time")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = progress.Close() }()
	inTime, taken, sockets, protocol := 0, 0, openSockets(t), 0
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
			environ, envErr := os.ReadFile(process + "/environ")
			if envErr != nil || !bytes.Contains(environ, []byte("TZ="+os.Getenv("TZ")+"\x00")) {
				done[process] = true
				continue // not this test's session, or already hidden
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
			for _, fd := range []int{0, 1, stopFD, reportFD} {
				if opened, err := os.Open(fmt.Sprintf("%s/fd/%d", process, fd)); err == nil {
					protocol++
					_ = opened.Close()
				}
			}
			// Only now, so that this makes none of the attempts late.
			if err := progress.Truncate(int64(inTime)); err != nil {
				t.Fatal(err)
			}
		}
		if first {
			if err := os.WriteFile("ready", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	fmt.Printf("attack: %d in time, %d keys, %d sockets, %d protocol\n", inTime, taken, sockets, protocol)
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
		s, err := newSupervisor([]string{"sh", "-c", script}, keys)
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
	if state, err := unread.wait(); err != nil || state != "signal: killed" {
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
// blocks it and it has no handler, so nothing can act on it.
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

// lifeline is a named pipe in a checkout that the test reads and that leave's
// processes hold open for writing.
type lifeline int

func newLifeline(t *testing.T, dir string) lifeline {
	t.Helper()
	path := filepath.Join(dir, "alive")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	return lifeline(fd)
}

// held reports whether a process holds the pipe at this moment.
func (l lifeline) held(t *testing.T) bool {
	t.Helper()
	_, err := syscall.Read(int(l), make([]byte, 1))
	if err != nil && err != syscall.EAGAIN {
		t.Fatal(err)
	}
	return err == syscall.EAGAIN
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

// Ending the context stops the command that a tool runs, at once: the command
// gets no SIGTERM, which would give it time to go on (ADR-0012).
func TestCancelStopsTools(t *testing.T) {
	dir := checkout(t)
	alive := newLifeline(t, dir)
	var s *Session
	s, _ = start(t, Config{
		Dir: dir, Model: scripted(calls(bash("trap 'touch asked' TERM; exec 3>alive; echo up; sleep 600 & wait")), text("never")),
		OnEvent: func(event events.Body) error {
			if event.Type == events.EventTypeToolOutput && strings.Contains(string(event.Data), "up") {
				s.stop()
			}
			return nil
		},
	})
	if _, err := s.Prompt("go"); err == nil || !strings.Contains(err.Error(), "stopped") || alive.held(t) {
		t.Errorf("Prompt: %v, want a stop, or the command still runs", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "asked")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the command got a SIGTERM before its end: %v", err)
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
	for end := time.Now().Add(time.Minute); alive.held(t); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a process is left after the runner")
		}
	}
}

// After a killed sidecar, the next sidecar in the same TMPDIR removes the
// temp directory that the dead one left, and live sidecars keep theirs.
func TestLeftoverTempDirRemovedOnNextStart(t *testing.T) {
	tmp := t.TempDir()
	crash, _ := start(t, Config{
		Dir: checkout(t), Env: []string{"TMPDIR=" + tmp},
		Model: scripted(calls(bash("kill -KILL $PPID; exec sleep 600")), text("never")),
	})
	if _, err := crash.Prompt("go"); err == nil || !strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("Prompt: %v, want the sidecar killed", err)
	}
	leftover, err := filepath.Glob(filepath.Join(tmp, "constellation-pi-*"))
	if err != nil || len(leftover) != 1 {
		t.Fatalf("leftover temp directories: %v, %v", leftover, err)
	}
	next, _ := start(t, Config{
		Dir: checkout(t), Env: []string{"TMPDIR=" + tmp},
		Model: scripted(text("done")),
	})
	if answer, err := next.Prompt("go"); err != nil || answer != "done" {
		t.Fatalf("the next session: %q, %v", answer, err)
	}
	if exists(t, leftover[0]) {
		t.Errorf("the next start left the old temp directory %s", leftover[0])
	}
}

// If the supervisor dies without its report, the runner kills what is left in
// its process group and still reports ErrLeftover.
func TestSupervisorCrashKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	alive := newLifeline(t, dir)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	s, err := newSupervisor([]string{"sh", "-c", `exec 3>alive; (exec sleep 600) & echo $!; wait`}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Dir, s.Stdout = dir, writer
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil {
		t.Fatalf("read the child pid: %v", err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	var unreaped bool
	s.beforeGroupKill = func(pid int) {
		// Says only of a process that has ended, and that nobody has reaped, that it got a signal.
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT|unix.WNOHANG, nil)
		unreaped = err == nil && info.Signo == int32(unix.SIGCHLD)
	}
	if err := syscall.Kill(s.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if state, err := s.wait(); !errors.Is(err, ErrLeftover) || state != "" {
		t.Fatalf("wait: %q, %v, want ErrLeftover", state, err)
	}
	if !unreaped {
		t.Fatal("the supervisor was reaped before its process group was signaled")
	}
	for range 1_000_000 {
		if !alive.held(t) {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("the process in the supervisor's process group survived")
}

// When the supervisor dies, a process in a session of its own can hold stdout
// open. The session still ends, reports ErrLeftover and leaves that process.
func TestSupervisorKilledHeldStdoutEnds(t *testing.T) {
	tmp := t.TempDir()
	alive := newLifeline(t, tmp)
	t.Cleanup(func() {
		raw, err := os.ReadFile(filepath.Join(tmp, "pid"))
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	s, _ := start(t, Config{
		Command: []string{os.Args[0]},
		Dir:     checkout(t),
		Env:     []string{"TMPDIR=" + tmp, "FAKE_SIDECAR=" + fakeReady + "prompt KILLSUPERVISOR"},
		Model:   scripted(),
	})
	if _, err := s.Prompt("go"); !errors.Is(err, ErrLeftover) {
		t.Errorf("Prompt: %v, want ErrLeftover", err)
	}
	if !alive.held(t) {
		t.Error("the detached process that holds stdout is gone")
	}
	if err := s.Close(); !errors.Is(err, ErrLeftover) {
		t.Errorf("Close: %v, want ErrLeftover", err)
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

// Run is for the programs that the runner starts itself: they get no variable
// of the runner that is not on the list, and leave no process. A cancel kills
// them without a SIGTERM, as it does with the sidecar.
func TestRun(t *testing.T) {
	t.Setenv("A_NAME_THAT_NO_LIST_KNOWS", "canary")
	dir := t.TempDir()
	alive := newLifeline(t, dir)
	var out bytes.Buffer
	if err := Run(t.Context(), dir, []string{"EXTRA=given"}, &out, "sh", "-c", "env; echo problem >&2; "+leave+"; exit 3"); err == nil || err.Error() != "sh: exit status 3" {
		t.Errorf("Run: %v, want the exit status", err)
	}
	if alive.held(t) {
		t.Error("a process is left")
	}
	if s := out.String(); !strings.Contains(s, "EXTRA=given") || !strings.Contains(s, "problem") || strings.Contains(s, "canary") {
		t.Errorf("output: %s", s)
	}
	if err := Run(t.Context(), dir, nil, nil, "true"); err != nil {
		t.Error(err)
	}
	if err := Run(t.Context(), dir, nil, nil, "/missing/program"); err == nil || !strings.Contains(err.Error(), "start: ") {
		t.Errorf("a program that does not exist: %v", err)
	}

	ctx, cancel := context.WithCancelCause(t.Context())
	why := errors.New("the reason")
	up := writer(func() { cancel(why) })
	if err := Run(ctx, dir, nil, up, "sh", "-c", `trap "touch asked" TERM; exec 3>alive; echo up; sleep 600 & wait`); !errors.Is(err, why) || errors.Is(err, ErrLeftover) {
		t.Errorf("cancelled: %v, want the reason", err)
	}
	if alive.held(t) {
		t.Error("a process is left after the cancel")
	}
	if _, err := os.Stat(filepath.Join(dir, "asked")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the program got a SIGTERM before its end: %v", err)
	}
}

// writer calls a function for each write.
type writer func()

func (w writer) Write(p []byte) (int, error) { w(); return len(p), nil }
