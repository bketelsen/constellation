// Package vendors runs the agent programs of the vendors, Claude Code and Codex, as they
// are, in the sandbox of a task (ADR-0019). It turns what they print into the events of a
// task. The program's own sandbox is on inside ours: it keeps the commands of the agent
// away from the program's sign-in.
package vendors

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// Runtime is a vendor's program on this machine, with a sign-in of its own.
type Runtime struct {
	Kind sidecar.ModelKind // claude or codex
	// Program is the absolute path of the program.
	Program string
	// SignIn is the folder that the program keeps its sign-in in. Every task of the
	// program uses the same one, because a refresh of the sign-in ends the older one.
	SignIn string
}

// Files in sandbox.Config.
const (
	settingsFile = "settings.json"
	commandsFile = "commands.env"
	schemaFile   = "answer.schema.json"
	toolsFile    = "tools.json"
)

// vendor is what differs between the programs.
type vendor struct {
	signIn string // the file with the sign-in
	home   string // the variable that names the folder of it
	env    []string
	// perModel is the environment that depends on the model. A program must not choose
	// another for the agents that it starts, which would be a vendor's default.
	perModel func(model string) []string
	// minVersion is the oldest version that keeps what we ask of the program, "" for any.
	minVersion string
	hosts      []string // that the program itself needs
	// settings is the settings file, for a program that takes one.
	settings func(hosts []string) ([]byte, error)
	// commandsEnv is the variable that names a file with shell code, for a program that reads it
	// and puts it before each command of the agent. That is how it takes sandbox.CommandEnv.
	commandsEnv string
	// command runs one prompt, which comes from the standard input. schema is the JSON
	// Schema of the answer, "" for a text.
	command func(program, model, schema string) []string
	// chat is like command, for a question to a program that has no tools but ours, with rules of its own.
	// tools says whether it has those. It is nil for a program that cannot do that.
	chat func(program, model, system string, tools bool) []string
	// server is the file that tells the program of our tools, and toolName the name that it gives to one.
	server   func(command []string) ([]byte, error)
	toolName func(name string) string
	// clutter are names that its sandbox adds to the checkout while a command runs. Git must
	// not see them there: it cannot add them, and no check would find a clean checkout.
	clutter []string
	// tools are programs of the system that its sandbox needs.
	tools []string
	// probe runs a command in the sandbox of the program, when it can do that without a
	// model.
	probe func(program string, command ...string) []string
	// read takes one line that the program prints.
	read func(t *turn, line []byte)
}

func (r Runtime) vendor() (vendor, error) {
	switch r.Kind {
	case sidecar.ModelKindClaude:
		return claude, nil
	case sidecar.ModelKindCodex:
		return codex, nil
	}
	return vendor{}, fmt.Errorf("%s is no program of a vendor", r.Kind)
}

// Hosts are the hosts that the program itself needs.
func (r Runtime) Hosts() []string {
	v, _ := r.vendor()
	return v.hosts
}

// Hidden are the names in the checkout that git does not show after a task, unless a commit
// has them.
func (r Runtime) Hidden() []string {
	v, _ := r.vendor()
	return v.clutter
}

// Task is one prompt for a program.
type Task struct {
	// Box is the sandbox, with its network. Run adds the program's sign-in and settings.
	Box sandbox.Sandbox
	// Dir is the task's own directory on this machine.
	Dir string
	// Hosts are those that the agent's commands may reach.
	Hosts              []string
	ID, AgentID, Model string
	Prompt             string
	Schema             string // JSON Schema of the answer, "" for a text
	Emit               func(events.Body) error
	Stderr             io.Writer
	Clock              clock.Clock

	// bare stops a program that has another tool than those in has, by the names of the program, and say gets
	// the whole text so far. See Answer.
	bare bool
	has  []string
	say  func(text string)
}

// Question is one prompt for a program that knows only what the prompt says, and what our tools return.
type Question struct {
	Box    sandbox.Sandbox // as in Task, with an empty Work
	Dir    string          // as in Task
	Model  string
	System string // the rules, instead of those of the program
	Prompt string
	Tools  []string          // the names of all tools that it finds at Box.Tools
	Say    func(text string) // gets the whole answer so far, each time that there is more
	Clock  clock.Clock
}

// LimitError says that the plan or the key of a program has reached its limit.
type LimitError struct {
	// Until is when that ends, or a guess when the program does not say it.
	Until time.Time
	Text  string
}

func (e *LimitError) Error() string { return "the plan has reached its limit: " + e.Text }

// unknownLimit is for a limit whose end the program does not say.
const unknownLimit = 30 * time.Minute

