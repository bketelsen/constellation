// Command runner leases tasks from the Hub and runs the agent loop next to the
// code, through the pi sidecar.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/huburl"
	"github.com/bketelsen/constellation/internal/runner/executor"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/internal/runner/vendors"
	"github.com/bketelsen/constellation/internal/systemd"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// version is set by the build of a release (scripts/release.sh).
var version = "0.0.0-dev"

const (
	tokenVariable = "CONSTELLATION_RUNNER_TOKEN"

	usage = `usage:
  runner -hub URL -work DIR [-slots N] [-labels A,B] [-task-time TIME]
         [-sandbox [-hosts A,B] [-programs DIR,DIR] [-signin DIR [-claude FILE [-chief]] [-codex FILE]]]
         SIDECAR [ARG...]

SIDECAR is the command that starts the pi sidecar. The runner's token, from
hubd token runner, comes in the environment variable ` + tokenVariable + `.
Without -sandbox, commands of the agent run as the runner's user, so the token
must not be in a file or in another process that this user can read.

The directory of -signin has one for each program: claude and codex, where the
program keeps its sign-in, and pi, with API keys in auth.json.`
)

func main() {
	token, err := takeToken()
	if err == nil {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err = run(ctx, token, os.Args[1:], os.Stderr)
		stop()
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "runner:", err)
		os.Exit(1)
	}
}

// takeToken moves the runner's token out of reach of the other programs of this
// user. It comes before anything else, because a session that an earlier runner
// could not end may still be there.
func takeToken() (string, error) {
	if err := session.HideProcess(); err != nil {
		return "", err
	}
	token := os.Getenv(tokenVariable)
	return token, os.Unsetenv(tokenVariable)
}

func run(ctx context.Context, token string, args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("runner", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, usage)
		flags.PrintDefaults()
	}
	hub := flags.String("hub", "", "`URL` of the Hub; https, or http to loopback")
	work := flags.String("work", "", "`directory` for the checkouts, of this runner alone")
	slots := flags.Int("slots", 1, "most tasks at once; the Hub may use fewer")
	labels := flags.String("labels", "", "comma-separated labels, next to those from facts such as os:linux")
	taskTime := flags.Duration("task-time", 2*time.Hour, "most `time` for one task, from its checkout to its result")
	boxed := flags.Bool("sandbox", false, "put each task into a sandbox, with bubblewrap; steps of deliveries need it")
	hosts := flags.String("hosts", "", "with -sandbox, comma-separated `names` of hosts that every task can reach with https, such as example.com or *.example.com")
	programs := flags.String("programs", "", "with -sandbox, comma-separated `paths` that a task can read, next to /usr and the files that SIDECAR names")
	signIn := flags.String("signin", "", "with -sandbox, `directory` with the sign-ins of the agent programs, see above")
	claude := flags.String("claude", "", "with -signin, `file` that starts Claude Code")
	codex := flags.String("codex", "", "with -signin, `file` that starts Codex")
	chief := flags.Bool("chief", false, "with -claude, also answer the owner's questions in the web app, beside the slots; the Hub must have this runner registered for it")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *hub == "" || *work == "" || flags.NArg() == 0 {
		return fmt.Errorf("-hub, -work and the sidecar's command are required\n%s", usage)
	}
	runnerID, ok := huburl.TokenID(token, "runner")
	if !ok {
		return errors.New(tokenVariable + " must have a runner's token, from hubd token runner")
	}

	logger := slog.New(slog.NewTextHandler(stderr, nil))
	access, err := hubclient.GitAccess(*hub, token, nil, clock.Real{})
	if err != nil {
		return err
	}
	cfg := executor.Config{Dir: *work, Sidecar: flags.Args(), Stderr: stderr, Logger: logger, Clock: clock.Real{}, TaskTime: *taskTime, Access: access}
	if *taskTime <= 0 {
		return errors.New("-task-time must be more than 0")
	}
	facts := machine()
	if *boxed {
		if cfg.Sandbox, err = boxes(ctx, cfg.Sidecar, names(*programs), names(*hosts)); err != nil {
			return err
		}
		own, err := agents(ctx, cfg.Sandbox, *signIn, map[sidecar.ModelKind]string{sidecar.ModelKindClaude: *claude, sidecar.ModelKindCodex: *codex}, facts.Tools)
		if err != nil {
			return err
		}
		*labels = strings.Join(append(own, *labels, sandbox.Label, sandbox.LabelRefine, sandbox.LabelLook), ",")
	} else if *hosts != "" || *programs != "" || *signIn != "" {
		return errors.New("-hosts, -programs and -signin need -sandbox")
	}
	if *signIn == "" && (*claude != "" || *codex != "") {
		return errors.New("-claude and -codex need -signin")
	}
	if *chief && *claude == "" {
		return errors.New("-chief needs -claude")
	}
	tasks, err := executor.New(cfg)
	if err != nil {
		return err
	}
	defer tasks.Close()
	connected := tell(os.Getenv("NOTIFY_SOCKET"), logger)
	connected(false)
	client, err := hubclient.New(hubclient.Config{
		URL: *hub, Token: token, Executor: tasks, Clock: clock.Real{}, Logger: logger,
		Connected: connected,
		Hello:     runner.Hello{RunnerID: events.Ulid(runnerID), Version: version, Slots: *slots, Facts: facts, Labels: allLabels(facts, *labels)},
	})
	if err != nil {
		return err
	}
	if !*chief {
		return client.Run(ctx)
	}
	questions := hubclient.Chief{URL: *hub, Token: token, Clock: clock.Real{}, Logger: logger, Answer: tasks.Chief}
	ctx, stop := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() {
		defer stop()
		ended <- questions.Run(ctx)
	}()
	err = client.Run(ctx)
	stop()
	return errors.Join(err, <-ended)
}

