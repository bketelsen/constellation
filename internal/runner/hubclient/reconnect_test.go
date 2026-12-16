package hubclient_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

func listen(address string) (net.Listener, error) { return net.Listen("tcp", address) }

func TestUnacknowledgedWorkIsSentAgain(t *testing.T) {
	f, fake := newFakeHub(t), clock.NewFake(epoch)
	calls, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1), Clock: fake})
	p := f.welcome()
	if beat := expect[runner.Heartbeat](p); len(beat.Leases) != 0 {
		t.Errorf("first heartbeat has %v", beat.Leases)
	}
	lease := p.offer(newID(), 7) // an earlier attempt wrote 7 events
	run := get(t, calls, "call")
	if got := expect[runner.LeaseAccept](p); got.LeaseID != lease {
		t.Errorf("accepted %s, want %s", got.LeaseID, lease)
	}
	for _, text := range []string{"a", "b", "c"} {
		if err := run.emit(delta(text)); err != nil {
			t.Fatal(err)
		}
	}
	var sent []events.Event
	for seq := 8; seq <= 10; seq++ {
		got := expect[runner.TaskEvent](p)
		if got.LeaseID != lease || got.Event.Seq != seq || got.Event.Stream != "task/"+run.task.ID {
			t.Errorf("got %+v, want seq %d", got, seq)
		}
		sent = append(sent, got.Event)
	}
	p.send(runner.EventAck{LeaseID: lease, Seq: 8})
	run.end(hubclient.Result{Status: runner.TaskDoneStatusDone}, nil)
	expect[runner.TaskDone](p)
	if err := p.ws.CloseNow(); err != nil { // before the Hub acknowledged it
		t.Fatal(err)
	}

	p = reconnect(t, f, fake)
	if beat := expect[runner.Heartbeat](p); len(beat.Leases) != 1 || beat.Leases[0] != lease {
		t.Errorf("heartbeat has %v, want %s", beat.Leases, lease)
	}
	expect[runner.LeaseAccept](p)
	for _, want := range sent[1:] {
		if got := expect[runner.TaskEvent](p); got.Event.ID != want.ID || got.Event.Seq != want.Seq {
			t.Errorf("got %+v, want %+v", got.Event, want)
		}
	}
	if got := expect[runner.TaskDone](p); got.Status != runner.TaskDoneStatusDone || got.Artifacts == nil {
		t.Errorf("got %+v", got)
	}
	p.send(runner.TaskAck{LeaseID: lease})
	p.offer(newID(), 0) // the slot is free again
	run = get(t, calls, "call")
	expect[runner.LeaseAccept](p)
	fake.Advance(5 * time.Second)
	if beat := expect[runner.Heartbeat](p); len(beat.Leases) != 1 || string(beat.Leases[0]) != run.task.LeaseID {
		t.Errorf("heartbeat has %v, want only %s", beat.Leases, run.task.LeaseID)
	}

	stop()
	get(t, run.ctx.Done(), "end of the task")
	select {
	case err := <-ended:
		t.Errorf("Run returned %v before its Executor", err)
	default:
	}
	run.end(hubclient.Result{}, context.Canceled)
	if err := get(t, ended, "end of Run"); err != nil {
		t.Error(err)
	}
}

// reconnect moves the clock until the client has dialled again.
func reconnect(t *testing.T, f *fakeHub, fake *clock.Fake) *peer {
	t.Helper()
	for {
		select {
		case p := <-f.conns:
			f.conns <- p
			return f.welcome()
		case <-time.After(time.Millisecond):
			fake.Advance(time.Second)
		}
	}
}

func TestLostLeaseStopsTheTask(t *testing.T) {
	f := newFakeHub(t)
	calls, _, _ := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1), Clock: clock.NewFake(epoch)})
	p := f.welcome()
	expect[runner.Heartbeat](p)
	task := newID()
	lease := p.offer(task, 0)
	run := get(t, calls, "call")
	expect[runner.LeaseAccept](p)
	p.send(runner.LeaseLost{LeaseID: lease})
	get(t, run.ctx.Done(), "end of the task")
	if cause := context.Cause(run.ctx); !errors.Is(cause, hubclient.ErrLeaseLost) {
		t.Errorf("cause is %v", cause)
	}
	if err := run.emit(delta("late")); !errors.Is(err, hubclient.ErrLeaseLost) {
		t.Errorf("emit returned %v", err)
	}

	// The task has not stopped yet, so its slot and its workspace are in use.
	for _, tc := range []struct {
		task   events.Ulid
		reason string
	}{{task, "an earlier attempt is still stopping"}, {newID(), "no free slot"}} {
		refused := p.offer(tc.task, 0)
		if got := expect[runner.LeaseReject](p); got.LeaseID != refused || got.Reason != tc.reason {
			t.Errorf("got %+v, want %s", got, tc.reason)
		}
	}
	run.end(hubclient.Result{Status: runner.TaskDoneStatusDone, Summary: "late"}, nil)
	for { // nothing about the old lease comes, but the slot takes a moment to be free
		again := p.offer(task, 0)
		switch m := p.read().(type) {
		case *runner.LeaseReject:
			continue
		case *runner.LeaseAccept:
			if m.LeaseID != again {
				t.Errorf("accepted %s, want %s", m.LeaseID, again)
			}
		default:
			t.Fatalf("got %T %+v", m, m)
		}
		break
	}
	run = get(t, calls, "call")

	// A result that cannot be sent still ends the task.
	run.end(hubclient.Result{Status: "perhaps"}, nil)
	if got := expect[runner.TaskDone](p); got.Status != runner.TaskDoneStatusFailed || !strings.Contains(got.Summary, "cannot be sent") {
		t.Errorf("got %+v", got)
	}
}

