package hubclient_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

func TestBufferedEventsAreCappedWhileOffline(t *testing.T) {
	f := newFakeHub(t)
	fake := clock.NewFake(epoch)
	calls, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1),
		Clock: fake, MaxBufferedBytes: 1000})
	p := f.welcome()
	expect[runner.Heartbeat](p)
	task := newID()
	p.offer(task, 0)
	run := get(t, calls, "call")
	expect[runner.LeaseAccept](p)
	if err := p.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}

	payload := strings.Repeat("x", 400)
	var buffered int
	for {
		err := run.emit(delta(payload))
		if errors.Is(err, hubclient.ErrBufferFull) {
			break
		}
		if err != nil {
			t.Fatalf("emit after %d events: %v", buffered, err)
		}
		buffered++
		if buffered > 10 {
			t.Fatal("the event buffer has no cap")
		}
	}
	if buffered == 0 {
		t.Error("the cap refused the first event of an empty buffer")
	}

	run.end(hubclient.Result{}, context.Canceled)
	stop()
	if err := get(t, ended, "end of Run"); err != nil {
		t.Error(err)
	}
}

func TestLeaseEndsLocallyAfterLongOfflineOrSleep(t *testing.T) {
	f := newFakeHub(t)
	fake := clock.NewFake(epoch)
	calls, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1), Clock: fake})
	p := f.welcome()
	expect[runner.Heartbeat](p)
	p.offer(newID(), 0)
	run := get(t, calls, "call")
	expect[runner.LeaseAccept](p)
	if err := p.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}

	// One jump stands for a machine sleep: the lease time has passed with no
	// contact with the Hub.
	fake.Advance(time.Hour)
	get(t, run.ctx.Done(), "end of the task")
	if cause := context.Cause(run.ctx); !errors.Is(cause, hubclient.ErrLeaseLost) {
		t.Errorf("cause is %v, want ErrLeaseLost", cause)
	}
	if err := run.emit(delta("late")); !errors.Is(err, hubclient.ErrLeaseLost) {
		t.Errorf("emit returned %v", err)
	}

	run.end(hubclient.Result{}, context.Canceled)
	stop()
	if err := get(t, ended, "end of Run"); err != nil {
		t.Error(err)
	}
}

func TestSleepEndsALeaseOnALiveConnection(t *testing.T) {
	f := newFakeHub(t)
	fake := clock.NewFake(epoch)
	calls, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1), Clock: fake})
	p := f.welcome()
	expect[runner.Heartbeat](p)
	task := newID()
	p.offer(task, 0)
	run := get(t, calls, "call")
	expect[runner.LeaseAccept](p)

	fake.Advance(16 * time.Second) // longer than the lease, in one jump
	get(t, run.ctx.Done(), "end of the task")
	if cause := context.Cause(run.ctx); !errors.Is(cause, hubclient.ErrLeaseLost) {
		t.Errorf("cause is %v, want ErrLeaseLost", cause)
	}
	if got := expect[runner.Heartbeat](p); len(got.Leases) != 0 {
		t.Errorf("heartbeat still lists leases %v", got.Leases)
	}

	run.end(hubclient.Result{}, context.Canceled)
	stop()
	if err := get(t, ended, "end of Run"); err != nil {
		t.Error(err)
	}
}

func TestRepeatedOfferForTheSameLeaseIsIgnored(t *testing.T) {
	f := newFakeHub(t)
	fake := clock.NewFake(epoch)
	calls, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1), Clock: fake})
	p := f.welcome()
	expect[runner.Heartbeat](p)
	task := newID()
	lease := p.offer(task, 0)
	run := get(t, calls, "call")
	expect[runner.LeaseAccept](p)

	p.send(runner.LeaseOffer{TaskID: task, LeaseID: lease, Attempt: 1, LeaseTtlMs: 15000, LastSeq: 0, Spec: spec()})
	fake.Advance(5 * time.Second)
	if beat := expect[runner.Heartbeat](p); len(beat.Leases) != 1 || beat.Leases[0] != lease {
		t.Errorf("heartbeat has %v, want only %s", beat.Leases, lease)
	}

	run.end(hubclient.Result{Status: runner.TaskDoneStatusDone}, nil)
	stop()
	if err := get(t, ended, "end of Run"); err != nil {
		t.Error(err)
	}
}

func TestRepeatedOfferAfterAcknowledgedResultIsIgnored(t *testing.T) {
	f := newFakeHub(t)
	fake := clock.NewFake(epoch)
	calls, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 2), Clock: fake})
	p := f.welcome()
	expect[runner.Heartbeat](p)

	oldTask := newID()
	oldLease := p.offer(oldTask, 0)
	oldRun := get(t, calls, "first call")
	expect[runner.LeaseAccept](p)
	oldRun.end(hubclient.Result{Status: runner.TaskDoneStatusDone}, nil)
	expect[runner.TaskDone](p)
	p.send(runner.TaskAck{LeaseID: oldLease})

	otherTask := newID()
	otherLease := p.offer(otherTask, 0)
	otherRun := get(t, calls, "second call")
	if got := expect[runner.LeaseAccept](p); got.LeaseID != otherLease {
		t.Fatalf("accepted %s, want %s", got.LeaseID, otherLease)
	}

	p.send(runner.LeaseOffer{TaskID: oldTask, LeaseID: oldLease, Attempt: 1, LeaseTtlMs: 15000, LastSeq: 0, Spec: spec()})
	nextTask := newID()
	nextLease := p.offer(nextTask, 0)
	nextRun := get(t, calls, "third call")
	if nextRun.task.ID != string(nextTask) {
		t.Fatalf("started task %s, want %s: the old lease ran again", nextRun.task.ID, nextTask)
	}
	if got := expect[runner.LeaseAccept](p); got.LeaseID != nextLease {
		t.Fatalf("accepted %s, want %s", got.LeaseID, nextLease)
	}

	otherRun.end(hubclient.Result{}, context.Canceled)
	nextRun.end(hubclient.Result{}, context.Canceled)
	stop()
	if err := get(t, ended, "end of Run"); err != nil {
		t.Error(err)
	}
}

