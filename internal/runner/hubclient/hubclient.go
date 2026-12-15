// Package hubclient is the runner's side of the Hub connection: it says hello,
// takes leases, keeps them alive with heartbeats, and delivers the events and
// the result of each task, across reconnects, until the Hub has stored them.
// What a task does is the Executor's business.
package hubclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/huburl"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// Why the context of a task ended, see context.Cause. Any other cause means
// that the runner stops.
var (
	// ErrCancelled: the Hub asked to stop the task. The Executor may still emit
	// events, and its result is reported.
	ErrCancelled = errors.New("the task was cancelled")
	// ErrLeaseLost: the task belongs to this runner no longer, or soon will not.
	// All that it started must end at once, because the Hub gives it to another
	// runner one heartbeat later. Nothing it still produces is reported.
	ErrLeaseLost = errors.New("the lease was lost")
	// ErrBufferFull: the unacknowledged events of the lease reached the
	// configured cap. The event was not recorded; the task can go on.
	ErrBufferFull = errors.New("the event buffer is full")
)

// Task is a leased task.
type Task struct {
	ID      string
	LeaseID string // new for each attempt
	Attempt int    // starts at 1
	Spec    runner.TaskSpec
	// Held reports whether the runner surely holds the lease at this moment. Ask
	// before the task starts something that has an effect elsewhere: after a machine
	// sleep, Held is false at once, and the context ends a moment later.
	Held func() bool
}

// Result is how a task ended. Summary and Artifacts go to whoever started it.
type Result struct {
	Status    runner.TaskDoneStatus
	Summary   string
	Artifacts []string
}

// Executor runs tasks. Execute is called in a goroutine of its own for each
// task, at most Hello.Slots at a time and never twice at once for one task. Its
// slot is free when it returns, so it must stop soon after ctx ends.
//
// emit reports an event of the task. It stamps the id and the seq and returns
// without waiting for the Hub. It fails for an event that the schema forbids
// and for a type that runnerproto.RunnerMayWrite refuses; the task can go on
// after that. It also fails with ErrLeaseLost, and with ErrBufferFull when the
// events not yet acknowledged by the Hub reach Config.MaxBufferedBytes.
//
// An error from Execute reports the task as failed, or as cancelled when the
// Hub had asked for that, with the error's text as the summary.
type Executor interface {
	Execute(ctx context.Context, task Task, emit func(events.Body) error) (Result, error)
}

// Config configures a Client. Every field but HTTPClient is required.
type Config struct {
	// URL is the Hub's base URL, for example https://hub.example.
	URL string
	// Token is the runner's token. It belongs to Hello.RunnerID.
	Token    string
	Hello    runner.Hello
	Executor Executor
	Clock    clock.Clock
	Logger   *slog.Logger
	// HTTPClient opens the connection, for example with another root
	// certificate. Its CheckRedirect is not used: no redirect is followed.
	HTTPClient *http.Client
	// FrameID returns the id of each message frame, including the hello that
	// New validates. nil uses a new ULID from the real clock. It can be called
	// from more than one goroutine, so it must be safe for concurrent use.
	FrameID func() events.Ulid
	// MaxBufferedBytes caps the unacknowledged events kept for one lease.
	// 0 uses 16 MiB. An event that would pass the cap fails with ErrBufferFull.
	MaxBufferedBytes int
}

const (
	minBackoff              = time.Second
	maxBackoff              = 30 * time.Second
	defaultMaxBufferedBytes = 16 << 20
	// ioTimeout bounds dialling, the welcome, one write and one ping.
	ioTimeout = 10 * time.Second
	// The loopback transport keeps the default transport's dial and idle
	// limits while bypassing proxies.
	loopbackDialTimeout     = 30 * time.Second
	loopbackKeepAlive       = 30 * time.Second
	loopbackMaxIdleConns    = 100
	loopbackIdleConnTimeout = 90 * time.Second
)

// Client is one runner's connection to its Hub.
type Client struct {
	cfg          Config
	url          string
	http         *http.Client
	wake         chan struct{} // there may be something to send
	leaseChanged chan struct{} // a lease was taken or dropped

	mu      sync.Mutex
	leases  []*lease // held, oldest first
	stopMu  sync.Mutex
	stop    context.CancelCauseFunc
	fatal   error
	rejects []runner.LeaseReject
	running map[string]bool // ids of the tasks that execute, also with a lost lease
	// seen holds the lease ids that this connection has already taken. A
	// delayed duplicate offer for a finished and acknowledged task must not
	// start it again.
	seen map[string]struct{}
	// cancelled holds lease ids whose task.cancel arrived before their offer,
	// so a stale offer that follows cannot start the task.
	cancelled map[string]struct{}
	beat      time.Duration // between heartbeats, from the welcome
	heard     time.Time     // when the newest message that the Hub answered was sent
	tasks     sync.WaitGroup
}

