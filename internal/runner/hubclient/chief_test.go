package hubclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runner/mcp"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// chiefHub plays the Hub's side: it has one question, and the test decides about each request.
type chiefHub struct {
	t     *testing.T
	fake  *clock.Fake
	turn  runner.ChiefTurn
	ended chan runner.ChiefDone
	idle  chan struct{} // the runner asks for the question after this one

	mu       sync.Mutex
	log      strings.Builder
	given    int
	answer   func(path string, n int) (status int, body string) // of the n-th request there
	asked    map[string]int
	progress []string
	ids      map[int]bool // of the calls of tools

	hangs bool // a call of a tool, until the runner gives up
	still bool // the clock stands still until the next call of a tool is here
	stop  func()
}

func newChiefHub(t *testing.T) *chiefHub {
	return &chiefHub{t: t, fake: clock.NewFake(epoch), turn: runner.ChiefTurn{Run: newID(), Model: "sonnet", System: "Be short.", Prompt: "What needs me?"},
		ended: make(chan runner.ChiefDone, 1), idle: make(chan struct{}, 1), asked: map[string]int{}, ids: map[int]bool{},
		answer: func(string, int) (int, string) { return http.StatusOK, `{"goOn":true}` }}
}

func (h *chiefHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	path := strings.TrimPrefix(r.URL.Path, runnerproto.ChiefPath+"/")
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer secret" {
		h.t.Errorf("%s %s", r.Method, r.URL)
	}
	if path != "next" {
		run, what, _ := strings.Cut(path, "/")
		if run != string(h.turn.Run) {
			h.t.Errorf("another run: %s", path)
		}
		path = what
	}
	var call runner.ChiefToolCall
	if path == "tool" {
		if err := wire.Runner.Decode(raw, &call); err != nil {
			h.t.Error(err)
		}
		h.mu.Lock()
		h.ids[call.ID] = true // now: when a request that hangs is over, the test can have looked already
		if h.still {
			h.still, h.stop = false, move(h.fake, 100*time.Millisecond)
		}
		hangs := h.hangs
		h.mu.Unlock()
		if hangs {
			<-r.Context().Done()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked[path]++
	status, body := h.answer(path, h.asked[path])
	if status != http.StatusOK {
		http.Error(w, body, status)
		return
	}
	switch path {
	case "next":
		if h.given++; h.given > 1 {
			select {
			case h.idle <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(h.turn)
	case "progress":
		var p runner.ChiefProgress
		_ = json.Unmarshal(raw, &p)
		h.progress = append(h.progress, p.Text)
		_, _ = io.WriteString(w, body)
	case "tool":
		_, _ = io.WriteString(w, `{"text":"`+call.Name+` has it","failed":false}`)
	case "done":
		var d runner.ChiefDone
		if err := json.Unmarshal(raw, &d); err != nil {
			h.t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
		h.ended <- d
	}
}

// logged keeps the log of the runner.
type logged struct{ *chiefHub }

func (l logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.log.Write(p)
}

// serve starts a runner with this program. The clock moves by itself.
func (h *chiefHub) serve(answer func(ctx context.Context, turn runner.ChiefTurn, say func(string), call mcp.Call) (hubclient.ChiefAnswer, error)) {
	srv := httptest.NewServer(h)
	h.stop = move(h.fake, 100*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan error, 1)
	go func() {
		over <- hubclient.Chief{URL: srv.URL, Token: "secret", Clock: h.fake, Logger: slog.New(slog.NewTextHandler(io.MultiWriter(h.t.Output(), logged{h}), nil)), Answer: answer}.Run(ctx)
	}()
	h.t.Cleanup(func() {
		cancel()
		if err := <-over; err != nil {
			h.t.Error(err)
		}
		srv.Close() // before the clock stops: from here on no call sets it going
		if !h.still {
			h.stop()
		}
	})
}

// holdClock stops the clock until the next call of a tool is here, however long a busy machine needs for that.
func (h *chiefHub) holdClock() {
	h.stop()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.still = true
}

func (h *chiefHub) lastProgress() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.progress) == 0 {
		return ""
	}
	return h.progress[len(h.progress)-1]
}

// untilSaid waits in the program until the Hub has the text.
func (h *chiefHub) untilSaid(ctx context.Context, text string) {
	for ctx.Err() == nil && h.lastProgress() != text {
		select {
		case <-ctx.Done():
		case <-h.fake.At(h.fake.Now().Add(time.Second)):
		}
	}
}

// The text goes to the Hub while it is written, and lost requests do not matter.
func TestTheChiefAnswers(t *testing.T) {
	h := newChiefHub(t)
	h.answer = func(path string, n int) (int, string) {
		if n == 1 || path != "next" && n%2 == 0 {
			return http.StatusBadGateway, "down"
		}
		return http.StatusOK, `{"goOn":true}`
	}
	long := strings.Repeat("ü", 20_000)
	h.serve(func(ctx context.Context, turn runner.ChiefTurn, say func(string), _ mcp.Call) (hubclient.ChiefAnswer, error) {
		if !reflect.DeepEqual(turn, h.turn) {
			t.Errorf("%+v", turn)
		}
		for _, text := range []string{"Two", "Two need"} {
			say(text)
			h.untilSaid(ctx, text)
		}
		return hubclient.ChiefAnswer{Text: long, Usage: events.Usage{Input: 7}}, nil
	})
	if d := get(t, h.ended, "the answer"); d.Status != "done" || len([]rune(d.Text)) != 16_000 || !strings.HasSuffix(d.Text, "ü …") || d.Usage.Input != 7 || d.Reason != nil || d.LimitedForMs != nil {
		t.Errorf("%s, %d characters, %+v", d.Status, len([]rune(d.Text)), d.Usage)
	}
	get(t, h.idle, "the next request")
}

// A failure comes with what there was before it, and a limit with its length. The log has none of the
// words, because they can be of the answer.
func TestTheChiefFails(t *testing.T) {
	h := newChiefHub(t)
	h.serve(func(_ context.Context, _ runner.ChiefTurn, say func(string), _ mcp.Call) (hubclient.ChiefAnswer, error) {
		say("Two")
		return hubclient.ChiefAnswer{LimitedUntil: epoch.Add(1000 * time.Hour)}, errors.New("used up " + strings.Repeat("x", 3000))
	})
	if d := get(t, h.ended, "the answer"); d.Status != "failed" || d.Text != "Two" || !strings.HasPrefix(*d.Reason, "used up x") || len([]rune(*d.Reason)) != 2000 || *d.LimitedForMs < 3_500_000_000 {
		t.Errorf("%+v", d)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if log := h.log.String(); !strings.Contains(log, "did not answer") || !strings.Contains(log, "limit=true") || strings.Contains(log, "used up") || strings.Contains(log, "Two") {
		t.Error(log)
	}
}

// The program ends when nobody waits for it, and then there is no answer.
func TestNobodyWaitsForTheChief(t *testing.T) {
	for name, answer := range map[string]func(string, int) (int, string){
		"stopped": func(_ string, n int) (int, string) {
			if n > 2 {
				return http.StatusOK, `{"goOn":false}`
			}
			return http.StatusOK, `{"goOn":true}`
		},
		"a Hub that does not know it": func(path string, _ int) (int, string) {
			if path == "progress" {
				return http.StatusNotFound, "no"
			}
			return http.StatusOK, ""
		},
		"a Hub that is gone": func(path string, _ int) (int, string) {
			if path == "progress" {
				return http.StatusBadGateway, "down"
			}
			return http.StatusOK, ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newChiefHub(t)
			h.answer = answer
			ended := make(chan time.Duration, 1)
			h.serve(func(ctx context.Context, _ runner.ChiefTurn, _ func(string), _ mcp.Call) (hubclient.ChiefAnswer, error) {
				<-ctx.Done()
				ended <- h.fake.Now().Sub(epoch)
				return hubclient.ChiefAnswer{}, ctx.Err()
			})
			if after := get(t, ended, "the end of the program"); name == "a Hub that is gone" && after < time.Minute {
				t.Errorf("the runner gives up after %s", after)
			}
			get(t, h.idle, "the next request")
			select {
			case d := <-h.ended:
				t.Errorf("an answer: %+v", d)
			default:
			}
		})
	}
}

// A Hub without a chief is asked again before a question of the owner is given up, which is after a
// minute, so the Hub can be set up after the runner. Other refusals need more than a wait. The log has
// a refusal once, however long it lasts.
func TestAHubThatRefusesTheChief(t *testing.T) {
	for status, want := range map[int][2]time.Duration{
		http.StatusNotFound:  {20 * time.Second, 45 * time.Second},
		http.StatusForbidden: {5 * time.Minute, 6 * time.Minute},
	} {
		h := newChiefHub(t)
		var first, second time.Time
		last, often := 2, make(chan struct{})
		if status == http.StatusNotFound {
			last = 3 // after a 403 it would take long
		}
		h.answer = func(_ string, n int) (int, string) {
			switch n {
			case 1:
				first = h.fake.Now()
			case 2:
				second = h.fake.Now()
			}
			if n == last {
				close(often)
			}
			return status, "no"
		}
		h.serve(nil)
		get(t, often, "the last request")
		if d := second.Sub(first); d < want[0] || d > want[1] {
			t.Errorf("after a %d it asks again after %s", status, d)
		}
		h.mu.Lock()
		if n := strings.Count(h.log.String(), "gets no questions"); n != 1 {
			t.Errorf("the log has a %d %d times", status, n)
		}
		h.mu.Unlock()
	}
}

// The call of a tool outlives a restart of the Hub, and ends when the Hub refuses it.
func TestCallsOfTools(t *testing.T) {
	h := newChiefHub(t)
	h.answer = func(path string, n int) (int, string) {
		switch {
		case path == "tool" && n < 3:
			return http.StatusServiceUnavailable, "the Hub ends"
		case path == "tool" && n > 3:
			return http.StatusConflict, "this run is over"
		}
		return http.StatusOK, `{"goOn":true}`
	}
	h.serve(func(ctx context.Context, _ runner.ChiefTurn, _ func(string), call mcp.Call) (hubclient.ChiefAnswer, error) {
		first, failed := call(ctx, "issue", map[string]any{"number": 7.0})
		second, refused := call(ctx, "pulls", nil)
		if failed || !refused {
			t.Errorf("failed %t, refused %t", failed, refused)
		}
		return hubclient.ChiefAnswer{Text: first + ", then " + second}, nil
	})
	if d := <-h.ended; d.Text != "issue has it, then this run is over" {
		t.Errorf("%+v", d)
	}
}

// When the Hub does not answer a call for 20 s, also when the request hangs, the program hears that. The Hub may have
// an answer that was lost, so the runner says which calls have one that the program got.
func TestACallWithoutAnAnswer(t *testing.T) {
	for name, hangs := range map[string]bool{"errors": false, "hangs": true} {
		t.Run(name, func(t *testing.T) {
			h := newChiefHub(t)
			h.answer = func(path string, n int) (int, string) {
				if path == "tool" && n > 1 {
					return http.StatusServiceUnavailable, "the Hub ends"
				}
				return http.StatusOK, `{"goOn":true}`
			}
			h.serve(func(ctx context.Context, _ runner.ChiefTurn, _ func(string), call mcp.Call) (hubclient.ChiefAnswer, error) {
				first, _ := call(ctx, "issue", nil)
				h.mu.Lock()
				h.hangs = hangs
				h.mu.Unlock()
				h.holdClock()
				second, _ := call(ctx, "pulls", nil)
				return hubclient.ChiefAnswer{Text: first + ", then " + second}, nil
			})
			if d := <-h.ended; d.Text != "issue has it, then the Hub gives no answer" || !slices.Equal(d.Read, []int{1}) {
				t.Errorf("%+v", d)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if len(h.ids) != 2 {
				t.Errorf("two calls have %d ids", len(h.ids))
			}
		})
	}
}