func TestCancelBeforeResentOfferDoesNotStartWork(t *testing.T) {
	f := newFakeHub(t)
	fake := clock.NewFake(epoch)
	calls, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1), Clock: fake})
	p := f.welcome()
	expect[runner.Heartbeat](p)

	staleTask, staleLease := newID(), newID()
	// The Hub snapshotted a resend, then CancelTask queued the cancel before
	// the stale offer went out.
	p.send(runner.TaskCancel{LeaseID: staleLease})
	p.send(runner.LeaseOffer{TaskID: staleTask, LeaseID: staleLease, Attempt: 1, LeaseTtlMs: 15000, LastSeq: 0, Spec: spec()})
	nextTask := newID()
	nextLease := p.offer(nextTask, 0)

	if got := expect[runner.LeaseReject](p); got.LeaseID != staleLease {
		t.Fatalf("rejected %s, want the cancelled lease %s", got.LeaseID, staleLease)
	}
	run := get(t, calls, "call")
	if run.task.ID != string(nextTask) {
		t.Fatalf("started task %s, want %s: the cancelled lease ran", run.task.ID, nextTask)
	}
	if got := expect[runner.LeaseAccept](p); got.LeaseID != nextLease {
		t.Fatalf("accepted %s, want %s", got.LeaseID, nextLease)
	}

	run.end(hubclient.Result{}, context.Canceled)
	stop()
	if err := get(t, ended, "end of Run"); err != nil {
		t.Error(err)
	}
}

// retryClock signals when the client arms its first reconnect wait, so the
// test can move the clock onto the dial without polling.
type retryClock struct {
	*clock.Fake
	armed chan struct{}
}

func (c *retryClock) At(t time.Time) <-chan time.Time {
	ch := c.Fake.At(t)
	if t.After(epoch) && !t.After(epoch.Add(time.Second)) {
		select {
		case c.armed <- struct{}{}:
		default:
		}
	}
	return ch
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLeaseExpiresDuringStalledReconnectDial(t *testing.T) {
	fake := &retryClock{Fake: clock.NewFake(epoch), armed: make(chan struct{}, 1)}
	conns := make(chan *peer, 1)
	dialling := make(chan struct{})
	release := make(chan struct{})
	stopServer := make(chan struct{})
	var dialOnce sync.Once
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: runnerproto.Subprotocols})
		if err != nil {
			t.Error(err)
			return
		}
		conns <- &peer{t, ws, ws.Subprotocol()}
		<-stopServer
		_ = ws.CloseNow()
	}))
	var releaseOnce sync.Once
	releaseDial := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		releaseDial()
		close(stopServer)
		srv.Close()
	})

	// The first handshake reaches the server. The second blocks here and
	// ignores the dial's context timeout, so only the lease watcher can end
	// the task while the dial is stalled.
	baseTransport := srv.Client().Transport
	var requests atomic.Int32
	httpClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if requests.Add(1) == 1 {
			return baseTransport.RoundTrip(req)
		}
		dialOnce.Do(func() { close(dialling) })
		<-release
		return nil, errors.New("dial stalled")
	})}

	calls, ended, stop := client(t, hubclient.Config{URL: srv.URL, Token: "t", Hello: hello(string(newID()), 1),
		Clock: fake, HTTPClient: httpClient})
	p := get(t, conns, "first connection")
	expect[runner.Hello](p)
	p.send(runner.Welcome{Config: runner.Config{HeartbeatMs: 5000, Slots: 1}})
	expect[runner.Heartbeat](p)
	p.offer(newID(), 0)
	run := get(t, calls, "call")
	expect[runner.LeaseAccept](p)
	if err := p.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}

	get(t, fake.armed, "reconnect wait armed")
	fake.Advance(time.Second) // past the initial backoff, before the lease deadline, two heartbeats after the first one
	get(t, dialling, "stalled reconnect dial")
	select {
	case <-run.ctx.Done():
		t.Fatal("task was cancelled before the lease deadline")
	default:
	}
	fake.Advance(9*time.Second - time.Nanosecond)
	select {
	case <-run.ctx.Done():
		t.Fatal("task was cancelled before the lease deadline")
	default:
	}
	fake.Advance(time.Nanosecond) // one heartbeat before the Hub ends the lease
	get(t, run.ctx.Done(), "task cancelled at the lease deadline")
	if cause := context.Cause(run.ctx); !errors.Is(cause, hubclient.ErrLeaseLost) {
		t.Errorf("cause is %v, want ErrLeaseLost", cause)
	}
	if err := run.emit(delta("late")); !errors.Is(err, hubclient.ErrLeaseLost) {
		t.Errorf("emit returned %v, want ErrLeaseLost", err)
	}

	releaseDial()
	run.end(hubclient.Result{}, context.Canceled)
	stop()
	if err := get(t, ended, "end of Run"); err != nil {
		t.Error(err)
	}
}