// lease is a task this runner holds, until the Hub has its result. The frames
// stay here until the Hub acknowledges them, so a new connection can send them
// again. Client.mu guards it.
type lease struct {
	Task
	cancel context.CancelCauseFunc
	lost   bool
	seq    int     // last one stamped
	events []frame // not acknowledged
	bytes  int     // total length of events
	done   []byte  // nil while the task runs
	// deadline is when the runner stops the task unless the Hub answers another
	// heartbeat before, see leaseEnd. It is on the wall clock.
	deadline time.Time

	// What this connection has sent.
	sentAccept, sentDone bool
	sentSeq              int
}

type frame struct {
	seq  int
	data []byte
}

// New checks the configuration and returns a Client.
func New(cfg Config) (*Client, error) {
	if cfg.Token == "" || cfg.Executor == nil || cfg.Clock == nil || cfg.Logger == nil {
		return nil, errors.New("hubclient: Token, Executor, Clock and Logger are required")
	}
	u, err := huburl.Parse(cfg.URL)
	if err != nil {
		return nil, err
	}
	if _, err := encode(cfg, cfg.Hello); err != nil {
		return nil, err
	}
	// A redirect could take the token to another server, or out of TLS.
	httpClient := http.Client{}
	if cfg.HTTPClient != nil {
		httpClient = *cfg.HTTPClient
	}
	// Plaintext to loopback is allowed, but a proxy in the environment or the
	// caller's transport must not see the token: use a fresh direct transport and
	// ignore the caller's transport for this case.
	if scheme := strings.ToLower(u.Scheme); scheme == "http" || scheme == "ws" {
		httpClient.Transport = newLoopbackTransport()
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{cfg: cfg, url: u.JoinPath(runnerproto.Path).String(), http: &httpClient,
		wake: make(chan struct{}, 1), leaseChanged: make(chan struct{}, 1),
		running: map[string]bool{}, seen: map[string]struct{}{}, cancelled: map[string]struct{}{}}, nil
}

// invalidFrameID is returned when the configured FrameID source does not give
// a ULID. Unlike a payload schema error, it breaks every outgoing frame.
type invalidFrameID struct{ id events.Ulid }

func (e invalidFrameID) Error() string {
	return fmt.Sprintf("hubclient: FrameID returned %q, want a ULID", e.id)
}

func encode(cfg Config, data any) ([]byte, error) {
	if cfg.FrameID == nil {
		return runnerproto.Encode(data)
	}
	id := cfg.FrameID()
	if !runnerproto.ValidID(id) {
		return nil, invalidFrameID{id}
	}
	return runnerproto.EncodeWithID(data, id)
}

// encode encodes an outgoing frame and fails the client when the configured
// frame ID source is invalid: a new connection would fail the same way.
func (c *Client) encode(data any) ([]byte, error) {
	raw, err := encode(c.cfg, data)
	if err != nil {
		var badID invalidFrameID
		if errors.As(err, &badID) {
			return nil, c.fail(err)
		}
		return nil, err
	}
	return raw, nil
}

// fail ends Run with err, closing the current connection after a frame could
// not be encoded. Only the first failure is kept.
func (c *Client) fail(err error) error {
	permanentErr := permanent{err}
	c.stopMu.Lock()
	if c.fatal == nil {
		c.fatal = permanentErr
	}
	stop := c.stop
	c.stopMu.Unlock()
	if stop != nil {
		stop(permanentErr)
	}
	return permanentErr
}

func (c *Client) fatalError() error {
	c.stopMu.Lock()
	defer c.stopMu.Unlock()
	return c.fatal
}

func loopbackDialer() *net.Dialer {
	return &net.Dialer{Timeout: loopbackDialTimeout, KeepAlive: loopbackKeepAlive}
}

func newLoopbackTransport() *http.Transport {
	return &http.Transport{
		Proxy:           nil,
		DialContext:     loopbackDialer().DialContext,
		MaxIdleConns:    loopbackMaxIdleConns,
		IdleConnTimeout: loopbackIdleConnTimeout,
	}
}

// permanent is an error that a new connection would only meet again.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

// Run stays connected to the Hub until ctx ends, which returns nil, or until
// the Hub refuses this runner. It returns when every Executor has.
func (c *Client) Run(ctx context.Context) error {
	ctx, stop := context.WithCancelCause(ctx)
	c.stopMu.Lock()
	c.stop = stop
	c.stopMu.Unlock()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.watchLeases(ctx)
	}()
	defer func() {
		stop(nil)
		<-watched
		c.tasks.Wait()
		c.stopMu.Lock()
		c.stop = nil
		c.stopMu.Unlock()
	}()
	backoff := minBackoff
	for {
		c.expireLeases(c.cfg.Clock.Now())
		welcomed, err := c.connect(ctx)
		if fatal := c.fatalError(); fatal != nil {
			return fatal
		}
		if ctx.Err() != nil {
			return nil
		}
		if errors.As(err, new(permanent)) {
			return err
		}
		if welcomed {
			backoff = minBackoff
		}
		delay := retryDelay(backoff)
		c.cfg.Logger.Warn("no connection to the Hub", "error", err, "retryIn", delay)
		retryAt := wall(c.cfg.Clock.Now()).Add(delay)
		for {
			wake := retryAt
			if deadline := c.earliestDeadline(); !deadline.IsZero() && deadline.Before(wake) {
				wake = deadline
			}
			select {
			case <-ctx.Done():
				if fatal := c.fatalError(); fatal != nil {
					return fatal
				}
				return nil
			case <-c.cfg.Clock.At(wake):
			}
			now := wall(c.cfg.Clock.Now())
			c.expireLeases(now)
			if !now.Before(retryAt) {
				break
			}
		}
		backoff = min(2*backoff, maxBackoff)
	}
}

