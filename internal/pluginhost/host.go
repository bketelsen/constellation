package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/extension"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/plugin"
)

// The numbers of a plugin's life. docs/design/plugin-host.md explains them.
const (
	startTime  = 10 * time.Second // for each of initialize and register
	pingEvery  = 30 * time.Second
	pingTime   = 10 * time.Second
	stopTime   = 3 * time.Second // to answer shutdown and exit
	maxCrashes = 5               // in a row; then the plugin is disabled
	backoff    = time.Second     // after the first crash, then twice as long each time
	steadyTime = 10 * time.Minute
)

// Config holds what a Host needs.
type Config struct {
	Store    *store.Store
	Registry *extension.Registry
	Clock    clock.Clock
	Logger   *slog.Logger
}

// Host runs the approved plugins.
type Host struct {
	cfg Config
	ids []string
}

// New returns a Host for the plugins that are approved now.
func New(ctx context.Context, cfg Config) (*Host, error) {
	approved, err := cfg.Store.Plugins(ctx)
	h := &Host{cfg: cfg}
	for _, p := range approved {
		h.ids = append(h.ids, p.ID)
	}
	return h, err
}

// Run keeps the plugins running until ctx ends. It returns when all have
// stopped. No plugin can make it fail.
func (h *Host) Run(ctx context.Context) {
	var running sync.WaitGroup
	for _, id := range h.ids {
		running.Go(func() {
			(&life{host: h, id: id, logger: h.cfg.Logger.With("plugin", id)}).run(ctx)
		})
	}
	running.Wait()
}

// refusal is a reason not to start a plugin again: the next time would end in
// the same way.
type refusal struct{ error }

func refuse(format string, args ...any) error { return refusal{fmt.Errorf(format, args...)} }

// life is one plugin over all its processes.
type life struct {
	host    *Host
	id      string
	version string
	logger  *slog.Logger
}

