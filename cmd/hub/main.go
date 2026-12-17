// Command hub is the command-line client for the Hub: it starts tasks, follows
// them, keeps the projects in the registry, and shows and changes deliveries.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/client"
	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/yamljson"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

const (
	tokenVariable = "CONSTELLATION_CLIENT_TOKEN"
	hubVariable   = "CONSTELLATION_HUB"
	defaultHub    = "http://127.0.0.1:8484"

	usage = `usage:
  hub task new [-hub URL] -project NAME (-model PROVIDER/ID | -model-file FILE) [-agent ID] PROMPT
  hub task list [-hub URL]
  hub task cancel [-hub URL] TASK
  hub tail [-hub URL] TASK
  hub project apply [-hub URL] -f FILE [-reason TEXT]
  hub project get [-hub URL] [-version N] NAME
  hub delivery list [-hub URL]
  hub delivery show [-hub URL] DELIVERY
  hub delivery retry [-hub URL] [-note NOTE] DELIVERY
  hub delivery reopen [-hub URL] -note NOTE DELIVERY
  hub delivery cancel [-hub URL] DELIVERY
  hub drain start [-hub URL] [-for DURATION] REASON
  hub drain end [-hub URL]
  hub drain show [-hub URL]

DELIVERY is an id, PROJECT#ISSUE or OWNER/REPO#ISSUE, such as web#57. A retry lets a
delivery go on that waits for you. NOTE tells the coder what to do; a delivery that is
ready needs one. A cancelled delivery, or one whose pull request was closed, can be taken
up again with hub delivery reopen: it goes on from its branch and with the same pull
request, and the NOTE, which is required, says what to do differently. A merged one cannot.
Cancelling leaves the pull request open.
hub drain start stops the Hub from giving out new work: running tasks go on, and new
tasks wait. DURATION is such as 90m or 2h and is 1h without -for, at most 24h; a second
start replaces the first. The drain ends at its time or with hub drain end.
hub project apply saves a change at once, unless it weakens the project, such as its
isolation, hosts or gates. Such a change waits until the owner approves it in the web
app or on the Hub's machine.
hub task list shows the tasks that have not ended. hub task cancel does not take a task
that is a step of a delivery: use hub delivery cancel for it.

PROVIDER is a model provider of pi, or claude or codex for a model of Claude Code or
Codex.

- as PROMPT, NOTE or FILE reads the standard input. The client's token, from hubd token
client, comes in the environment variable ` + tokenVariable + `. The
Hub's URL comes from -hub or ` + hubVariable + `, else it is
` + defaultHub + `.

hub tail exits with 0 when the task is done, 3 when it failed and 4 when it was
cancelled. hub project apply exits with 5 when the change waits for the owner. Each
command exits with 1 on an error, 2 on wrong usage and 130 on an interrupt.`
)