// tell returns a function that tells systemd, at its socket, whether the Hub has this runner.
func tell(socket string, logger *slog.Logger) func(bool) {
	return func(connected bool) {
		text := systemd.NotConnected
		if connected {
			text = systemd.Connected
		}
		if err := systemd.Status(socket, text); err != nil {
			logger.Warn("systemd does not know the status", "error", err)
		}
	}
}

// boxes checks that this machine can run the sandbox of a task. The sandbox has the files
// that the sidecar's command names. The command's first word becomes a path.
func boxes(ctx context.Context, sidecar, programs, hosts []string) (*executor.Sandbox, error) {
	path, err := exec.LookPath(sidecar[0])
	if err != nil {
		return nil, err
	}
	if sidecar[0], err = filepath.Abs(path); err != nil {
		return nil, err
	}
	for _, name := range programs {
		if !filepath.IsAbs(name) {
			return nil, fmt.Errorf("-programs: %s is not an absolute path", name)
		}
	}
	for _, name := range append(programs, sidecar...) {
		if !filepath.IsAbs(name) || strings.HasPrefix(name, "/usr/") {
			continue
		}
		if _, err := os.Stat(name); err != nil {
			return nil, err
		}
		if !slices.Contains(programs, name) {
			programs = append(programs, name)
		}
	}
	return &executor.Sandbox{Programs: programs, Hosts: hosts}, sandbox.Check(ctx, programs)
}

// agents finds the agent programs and the keys that this runner has, and returns a label for
// each. It tries every program, and adds its version to the tools of the machine.
func agents(ctx context.Context, box *executor.Sandbox, signIn string, files map[sidecar.ModelKind]string, tools runner.FactsTools) (labels []string, err error) {
	if signIn == "" {
		return nil, nil
	}
	if signIn, err = filepath.Abs(signIn); err != nil {
		return nil, err
	}
	for _, kind := range slices.Sorted(maps.Keys(files)) {
		if files[kind] == "" {
			continue
		}
		file, err := filepath.Abs(files[kind])
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(file); err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(box.Programs, func(p string) bool { return file == p || strings.HasPrefix(file, p+"/") }) && !strings.HasPrefix(file, "/usr/") {
			box.Programs = append(box.Programs, file)
		}
		program := vendors.Runtime{Kind: kind, Program: file, SignIn: filepath.Join(signIn, string(kind))}
		version, err := program.Check(ctx, box.Programs)
		if err != nil {
			return nil, err
		}
		box.Vendors = append(box.Vendors, program)
		labels = append(labels, "runtime:"+string(kind))
		tools[string(kind)] = version
	}
	if box.Keys, err = vendors.ReadKeys(filepath.Join(signIn, "pi", "auth.json")); err != nil {
		return nil, err
	}
	for _, provider := range slices.Sorted(maps.Keys(box.Keys)) {
		labels = append(labels, "provider:"+provider)
	}
	return labels, nil
}

// names splits a comma-separated list.
func names(list string) []string {
	return strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' })
}

// machine describes this machine for the Hub.
func machine() runner.Facts {
	facts := runner.Facts{Os: runtime.GOOS, Arch: runtime.GOARCH, Cpus: runtime.NumCPU(), MemoryMiB: freeMemory(), Tools: runner.FactsTools{}}
	for _, tool := range []string{"bash", "cargo", "docker", "gcc", "git", "go", "make", "node", "npm", "podman", "python3"} {
		if _, err := exec.LookPath(tool); err == nil {
			facts.Tools[tool] = "" // the version is not known
		}
	}
	return facts
}

// freeMemory is 0 when the system does not say.
func freeMemory() int {
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer file.Close() //nolint:errcheck // only read
	for lines := bufio.NewScanner(file); lines.Scan(); {
		var kib int
		if n, _ := fmt.Sscanf(lines.Text(), "MemAvailable: %d kB", &kib); n == 1 {
			return kib / 1024
		}
	}
	return 0
}

// allLabels returns the labels from facts and those that the user gave.
func allLabels(facts runner.Facts, extra string) []project.Label {
	all := []string{"os:" + facts.Os, "arch:" + facts.Arch}
	for tool := range facts.Tools {
		all = append(all, "tool:"+tool)
	}
	all = append(all, names(extra)...)
	slices.Sort(all)
	labels := []project.Label{}
	for _, name := range slices.Compact(all) {
		labels = append(labels, project.Label(name))
	}
	return labels
}