func TestClientOffersV2AndFallsBackToV1(t *testing.T) {
	for _, tc := range []struct {
		name      string
		server    []string
		negotiate string
	}{
		{"new Hub prefers v2", []string{runnerproto.SubprotocolV2, runnerproto.SubprotocolV1}, runnerproto.SubprotocolV2},
		{"old Hub falls back to v1", []string{runnerproto.SubprotocolV1}, runnerproto.SubprotocolV1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHubWith(t, tc.server...)
			_, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1), Clock: clock.NewFake(epoch)})
			p := f.welcome()
			if p.protocol != tc.negotiate {
				t.Errorf("negotiated %q, want %q", p.protocol, tc.negotiate)
			}
			stop()
			if err := get(t, ended, "end of Run"); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestPermanentRefusalsEndRun(t *testing.T) {
	refuse := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", status) }
	}
	for name, handler := range map[string]http.HandlerFunc{
		"wrong protocol": refuse(http.StatusBadRequest),
		"wrong token":    refuse(http.StatusUnauthorized),
		"client token":   refuse(http.StatusForbidden),
		"refused hello": func(w http.ResponseWriter, r *http.Request) {
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: runnerproto.Subprotocols})
			if err == nil {
				_ = ws.Close(websocket.StatusPolicyViolation, "no")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(handler)
			defer srv.Close()
			_, ended, _ := client(t, hubclient.Config{URL: srv.URL, Token: "a-token", Hello: hello(string(newID()), 1), Clock: clock.NewFake(epoch)})
			if err := get(t, ended, "end of Run"); err == nil || strings.Contains(err.Error(), "a-token") {
				t.Errorf("Run returned %v", err)
			}
		})
	}
}

func TestClientWaitsForAHubThatIsDown(t *testing.T) {
	ln, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	_, ended, stop := client(t, hubclient.Config{URL: "http://" + address, Token: "t", Hello: hello(string(newID()), 1), Clock: clock.NewFake(epoch)})
	stop()
	if err := get(t, ended, "end of Run"); err != nil {
		t.Errorf("Run returned %v", err)
	}
}

// The Hub can offer the next task before it answers the result of the last one,
// or before it says that a lease is lost.
func TestOfferOvertakesOtherMessages(t *testing.T) {
	f := newFakeHub(t)
	calls, ended, stop := client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1), Clock: clock.NewFake(epoch)})
	p := f.welcome()
	expect[runner.Heartbeat](p)
	first := p.offer(newID(), 0)
	run := get(t, calls, "first call")
	expect[runner.LeaseAccept](p)
	run.end(hubclient.Result{Status: runner.TaskDoneStatusDone}, nil)
	expect[runner.TaskDone](p)

	task := newID()
	second := p.offer(task, 0) // before the ack of the first
	if got := expect[runner.LeaseAccept](p); got.LeaseID != second {
		t.Fatalf("accepted %s, want %s", got.LeaseID, second)
	}
	run = get(t, calls, "second call")
	p.send(runner.TaskAck{LeaseID: first})

	early := p.offer(task, 0) // before the second lease is lost
	if got := expect[runner.LeaseReject](p); got.LeaseID != early || got.Reason != "an earlier attempt is still stopping" {
		t.Errorf("got %+v", got)
	}
	if err := run.ctx.Err(); err != nil || !run.task.Held() {
		t.Errorf("the ack or the offer ended the second task: %v", context.Cause(run.ctx))
	}
	p.send(runner.LeaseLost{LeaseID: second})
	get(t, run.ctx.Done(), "end of the second task")

	run.end(hubclient.Result{}, context.Canceled)
	stop()
	if err := get(t, ended, "end of Run"); err != nil {
		t.Error(err)
	}
}

// systemd shows whether the Hub has the runner, and the updater goes by it.
func TestConnectedIsTold(t *testing.T) {
	f, fake, told := newFakeHub(t), clock.NewFake(epoch), make(chan bool, 8)
	_, _, _ = client(t, hubclient.Config{URL: f.url, Token: "t", Hello: hello(string(newID()), 1), Clock: fake, Connected: func(on bool) { told <- on }})
	p := f.welcome()
	if !get(t, told, "the connection") {
		t.Error("a new connection is told as none")
	}
	if err := p.ws.CloseNow(); err != nil {
		t.Fatal(err)
	}
	if get(t, told, "the end of the connection") {
		t.Error("the end of a connection is told as a new one")
	}
}