// connect serves one connection until it ends, and reports whether the Hub had
// accepted the runner.
func (c *Client) connect(ctx context.Context) (welcomed bool, err error) {
	hello := wall(c.cfg.Clock.Now()) // no later than when the hello is sent
	ws, welcome, err := c.dial(ctx)
	if err != nil {
		return false, err
	}
	defer ws.CloseNow() //nolint:errcheck // it only matters when the next dial fails
	c.cfg.Logger.Info("connected to the Hub", "slots", welcome.Config.Slots)

	c.mu.Lock()
	c.beat, c.heard = time.Duration(welcome.Config.HeartbeatMs)*time.Millisecond, hello
	for _, l := range c.leases {
		// A Hub that now has a shorter heartbeat also keeps the lease for less time.
		if end := c.leaseEnd(hello); end.Before(l.deadline) {
			l.deadline = end
		}
		l.sentAccept, l.sentDone, l.sentSeq = false, false, 0
	}
	c.rejects = nil    // the Hub ends an offer that nobody accepts
	clear(c.seen)      // lease ids are unique to one connection's offers
	clear(c.cancelled) // and so are their cancels
	for _, l := range c.leases {
		c.seen[l.LeaseID] = struct{}{} // also remember held leases through their ack
	}
	c.mu.Unlock()
	c.pokeLeases()

	connCtx, end := context.WithCancelCause(ctx)
	defer end(nil)
	written := make(chan struct{})
	go func() {
		defer close(written)
		end(c.write(connCtx, ws))
	}()
	err = c.read(ctx, connCtx, ws)
	if cause := context.Cause(connCtx); cause != nil && !errors.As(err, new(permanent)) {
		err = cause
	}
	end(err)
	<-written
	return true, err
}

func (c *Client) dial(ctx context.Context) (*websocket.Conn, *runner.Welcome, error) {
	ctx, cancel := context.WithTimeout(ctx, ioTimeout)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, c.url, &websocket.DialOptions{
		HTTPClient:   c.http,
		Subprotocols: runnerproto.Subprotocols,
		HTTPHeader:   http.Header{"Authorization": {"Bearer " + c.cfg.Token}},
	})
	if err != nil {
		if resp != nil && resp.StatusCode/100 == 3 {
			return nil, nil, fmt.Errorf("the Hub's URL answers with a redirect (%d), which is not followed: set the URL of the Hub itself", resp.StatusCode)
		}
		if resp != nil && slices.Contains([]int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden}, resp.StatusCode) {
			err = permanent{fmt.Errorf("the Hub refuses this runner: %w", err)}
		}
		return nil, nil, err
	}
	ws.SetReadLimit(runnerproto.MaxMessageBytes)
	welcome, err := c.greet(ctx, ws)
	if err != nil {
		return nil, nil, errors.Join(err, ws.CloseNow())
	}
	return ws, welcome, nil
}

func (c *Client) greet(ctx context.Context, ws *websocket.Conn) (*runner.Welcome, error) {
	hello, err := c.encode(c.cfg.Hello)
	if err != nil {
		return nil, c.fail(err)
	}
	if err := ws.Write(ctx, websocket.MessageText, hello); err != nil {
		return nil, err
	}
	data, err := receive(ctx, ws)
	if err != nil {
		return nil, err
	}
	welcome, ok := data.(*runner.Welcome)
	if !ok {
		return nil, permanent{fmt.Errorf("the Hub answered hello with %T", data)}
	}
	return welcome, nil
}

// receive reads one message. When the Hub ends the connection because of what
// this runner sent or is, or sends what this runner cannot read, a new
// connection would not help.
func receive(ctx context.Context, ws *websocket.Conn) (any, error) {
	_, raw, err := ws.Read(ctx)
	if websocket.CloseStatus(err) == websocket.StatusPolicyViolation {
		return nil, permanent{fmt.Errorf("the Hub refuses this runner: %w", err)}
	}
	if err != nil {
		return nil, err
	}
	data, err := runnerproto.Decode(raw)
	if err != nil {
		return nil, permanent{err}
	}
	return data, nil
}