// The exit codes, which usage explains.
const (
	exitError     = 1
	exitUsage     = 2
	exitFailed    = 3
	exitCancelled = 4
	exitWaits     = 5
	exitInterrupt = 130
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is one command. Its error goes to stderr, without a token and without
// control characters, because it can have text from the Hub.
func run(ctx context.Context, args []string, env func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	say := func(text string) { _, _ = fmt.Fprintln(stderr, "hub:", redact(cleantext.Clean(text))) }
	err := command(ctx, args, env, stdin, stdout, say)
	state, ended := errors.AsType[taskEnded](err)
	_, wrongUsage := errors.AsType[usageError](err)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprintln(stderr, usage)
		return 0
	case ended && events.TaskState(state) == events.TaskStateCancelled:
		return exitCancelled
	case ended:
		return exitFailed
	case errors.Is(err, errWaits):
		return exitWaits
	case ctx.Err() != nil:
		return exitInterrupt
	}
	say(err.Error())
	if wrongUsage {
		_, _ = fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	return exitError
}

// taskEnded is the end of a task that is not done.
type taskEnded events.TaskState

func (s taskEnded) Error() string { return "the task is " + string(s) }

// errWaits ends hub project apply when the change waits for the owner, which is printed already.
var errWaits = errors.New("the change waits for the owner's approval")

// usageError is a mistake in the arguments.
type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

func wrong(text string) error { return usageError{errors.New(text)} }

func command(ctx context.Context, args []string, env func(string) string, stdin io.Reader, stdout io.Writer, say func(string)) error {
	words := 2
	if len(args) > 0 && args[0] == "tail" {
		words = 1
	}
	words = min(len(args), words)
	name := strings.Join(args[:words], " ")

	flags := flag.NewFlagSet("hub", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // run prints the error and the usage
	hub := flags.String("hub", env(hubVariable), "")
	var projectName, model, modelFile, agent, file, reason, note string
	var version int
	var length time.Duration
	arguments := 1
	switch name {
	case "task new":
		flags.StringVar(&projectName, "project", "", "")
		flags.StringVar(&model, "model", "", "")
		flags.StringVar(&modelFile, "model-file", "", "")
		flags.StringVar(&agent, "agent", "coder", "")
	case "project apply":
		flags.StringVar(&file, "f", "", "")
		flags.StringVar(&reason, "reason", "", "")
		arguments = 0
	case "project get":
		flags.IntVar(&version, "version", 0, "")
	case "delivery list", "task list", "drain end", "drain show":
		arguments = 0
	case "drain start":
		flags.DurationVar(&length, "for", 0, "")
	case "delivery retry", "delivery reopen":
		flags.StringVar(&note, "note", "", "")
	case "tail", "task cancel", "delivery show", "delivery cancel":
	case "-h", "-help", "--help", "help":
		return flag.ErrHelp
	default:
		return wrong("unknown command")
	}
	if err := flags.Parse(args[words:]); errors.Is(err, flag.ErrHelp) {
		return err
	} else if err != nil {
		return usageError{err}
	}
	if flags.NArg() != arguments {
		return wrong("wrong number of arguments")
	}

	// The token has no flag, because other users can read a process's arguments.
	token := env(tokenVariable)
	if token == "" {
		return errors.New(tokenVariable + " must have a client's token, from hubd token client")
	}
	if *hub == "" {
		*hub = defaultHub
	}
	c, err := client.New(*hub, token, clock.Real{}, say)
	if err != nil {
		return err
	}
	read := func(name string) ([]byte, error) {
		if name == "-" {
			return io.ReadAll(stdin)
		}
		return os.ReadFile(name)
	}

	switch name {
	case "drain start", "drain end", "drain show":
		return drain(ctx, c, args[1], flags.Arg(0), length, flagSet(flags, "for"), stdout)

	case "task new":
		if projectName == "" || (model == "") == (modelFile == "") {
			return wrong("-project and one of -model and -model-file are required")
		}
		if flags.Arg(0) == "-" && modelFile == "-" {
			return wrong("only one of the prompt and the model can come from the standard input")
		}
		n := api.NewTask{Project: project.Name(projectName), AgentID: agent, Prompt: flags.Arg(0)}
		if n.Prompt == "-" {
			raw, err := read("-")
			if err != nil {
				return err
			}
			n.Prompt = string(raw)
		}
		if modelFile != "" {
			raw, err := read(modelFile)
			if err != nil {
				return err
			}
			if err := wire.Sidecar.Decode(raw, &n.Model); err != nil {
				return fmt.Errorf("%s: %w", modelFile, err)
			}
		} else {
			provider, id, ok := strings.Cut(model, "/")
			if !ok || provider == "" || id == "" {
				return wrong("-model must be PROVIDER/ID")
			}
			switch kind := sidecar.ModelKind(provider); kind {
			case sidecar.ModelKindClaude, sidecar.ModelKindCodex:
				n.Model = sidecar.Model{Kind: kind, ID: &id}
			default:
				n.Model = sidecar.Model{Kind: sidecar.ModelKindPi, Provider: &provider, ID: &id}
			}
		}
		id, err := c.NewTask(ctx, n)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, id)
		return err

	case "task list", "task cancel":
		return task(ctx, c, args[1], flags.Arg(0), stdout)

	case "tail":
		state, err := c.Tail(ctx, flags.Arg(0), newPrinter(stdout).show)
		if err == nil && state != events.TaskStateDone {
			err = taskEnded(state)
		}
		return err

	case "project apply":
		if file == "" {
			return wrong("-f is required")
		}
		raw, err := read(file)
		if err != nil {
			return err
		}
		spec, err := yamljson.ToJSON(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		v, created, waits, err := c.ApplyProject(ctx, spec, reason)
		if err != nil {
			return err
		}
		if waits != nil {
			if _, err := io.WriteString(stdout, waiting(*waits)); err != nil {
				return err
			}
			return errWaits
		}
		result := "saved as version"
		if !created {
			result = "unchanged, still version"
		}
		_, err = fmt.Fprintf(stdout, "%s: %s %d\n", v.Spec.Project, result, v.Version)
		return err

	case "delivery list", "delivery show", "delivery retry", "delivery reopen", "delivery cancel":
		if note == "-" {
			raw, err := read("-")
			if err != nil {
				return err
			}
			note = string(raw)
		}
		return delivery(ctx, c, args[1], flags.Arg(0), note, stdout)

	default: // project get
		v, err := c.Project(ctx, flags.Arg(0), version)
		if err != nil {
			return err
		}
		about := fmt.Sprintf("version %d, saved %s by %s", v.Version, v.CreatedAt.UTC().Format("2006-01-02 15:04:05 UTC"), v.Author)
		if v.Reason != "" {
			about += ": " + v.Reason
		}
		spec, err := json.Marshal(v.Spec)
		if err != nil {
			return err
		}
		text, err := yamljson.ToYAML(about, spec)
		if err == nil {
			_, err = io.WriteString(stdout, text)
		}
		return err
	}
}

// flagSet says whether a flag was given.
func flagSet(flags *flag.FlagSet, name string) (set bool) {
	flags.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// waiting says why a change of a project waits, and for what.
func waiting(p api.ProjectProposal) string {
	text := fmt.Sprintf("%s: not changed yet. This waits for the owner's approval, because it weakens the project:\n", p.Project)
	for _, w := range p.Weakens {
		text += fmt.Sprintf("  %s: %s\n", w.Field, strings.ReplaceAll(cleantext.Clean(w.Why), "\n", " "))
	}
	return text + fmt.Sprintf("The owner approves it in the web app, or on the Hub's machine, with the -db of its Hub:\n  hubd project proposals\n  hubd project approve %s\n", p.ID)
}
