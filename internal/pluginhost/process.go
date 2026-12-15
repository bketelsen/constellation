package pluginhost

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"time"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/clock"
)

// environment names the variables of the Hub that a plugin gets. It is an allow
// list: the Hub's environment can hold keys, and one that nobody thought of
// stays out.
var environment = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR"}

// pluginEnvironment returns a plugin's whole environment.
func pluginEnvironment() []string {
	env := []string{} // not nil, which would mean all of them to os/exec
	for _, name := range environment {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// process is a running plugin and the process group that it leads.
type process struct {
	cmd            *exec.Cmd
	clock          clock.Clock
	stdin          *os.File
	stdout, stderr *os.File
	logged         chan struct{} // closed when its stderr ended
	exited         chan bool     // gets true when it exited, false if the Hub cannot see that
}

// start starts the plugin's program in the plugin's directory.
func start(p Package, c clock.Clock, logger *slog.Logger) (*process, error) {
	path, args, err := p.program()
	if err != nil {
		return nil, err
	}
	theirIn, ourIn, inErr := os.Pipe()
	ourOut, theirOut, outErr := os.Pipe()
	ourErr, theirErr, errErr := os.Pipe()
	err = errors.Join(inErr, outErr, errErr)
	cmd := exec.Command(path, args...)
	// Files, not readers: then Wait waits for the process alone, not for another
	// one that still has its output open.
	cmd.Dir, cmd.Env = p.Dir, pluginEnvironment()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = theirIn, theirOut, theirErr
	if err == nil {
		err = startGroup(cmd)
	}
	closeAll(theirIn, theirOut, theirErr)
	if err != nil {
		closeAll(ourIn, ourOut, ourErr)
		return nil, fmt.Errorf("cannot start its program: %w", err)
	}
	proc := &process{cmd: cmd, clock: c, stdin: ourIn, stdout: ourOut, stderr: ourErr, logged: make(chan struct{}), exited: make(chan bool, 1)}
	go func() {
		defer close(proc.logged)
		logStderr(ourErr, &budget{clock: c, logger: logger})
	}()
	go func() { proc.exited <- awaitExit(cmd.Process.Pid) == nil }()
	return proc, nil
}

func closeAll(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// waitExit waits until the plugin's process exited, or late. The end of its output
// does not count: a plugin may close that first and finish its work after.
func (p *process) waitExit(late <-chan time.Time) {
	select {
	case seen := <-p.exited:
		p.exited <- seen // for stop
		if !seen {
			<-late
		}
	case <-late:
	}
}

// endTime is how long the Hub waits for a killed plugin to be gone. Only the
// operating system can hold it up.
const endTime = 5 * time.Second

// stop kills the plugin's process group and returns how the plugin ended, such
// as "exit status 1". A process that left the group goes on.
func (p *process) stop() string {
	// The plugin is not reaped yet, so its pid and group id are still its own.
	killGroup(p.cmd)
	late := p.clock.At(p.clock.Now().Add(endTime))
	ended := make(chan string, 1)
	go func() {
		<-p.exited       // nobody else may wait for a process that is reaped
		_ = p.cmd.Wait() // the state says more
		ended <- p.cmd.ProcessState.String()
	}()
	state := "its process does not end"
	select {
	case state = <-ended:
		select {
		case <-p.logged: // the last lines say why it crashed
		case <-late:
		}
	case <-late:
	}
	closeAll(p.stdin, p.stdout, p.stderr)
	return state
}

// logStderr logs each line, cut to maxText, until the stream ends. It always
// reads on, so a plugin that writes a lot loses lines and is not held up.
func logStderr(r io.Reader, log *budget) {
	defer log.flush()
	lines := bufio.NewReaderSize(r, 4*maxText)
	for {
		line, more, err := lines.ReadLine()
		if err != nil {
			return
		}
		text := cleantext.Line(string(line), maxText)
		for more && err == nil {
			_, more, err = lines.ReadLine()
		}
		log.info("plugin stderr", "line", text)
	}
}

// What a plugin may make the Hub log from each source: its stderr, and calls
// that fail.
const (
	logLines  = 100 // in each logWindow
	logWindow = time.Minute
)

// budget is a logger that leaves lines out when there are too many. It is for
// one goroutine.
type budget struct {
	clock         clock.Clock
	logger        *slog.Logger
	window        time.Time
	written, left int
}

func (b *budget) info(text string, args ...any) {
	if now := b.clock.Now(); now.Sub(b.window) >= logWindow {
		b.flush()
		b.window = now
	}
	if b.written++; b.written > logLines {
		b.left++
		return
	}
	b.logger.Info(text, args...)
}

func (b *budget) flush() {
	if b.left > 0 {
		b.logger.Warn("log lines of the plugin left out", "lines", b.left)
	}
	b.written, b.left = 0, 0
}
