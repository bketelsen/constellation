// Command hubd runs the Hub: event log, tasks, scheduler, runner connections
// and event stream. It also issues and revokes the tokens for them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

const usage = `usage:
  hubd serve [-db FILE] [-listen ADDR] [-limits FILE]
  hubd token client [-db FILE] NAME
  hubd token runner [-db FILE] -isolation sandbox|host [-owners A,B] [-projects A,B] [-slots N] NAME
  hubd token revoke [-db FILE] client|runner NAME

A runner's trust (isolation, owners, projects and slot limit) is stored on the
Hub at registration. A runner's labels, such as sandbox or isolation:sandbox,
are hints for matching and are not trust.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "hubd:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	command := strings.Join(args[:min(len(args), 2)], " ")
	if len(args) > 0 && args[0] == "serve" {
		command = "serve"
	}
	flags := flag.NewFlagSet("hubd "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("db", "hub.db", "database `file`")
	switch command {
	case "serve":
		listen := flags.String("listen", "127.0.0.1:8484", "`address` to listen on; put TLS in front of any other than loopback")
		limits := flags.String("limits", "", "JSON `file` with the slot limits")
		return open(ctx, flags, args[1:], path, 0, func(db *store.Store) error { return serve(ctx, db, *listen, *limits, stderr) })
	case "token client":
		return open(ctx, flags, args[2:], path, 1, func(db *store.Store) error {
			token, err := auth.NewClient(ctx, db, flags.Arg(0))
			if err == nil {
				_, err = fmt.Fprintln(stdout, token)
			}
			return err
		})
	case "token runner":
		isolation := flags.String("isolation", "", "sandbox or host: trust stored on the Hub at registration (runner labels are not trust)")
		owners := flags.String("owners", "", "comma-separated owners whose tasks it may run, default all")
		projects := flags.String("projects", "", "comma-separated projects whose tasks it may run, default all")
		slots := flags.Int("slots", 0, "most tasks at once, 0 = what the runner offers")
		return open(ctx, flags, args[2:], path, 1, func(db *store.Store) error {
			id, token, err := auth.NewRunner(ctx, db, flags.Arg(0), store.Trust{
				Isolation: project.RunnerIsolation(*isolation), Owners: list(*owners), Projects: list(*projects), MaxSlots: *slots})
			if err == nil {
				_, err = fmt.Fprintf(stdout, "%s\n%s\n", id, token)
				if err == nil && stderr != nil {
					// The runner is registered already; a note that cannot be written must not fail the command.
					_, _ = fmt.Fprintf(stderr, "hubd: trust for runner %q is stored on the Hub at registration (isolation %s); a runner's labels, such as sandbox or isolation:sandbox, are hints for matching, not trust\n", flags.Arg(0), *isolation)
				}
			}
			return err
		})
	case "token revoke":
		return open(ctx, flags, args[2:], path, 2, func(db *store.Store) error { return db.Revoke(ctx, flags.Arg(0), flags.Arg(1)) })
	}
	return errors.New("unknown command\n" + usage)
}

// open parses the flags, wants n more arguments, and runs f on the database.
func open(ctx context.Context, flags *flag.FlagSet, args []string, path *string, n int, f func(*store.Store) error) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != n {
		return errors.New("wrong number of arguments\n" + usage)
	}
	db, err := store.Open(ctx, *path, clock.Real{})
	if err != nil {
		return err
	}
	return errors.Join(f(db), db.Close())
}

func list(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}

func serve(ctx context.Context, db *store.Store, listen, limitsFile string, stderr io.Writer) error {
	limits := hub.Limits{Global: 4, Owner: 2, Project: 1}
	if limitsFile != "" {
		raw, err := os.ReadFile(limitsFile)
		if err != nil {
			return err
		}
		if limits, err = hub.ParseLimits(raw); err != nil {
			return fmt.Errorf("%s: %w", limitsFile, err)
		}
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	h, err := hub.New(ctx, hub.Config{Store: db, Clock: clock.Real{}, Logger: logger, Limits: limits, Match: refuseAll})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	srv := &http.Server{
		Handler: h.Handler(), ReadHeaderTimeout: 10 * time.Second,
		// Ends the event streams, which Shutdown would wait for.
		BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog:    slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() {
		defer stop()
		served <- srv.Serve(ln)
	}()
	logger.Info("listening", "address", ln.Addr().String())
	err = h.Run(ctx)

	grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err = errors.Join(err, srv.Shutdown(grace))
	if serveErr := <-served; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}

// refuseAll stands in for the project matching of the registry, which knows
// trust, labels and resources. Until it is there, no runner fits any task.
func refuseAll(runner.TaskSpec, hub.Runner) string { return "project matching is not available yet" }