// Run runs a prompt and returns the agent's answer. All that the program started is gone
// when Run returns, unless the error is a session.ErrLeftover.
func (r Runtime) Run(ctx context.Context, task Task) (string, error) {
	v, err := r.vendor()
	if err != nil {
		return "", err
	}
	if len(v.clutter) > 0 {
		if err := exclude(task.Box.Work, v.clutter); err != nil {
			return "", err
		}
	}
	answer, _, err := r.run(ctx, v, task, v.command(r.Program, task.Model, task.Schema))
	return answer, err
}

// Answer asks a question. It returns an error when the program does not say that it has exactly the tools of
// the question, and what it has used also with an error.
func (r Runtime) Answer(ctx context.Context, q Question) (string, events.Usage, error) {
	v, err := r.vendor()
	if err == nil && v.chat == nil {
		err = fmt.Errorf("%s cannot run without its tools", r.Kind)
	}
	if err != nil {
		return "", events.Usage{}, err
	}
	var has []string
	for _, name := range q.Tools {
		has = append(has, v.toolName(name))
	}
	// There is no record of it: the Hub keeps the answer. What the program writes beside it is in an
	// error, and in no log, because it can have words of the answer.
	task := Task{Box: q.Box, Dir: q.Dir, Model: q.Model, Prompt: q.Prompt, Emit: func(events.Body) error { return nil }, Stderr: io.Discard, Clock: q.Clock, bare: true, has: has, say: q.Say}
	return r.run(ctx, v, task, v.chat(r.Program, q.Model, q.System, len(has) > 0))
}

