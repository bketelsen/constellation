// Command hubd runs the Hub: event log, tasks, scheduler, runner connections
// and event stream, and the approved plugins. It also issues and revokes tokens,
// and stores the user's approval of a plugin or of a change of a project.
package main

import (
	"bytes"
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
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/extension"
	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/logbuf"
	"github.com/bketelsen/constellation/internal/hub/notify"
	"github.com/bketelsen/constellation/internal/hub/push"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/hub/tailnet"
	"github.com/bketelsen/constellation/internal/pluginhost"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// version is set by the build of a release (scripts/release.sh).
var version = "0.0.0-dev"

const usage = `usage:
  hubd serve [-db FILE] [-listen ADDR] [-tailnet NAME [-tailnet-key FILE]] [-limits FILE]
      [-heartbeat TIME] [-deliveries FILE] [-keep-transcripts DAYS]
  hubd token client [-db FILE] NAME
  hubd token runner [-db FILE] -isolation sandbox|host [-owners A,B] [-projects A,B] [-slots N] [-chief] NAME
  hubd token updater [-db FILE] NAME
  hubd token chief [-db FILE] NAME
  hubd token revoke [-db FILE] client|runner|updater|chief|browser NAME
  hubd browser [-db FILE] [-local] NAME
  hubd project proposals [-db FILE]
  hubd project approve [-db FILE] ID
  hubd project reject [-db FILE] ID
  hubd plugin approve [-db FILE] [-manifest DIGEST] DIR
  hubd plugin list [-db FILE]
  hubd plugin remove [-db FILE] ID

A runner's trust (isolation, owners, projects and slot limit) is stored on the
Hub at registration. A runner's labels, such as sandbox or isolation:sandbox,
are hints for matching and are not trust.

hubd token updater prints a token that can only show, start and end a drain, for the
program updater on one machine.
hubd token chief prints the token with which the service of the chief operates this Hub.
It can neither merge nor approve anything.

hubd browser prints a link that pairs a browser with the Hub, once and within 10
minutes. The session that a browser of this name had before ends.
With -local, the link is for a browser on the Hub's machine.

hubd project proposals shows each change of a project that weakens it, such as its
isolation, hosts or gates, and so waits for the owner. The owner approves it here or
in a paired browser. A running Hub takes it up within the time
of a lease, while a runner is connected.

hubd plugin approve shows what the plugin.yaml in DIR asks for. Only with the
digest that it prints does it store the approval. Plugin commands count from the
next start of hubd serve.`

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
	if len(args) > 0 && (args[0] == "serve" || args[0] == "browser") {
		command = args[0]
	}
	flags := flag.NewFlagSet("hubd "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("db", "hub.db", "database `file`")
	switch command {
	case "serve":
		listen := flags.String("listen", "127.0.0.1:8484", "`address` to listen on; put TLS in front of any other than loopback")
		limits := flags.String("limits", "", "JSON `file` with the slot limits")
		heartbeat := flags.Duration("heartbeat", 5*time.Second, "`time` between a runner's heartbeats; a lease ends three of them after the last one")
		deliveries := flags.String("deliveries", "", "JSON `file` with the GitHub App, the owner and the models for deliveries; without it, labels on GitHub start nothing")
		chat := flags.String("chief-socket", "", "`socket` of the chief's service, which the web app then talks with")
		var keep int
		flags.Func("keep-transcripts", "`days` to keep the transcript of a task after its work has ended, at least 7, counted while the Hub runs with this flag; older ones are removed for good. 0, or no flag, keeps all", func(text string) (err error) {
			keep, err = keepDays(text)
			return err
		})
		var node tailnet.Config
		flags.StringVar(&node.Name, "tailnet", "", "`name` of the Hub's own node on the tailnet, such as constellation; its private key is in the folder tailnet beside the database")
		key := flags.String("tailnet-key", "", "`file` with an auth key of the tailnet, with a tag; needed only until the node has joined")
		return open(ctx, flags, args[1:], path, 0, func(db *store.Store) (err error) {
			if node.Name == "" && *key != "" {
				return errors.New("-tailnet-key is only for -tailnet")
			}
			if node.Name != "" && !tailnet.Local(*listen) {
				return fmt.Errorf("with -tailnet, -listen takes only an address of this machine such as 127.0.0.1:8484, not %s", *listen)
			}
			if *key != "" {
				if node.Key, err = secret(*key); err != nil {
					return err
				}
			}
			file, err := filepath.EvalSymlinks(*path) // the node stays the same, whatever name the database is opened by
			if err != nil {
				return err
			}
			node.Dir = filepath.Join(filepath.Dir(file), "tailnet")
			return serve(ctx, db, *listen, node, *limits, *deliveries, *chat, *heartbeat, keep, stderr)
		})
	case "token client", "token updater", "token chief":
		issue := map[string]func(context.Context, *store.Store, string) (string, error){
			"token client": auth.NewClient, "token updater": auth.NewUpdater, "token chief": auth.NewChief}[command]
		return open(ctx, flags, args[2:], path, 1, func(db *store.Store) error {
			token, err := issue(ctx, db, flags.Arg(0))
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
		chief := flags.Bool("chief", false, "also let it run the chief, which sees text of every project")
		return open(ctx, flags, args[2:], path, 1, func(db *store.Store) error {
			id, token, err := auth.NewRunner(ctx, db, flags.Arg(0), store.Trust{
				Isolation: project.RunnerIsolation(*isolation), Owners: list(*owners), Projects: list(*projects), MaxSlots: *slots, Chief: *chief})
			if err == nil {
				_, err = fmt.Fprintf(stdout, "%s\n%s\n", id, token)
			}
			return err
		})
	case "browser":
		onLoopback := flags.Bool("local", false, "a link for a browser on the Hub's machine, also when the Hub is on the tailnet")
		return open(ctx, flags, args[1:], path, 1, func(db *store.Store) error { return pairBrowser(ctx, db, flags.Arg(0), *onLoopback, stdout) })
	case "token revoke":
		return open(ctx, flags, args[2:], path, 2, func(db *store.Store) error { return db.Revoke(ctx, flags.Arg(0), flags.Arg(1)) })
	case "project proposals":
		return open(ctx, flags, args[2:], path, 0, func(db *store.Store) error { return proposals(ctx, db, *path, stdout) })
	case "project approve", "project reject":
		return open(ctx, flags, args[2:], path, 1, func(db *store.Store) error {
			return decide(ctx, db, flags.Arg(0), command == "project approve", stdout)
		})
	case "plugin approve":
		digest := flags.String("manifest", "", "`digest` of the manifest to approve")
		return open(ctx, flags, args[2:], path, 1, func(db *store.Store) error { return approve(ctx, db, flags.Arg(0), *digest, stdout) })
	case "plugin list":
		return open(ctx, flags, args[2:], path, 0, func(db *store.Store) error { return plugins(ctx, db, stdout) })
	case "plugin remove":
		return open(ctx, flags, args[2:], path, 1, func(db *store.Store) error { return db.RemovePlugin(ctx, flags.Arg(0)) })
	}
	return usageError{"unknown command"}
}

// usageError adds the usage text after its message when printed.
type usageError struct{ message string }

func (e usageError) Error() string { return e.message + "\n" + usage }

// open parses the flags, wants n more arguments, and runs f on the database.
func open(ctx context.Context, flags *flag.FlagSet, args []string, path *string, n int, f func(*store.Store) error) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != n {
		return usageError{"wrong number of arguments"}
	}
	db, err := store.Open(ctx, *path, clock.Real{})
	if err != nil {
		return err
	}
	return errors.Join(f(db), db.Close())
}

// keepDays reads the number of -keep-transcripts. It is always decimal: what the package flag takes for
// a number makes 24 of 030.
func keepDays(text string) (int, error) {
	days, err := strconv.Atoi(text)
	if err != nil || days != 0 && days < hub.MinKeepDays {
		return 0, fmt.Errorf("want 0 to keep all, or at least %d days", hub.MinKeepDays)
	}
	return days, nil
}

// secret reads a file that only this user may read.
func secret(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("other accounts can read %s: run chmod 600 on it", path)
	}
	raw, err := os.ReadFile(path)
	if err == nil && len(bytes.TrimSpace(raw)) == 0 {
		err = fmt.Errorf("%s is empty", path)
	}
	return string(bytes.TrimSpace(raw)), err
}

func list(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}

func serve(ctx context.Context, db *store.Store, listen string, node tailnet.Config, limitsFile, deliveriesFile, chat string, heartbeat time.Duration, keep int, stderr io.Writer) error {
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
	logs := logbuf.New()
	logger := slog.New(slog.NewTextHandler(io.MultiWriter(stderr, logs), nil))
	h, err := hub.New(ctx, hub.Config{Logs: logs, Store: db, Clock: clock.Real{}, Logger: logger, Limits: limits, Version: version, Match: hub.MatchProject, Heartbeat: heartbeat, Chat: chat})
	if err != nil {
		return err
	}
	var work *deliveries
	if deliveriesFile != "" {
		if work, err = newDeliveries(db, deliveriesFile, "", h.Wake, logger); err != nil {
			return err
		}
		h.GitAccess, h.ChiefAccess, h.Deliveries, h.Browsers.Users = work.app.Access, work.app.ChiefAccess, work.engine, work.users
		h.Issues = &delivery.Desk{Engine: work.engine, GitHub: work.app}
		h.Pulls = work.pulls
		h.Chief = work.chief
		h.Merges, h.Stewards, h.Looks = work.engine, work.engine, work.looks
		if h.Push, err = push.New(ctx, db, clock.Real{}, nil); err != nil {
			return err
		}
	}
	// Only now: hub.New makes sure that no other Hub runs the same plugins.
	registry, err := extension.New(ctx, db, logger)
	if err != nil {
		return err
	}
	host, err := pluginhost.New(ctx, pluginhost.Config{Store: db, Registry: registry, Clock: clock.Real{}, Logger: logger})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer ln.Close() //nolint:errcheck // the server closes it, unless this ends before
	var local, onTailnet string
	if h.Browsers.Local = localHosts(ln.Addr()); len(h.Browsers.Local) > 0 {
		local = "http://" + h.Browsers.Local[0]
	}
	var own *tailnet.Node
	if node.Name != "" {
		node.Logger = logger
		// Until the node is there, what it was called the last time is the best to know.
		if _, onTailnet, err = db.Addresses(ctx); err != nil {
			return err
		}
		node.Joined = func(name string) {
			if err := db.SetAddresses(ctx, local, "https://"+name); err != nil {
				logger.Error("the address for browsers is not stored", "error", err)
			}
		}
		if len(h.Browsers.Users) == 0 {
			logger.Warn("no browser can come in over the tailnet: owner.tailnet in the file of -deliveries names no user")
		}
		if own, err = tailnet.Start(node); err != nil {
			return err
		}
		defer func() {
			if err := own.Close(); err != nil {
				logger.Warn("the end of the node on the tailnet", "error", err)
			}
		}()
	}
	if own != nil {
		h.Browsers.Tailnet = own
	}
	if err := db.SetAddresses(ctx, local, onTailnet); err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	var plugins sync.WaitGroup
	defer plugins.Wait() // after stop; a plugin has limited time to end, and a delivery ends at once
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
	if own != nil {
		// Work goes on without the tailnet, so this does not end the Hub.
		plugins.Go(func() {
			if err := own.Serve(ctx, srv); err != nil && ctx.Err() == nil {
				logger.Error("the Hub cannot be reached on the tailnet until its next start", "error", err)
			}
		})
	}
	plugins.Go(func() { host.Run(ctx) })
	plugins.Go(func() { h.Prune(ctx, keep) })
	plugins.Go(func() { h.ForgetChief(ctx) })
	if work != nil {
		work.run(ctx, &plugins)
		for _, c := range []notify.Channel{h.Push} {
			plugins.Go(func() { notify.New(db, clock.Real{}, logger, c).Run(ctx) })
		}
	}
	err = h.Run(ctx)

	grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err = errors.Join(err, srv.Shutdown(grace))
	if serveErr := <-served; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}
