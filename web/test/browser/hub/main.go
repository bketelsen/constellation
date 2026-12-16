// Command hub is a Hub for the test of the web app in a browser. Its deliveries do what the lines
// on standard input say, so that the test needs no agent and no GitHub. It answers each line with
// one when it is done. The test stops it with a closed input.
package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// command is one line of the input. Only one of the fields is there.
type command struct {
	Delivery *struct { // make it, or change it
		Issue  int
		Title  string
		State  events.DeliveryStateState
		Reason string
	}
	Stop   bool // end all connections and answer none
	Start  bool // at the same address, with what is stored
	Revoke bool // the session of the browser
}

type scripted struct {
	dir, address string
	db           *store.Store
	stop         func() error
}

func main() {
	if err := run(context.Background(), os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dir string) error {
	s := &scripted{dir: dir, address: "127.0.0.1:0"}
	if err := s.start(ctx); err != nil {
		return err
	}
	p := project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}
	if _, _, err := s.db.ApplyProject(ctx, p, "test", ""); err != nil {
		return err
	}
	code, err := auth.NewPairing(ctx, s.db, "test", time.Now())
	if err != nil {
		return err
	}
	fmt.Printf("{\"url\":%q,\"code\":%q}\n", "http://"+s.address, code)
	for lines := bufio.NewScanner(os.Stdin); lines.Scan(); fmt.Println("{}") {
		var c command
		if err := json.Unmarshal(lines.Bytes(), &c); err != nil {
			return err
		}
		if err := s.do(ctx, c); err != nil {
			return fmt.Errorf("%s: %w", lines.Text(), err)
		}
	}
	return s.stop()
}

func (s *scripted) do(ctx context.Context, c command) error {
	switch {
	case c.Stop:
		return s.stop()
	case c.Start:
		return s.start(ctx)
	case c.Revoke:
		return s.db.Revoke(ctx, auth.Browser, "test")
	}
	return s.deliver(ctx, c.Delivery.Issue, c.Delivery.Title, c.Delivery.State, c.Delivery.Reason)
}

func (s *scripted) deliver(ctx context.Context, issue int, title string, state events.DeliveryStateState, reason string) error {
	d, _, err := s.db.Admit(ctx, store.Approval{Key: fmt.Sprint(issue), By: "ann", Project: "web", Repo: "acme/web", Issue: issue, Title: title, Body: "Text"}, time.Now().Add(time.Hour))
	if err != nil {
		return err
	}
	d.State, d.Reason, d.Round = state, cmp.Or(reason, string(state)), 1
	d.WaitsFor, d.Until, d.Resume = events.DeliveryStateWaitsForEvent, time.Now().Add(time.Hour), ""
	switch state {
	case events.DeliveryStateStateReady, events.DeliveryStateStateNeedsOwner:
		d.WaitsFor, d.Until, d.Resume = events.DeliveryStateWaitsForOwner, time.Time{}, events.DeliveryStateStateCoding
		d.Pull, d.Head = issue+100, strings.Repeat("a", 40)
	case events.DeliveryStateStateMerged, events.DeliveryStateStateClosed, events.DeliveryStateStateCancelled:
		d.WaitsFor, d.Until = events.DeliveryStateWaitsForNothing, time.Time{}
	}
	_, err = s.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: d})
	return err
}

// deliveries makes the Hub say that it moves them. The page cannot ask for more yet.
type deliveries struct{}

func (deliveries) Retry(context.Context, string, string) (store.Delivery, error) {
	return store.Delivery{}, errors.New("not in this test")
}

func (deliveries) Cancel(context.Context, string) (store.Delivery, error) {
	return store.Delivery{}, errors.New("not in this test")
}

func (s *scripted) start(ctx context.Context) error {
	db, err := store.Open(ctx, filepath.Join(s.dir, "hub.db"), clock.Real{})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", s.address)
	if err != nil {
		return err
	}
	s.db, s.address = db, ln.Addr().String()
	h, err := hub.New(ctx, hub.Config{Store: db, Clock: clock.Real{}, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil)),
		Match: hub.MatchProject, Heartbeat: 5 * time.Second, Deliveries: deliveries{}, Browsers: hub.Browsers{Local: []string{s.address}}})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- h.Run(ctx) }()
	srv := &http.Server{Handler: h.Handler(), ReadHeaderTimeout: time.Minute}
	go func() { _ = srv.Serve(ln) }() // it ends with an error when it is closed
	s.stop = func() error {
		cancel()
		return errors.Join(srv.Close(), <-ended, db.Close())
	}
	return nil
}