func (r Runtime) run(ctx context.Context, v vendor, task Task, program []string) (answer string, spent events.Usage, err error) {
	config := filepath.Join(task.Dir, "config")
	if err := os.Mkdir(config, 0o700); err != nil {
		return "", spent, err
	}
	if v.settings != nil {
		raw, err := v.settings(task.Hosts)
		if err != nil {
			return "", spent, err
		}
		if err := os.WriteFile(filepath.Join(config, settingsFile), raw, 0o600); err != nil {
			return "", spent, err
		}
	}
	if v.commandsEnv != "" {
		text := "export '" + strings.Join(sandbox.CommandEnv, "' '") + "'\n"
		if err := os.WriteFile(filepath.Join(config, commandsFile), []byte(text), 0o600); err != nil {
			return "", spent, err
		}
	}
	if len(task.has) > 0 {
		raw, err := v.server(sandbox.ToolsCommand)
		if err != nil {
			return "", spent, err
		}
		if err := os.WriteFile(filepath.Join(config, toolsFile), raw, 0o600); err != nil {
			return "", spent, err
		}
	}
	if task.Schema != "" {
		if err := os.WriteFile(filepath.Join(config, schemaFile), []byte(task.Schema), 0o600); err != nil {
			return "", spent, err
		}
	}
	box := task.Box
	box.Config, box.SignIn = config, r.SignIn
	box.Env = append(box.Env[:len(box.Env):len(box.Env)], v.environment()...)
	if v.perModel != nil {
		box.Env = append(box.Env, v.perModel(task.Model)...)
	}
	command, err := box.Command(program...)
	if err != nil {
		return "", spent, err
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	t := newTurn(task, cancel)
	t.start()
	out := &lines{each: func(line []byte) { v.read(t, line) }, fail: cancel}
	var last tail
	err = session.Exec(ctx, session.Program{Command: command, Dir: task.Dir, Stdin: strings.NewReader(task.Prompt), Stdout: out, Stderr: io.MultiWriter(task.Stderr, &last)})
	out.end()
	t.finish(ctx.Err() != nil)
	switch {
	case errors.Is(err, session.ErrLeftover):
		return "", t.spent, err
	case t.refused != nil:
		return "", t.spent, t.refused
	case ctx.Err() != nil:
		// The program can have ended by itself in the same moment, without an error.
		return "", t.spent, cmp.Or(err, context.Cause(ctx))
	case t.limit != nil:
		return "", t.spent, t.limit
	case t.failure != "":
		return "", t.spent, fmt.Errorf("%s failed: %s", r.Kind, t.failure)
	case err != nil:
		return "", t.spent, fmt.Errorf("%s failed: %w\n%s", r.Kind, err, last.text())
	case !t.complete:
		return "", t.spent, fmt.Errorf("%s ended without an answer\n%s", r.Kind, last.text())
	}
	return t.answer, t.spent, nil
}

// exclude hides names at the top of a checkout from git, for this checkout alone. A file
// that the repository has stays as it is. The agent has not seen the checkout yet.
func exclude(checkout string, names []string) error {
	info := filepath.Join(checkout, ".git", "info")
	if err := os.MkdirAll(info, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(info, "exclude"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	// Not a directory with the same name: that is never from the sandbox.
	for _, name := range names {
		if _, err = fmt.Fprintf(file, "\n/%s\n!/%[1]s/\n", name); err != nil {
			break
		}
	}
	return errors.Join(err, file.Close())
}

func (v vendor) environment() []string {
	env := append([]string{v.home + "=" + sandbox.SignIn}, v.env...)
	if v.commandsEnv != "" {
		env = append(env, v.commandsEnv+"="+sandbox.Config+"/"+commandsFile)
	}
	return env
}

var versionNumber = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+`)

// atLeast says whether the version number a is the version number b or a later one.
func atLeast(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(as), len(bs)) {
		x, _ := strconv.Atoi(as[i])
		y, _ := strconv.Atoi(bs[i])
		if x != y {
			return x > y
		}
	}
	return len(as) >= len(bs)
}

// Check says why the program cannot run here, or returns its version. programs are the
// files that a sandbox has beside the system.
func (r Runtime) Check(ctx context.Context, programs []string) (version string, err error) {
	v, err := r.vendor()
	if err != nil {
		return "", err
	}
	info, err := os.Stat(filepath.Join(r.SignIn, v.signIn))
	if err != nil {
		return "", fmt.Errorf("%s has no sign-in here: %w", r.Kind, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s can be read by other users (%v)", filepath.Join(r.SignIn, v.signIn), info.Mode())
	}
	box := sandbox.Sandbox{Programs: programs, SignIn: r.SignIn, Env: v.environment()}
	for _, tool := range v.tools {
		if _, err := sandbox.Try(ctx, box, "sh", "-c", `command -v "$1"`, "sh", tool); err != nil {
			return "", fmt.Errorf("%s needs the program %s on this machine", r.Kind, tool)
		}
	}
	out, err := sandbox.Try(ctx, box, r.Program, "--version")
	if version = versionNumber.FindString(out); err != nil || version == "" {
		return "", fmt.Errorf("%s --version: %w: %s", r.Program, errors.Join(err, errors.New("no version")), out)
	}
	if v.minVersion != "" && !atLeast(version, v.minVersion) {
		return "", fmt.Errorf("%s %s is too old: it needs %s or later", r.Kind, version, v.minVersion)
	}
	const script = `if head -c 1 "$1" > /dev/null 2>&1; then echo open; else echo closed; fi`
	file := sandbox.SignIn + "/" + v.signIn
	// What git starts for the program, which is outside of the program's own sandbox.
	if out, err = sandbox.Try(ctx, box, "git", "-c", "alias.look=!sh -c '"+script+"' sh", "look", file); !closed(out, err) {
		return "", fmt.Errorf("the sandbox does not keep what git runs from the sign-in of %s: %w: %s", r.Kind, errors.Join(err, errors.New("no proof")), out)
	}
	if v.probe == nil {
		return version, nil
	}
	// A program that ignored its settings, as after an update, would run without its
	// sandbox and say nothing.
	if out, err = sandbox.Try(ctx, box, v.probe(r.Program, "sh", "-c", script, "sh", file)...); !closed(out, err) {
		return "", fmt.Errorf("the sandbox of %s %s does not keep commands from its sign-in: %w: %s", r.Kind, version, errors.Join(err, errors.New("no proof")), out)
	}
	return version, nil
}

// closed says that a command has said that it cannot read the sign-in, as its last word.
func closed(out string, err error) bool {
	said := strings.Fields(out)
	return err == nil && len(said) > 0 && said[len(said)-1] == "closed"
}

// maxLine is more than a program prints for one event.
const maxLine = 16 << 20

// lines hands on each line that is written to it.
type lines struct {
	each func([]byte)
	fail func(error)
	rest []byte
}

func (l *lines) Write(p []byte) (int, error) {
	l.rest = append(l.rest, p...)
	for {
		line, rest, ok := bytes.Cut(l.rest, []byte("\n"))
		if !ok {
			break
		}
		l.each(line)
		l.rest = rest
	}
	if len(l.rest) > maxLine {
		err := errors.New("the program prints a line that is too long")
		l.fail(err)
		return 0, err
	}
	return len(p), nil
}

// end hands on a last line without a line end.
func (l *lines) end() {
	if len(l.rest) > 0 {
		l.each(l.rest)
		l.rest = nil
	}
}

// tail keeps the end of what is written to it.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	const most = 2000
	*t = append(*t, p...)
	*t = (*t)[max(0, len(*t)-most):]
	return len(p), nil
}

func (t *tail) text() string { return strings.ToValidUTF8(strings.TrimSpace(string(*t)), "?") }
