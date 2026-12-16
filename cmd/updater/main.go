// Command updater installs a new release of Constellation on the Hub's machine or in a runner's
// VM, when no task runs. A systemd timer starts it as root (docs/design/updater.md).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/updater"
)

const (
	tokenVariable = "CONSTELLATION_CLIENT_TOKEN"
	hubVariable   = "CONSTELLATION_HUB"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	token, err := takeToken()
	if err == nil {
		err = run(ctx, token, os.Args[1:])
	}
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "updater:", err)
		os.Exit(1)
	}
}

// takeToken removes the token from the environment, which every program that this one starts gets.
func takeToken() (string, error) {
	token := os.Getenv(tokenVariable)
	return token, os.Unsetenv(tokenVariable)
}

func run(ctx context.Context, token string, args []string) error {
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet("updater", flag.ContinueOnError)
	role := flags.String("role", "", "what this machine has: hub or runner")
	name := flags.String("name", host, "`name` of this machine in the reason of the drain")
	wait := flags.Duration("wait", 3*time.Hour, "most `time` to wait for the running tasks; none is stopped")
	age := flags.Duration("age", 0, "`time` that a release must be out before this machine takes it (default 36h for a hub, which takes a younger one when all connected runners have it)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	u := updater.Updater{Role: updater.Role(*role), Wait: *wait, Age: *age, Clock: clock.Real{},
		Disk: &updater.Disk{Root: "/"}, Services: updater.Systemd{}, Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	if flags.NArg() != 0 || u.Role != updater.HubRole && u.Role != updater.RunnerRole {
		return errors.New("usage: updater -role hub|runner [-name NAME] [-wait TIME] [-age TIME]")
	}
	if u.Wait <= 0 || u.Wait > updater.MaxWait {
		return fmt.Errorf("-wait must be more than 0 and at most %v", updater.MaxWait)
	}
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "age" })
	if !given && u.Role == updater.HubRole {
		u.Age = 36 * time.Hour
	}
	hub, err := updater.NewHubAPI(os.Getenv(hubVariable), token, nil)
	if err != nil {
		return fmt.Errorf("%s and %s: %w", hubVariable, tokenVariable, err)
	}
	u.Hub, u.Name = hub, hub.Name(*name)
	u.Releases = updater.GitHub{
		HTTP: &http.Client{Timeout: 30 * time.Minute}, Arch: runtime.GOARCH,
		Attested: updater.AttestedBy("/usr/local/lib/constellation/gh", filepath.Join(updater.Dir, "gh")),
	}
	if err := os.MkdirAll(filepath.Join(updater.Dir, "gh"), 0o700); err != nil {
		return err
	}
	return u.Run(ctx)
}