func (l *life) run(ctx context.Context) {
	crashes := 0
	for ctx.Err() == nil {
		steady, err := l.once(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.As(err, new(refusal)) {
			l.report(ctx, events.PluginStateStateDisabled, err.Error())
			return
		}
		if steady {
			crashes = 0
		}
		crashes++
		l.report(ctx, events.PluginStateStateCrashed, err.Error())
		if crashes == maxCrashes {
			l.report(ctx, events.PluginStateStateDisabled, fmt.Sprintf("it crashed %d times in a row; the Hub tries again at its next start", crashes))
			return
		}
		select {
		case <-l.after(backoff << (crashes - 1)):
		case <-ctx.Done():
		}
	}
}

func (l *life) after(d time.Duration) <-chan time.Time {
	return l.host.cfg.Clock.At(l.host.cfg.Clock.Now().Add(d))
}

// report writes a change of the plugin's state to the log.
func (l *life) report(ctx context.Context, state events.PluginStateState, reason string) {
	change := events.PluginState{PluginID: l.id, Version: l.version, State: state}
	if reason = cleantext.Line(reason, maxText); reason != "" {
		change.Reason = &reason
	}
	l.logger.Info("plugin "+string(state), "version", l.version, "reason", reason)
	// The Hub may be stopping: the change happened all the same.
	if _, err := l.host.cfg.Store.Append(context.WithoutCancel(ctx), "plugin/"+l.id, events.EventTypePluginState, change); err != nil {
		l.logger.Error("cannot record the plugin's state", "state", state, "error", err)
	}
}

// load returns the plugin as the user approved it, if its manifest is still that
// one.
func (l *life) load(ctx context.Context) (Package, error) {
	l.version = "unknown"
	approved, err := l.host.cfg.Store.Plugin(ctx, l.id)
	if errors.Is(err, store.ErrNoPlugin) {
		return Package{}, refuse("its approval was removed")
	} else if err != nil {
		return Package{}, fmt.Errorf("cannot read its approval: %w", err)
	}
	p, err := parse(approved.Dir, approved.Manifest)
	if err != nil {
		return Package{}, refuse("the approved manifest is not valid for this Hub: %w", err)
	}
	l.version = p.Manifest.Version
	if err := p.supported(); err != nil {
		return Package{}, refusal{err}
	}
	now, err := readManifest(approved.Dir)
	if err != nil {
		return Package{}, refuse("cannot read its manifest: %w", err)
	}
	if !bytes.Equal(now, approved.Manifest) {
		return Package{}, refuse("%s is not the one that was approved; approve the plugin again", ManifestFile)
	}
	return p, nil
}

// once runs the plugin's process until it ends, breaks a rule or ctx ends. It
// tells whether the plugin was ready for long enough to forget earlier crashes.
func (l *life) once(ctx context.Context) (steady bool, err error) {
	p, err := l.load(ctx)
	if err != nil {
		return false, err
	}
	l.report(ctx, events.PluginStateStateStarting, "")
	proc, err := start(p, l.host.cfg.Clock, l.logger)
	if err != nil {
		return false, err
	}
	granted := plugin.Permissions{}
	if p.Manifest.Permissions != nil {
		granted = *p.Manifest.Permissions
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	failed := &budget{clock: l.host.cfg.Clock, logger: l.logger}
	c := connect(proc.stdin, proc.stdout, l.host.cfg.Clock, func(params plugin.HubCallParams) (any, error) {
		result, err := l.host.hubCall(ctx, granted, params)
		if err != nil {
			failed.info("hub.call failed", "api", cleantext.Line(params.Api, maxText), "error", cleantext.Line(err.Error(), maxText))
		}
		return result, err
	})
	var since time.Time
	err = l.serve(ctx, p, granted, proc, c, &since)
	steady = !since.IsZero() && l.host.cfg.Clock.Now().Sub(since) >= steadyTime
	c.end(errEnded)
	if state := proc.stop(); errors.Is(err, errEnded) {
		err = fmt.Errorf("%w: %s", err, state)
	}
	return steady, err
}

// serve starts the plugin's session, registers it and watches its health. It
// sets since when the plugin is ready.
func (l *life) serve(ctx context.Context, p Package, granted plugin.Permissions, proc *process, c *conn, since *time.Time) error {
	var hello plugin.InitializeResult
	if err := c.call(ctx, plugin.MethodInitialize, plugin.InitializeParams{ProtocolVersion: p.Manifest.ProtocolVersion, Granted: granted}, &hello, startTime); err != nil {
		return err
	}
	if hello.ID != p.Manifest.ID || hello.Version != p.Manifest.Version {
		return refuse("it says that it is %s %s, and its manifest says %s %s", hello.ID, hello.Version, p.Manifest.ID, p.Manifest.Version)
	}
	var wants plugin.Registration
	if err := c.call(ctx, plugin.MethodRegister, plugin.EmptyParams{}, &wants, startTime); err != nil {
		return err
	}
	for _, event := range wants.Subscriptions {
		if !slices.Contains(p.Manifest.Subscribes, event) {
			return refuse("it registers for the event %s, which its manifest does not declare", event)
		}
	}
	for _, hook := range wants.Hooks { // Read approves no manifest that declares one
		return refuse("it registers the hook %s, which its manifest does not declare", hook.On)
	}
	remove, err := l.host.cfg.Registry.Subscribe(subscriber{"plugin/" + l.id, wants.Subscriptions, c})
	if err != nil {
		return err
	}
	defer remove()
	l.report(ctx, events.PluginStateStateReady, "")
	*since = l.host.cfg.Clock.Now()
	for {
		select {
		case <-l.after(pingEvery):
			if err := c.call(ctx, plugin.MethodPing, plugin.EmptyParams{}, new(plugin.EmptyParams), pingTime); err != nil && ctx.Err() == nil {
				return err
			}
		case <-c.done:
			return c.err
		case <-ctx.Done():
			remove()
			late := l.after(stopTime)
			// Whatever it answers, it has the whole time to exit by itself.
			_ = c.call(context.WithoutCancel(ctx), plugin.MethodShutdown, plugin.EmptyParams{}, new(plugin.EmptyParams), stopTime)
			proc.waitExit(late)
			return ctx.Err()
		}
	}
}

// subscriber is the adapter between the registry and a plugin.
type subscriber struct {
	name   string
	events []events.EventType
	conn   *conn
}

func (s subscriber) Name() string               { return s.name }
func (s subscriber) Events() []events.EventType { return s.events }
func (s subscriber) Deliver(ctx context.Context, ev events.Event) error {
	return s.conn.notify(ctx, plugin.MethodEvent, ev)
}
