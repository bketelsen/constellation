package hubclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/huburl"
	"github.com/bketelsen/constellation/internal/runner/mcp"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

const (
	// chiefWait is for one request. The Hub keeps one for the next question open for 25 s.
	chiefWait = 45 * time.Second
	// chiefSilence is as long as the Hub waits for the next word of a run, so after it nobody
	// waits for this one.
	chiefSilence = time.Minute
	// chiefMissing is the wait after a Hub that has no chief. It is shorter than a question waits for a
	// runner, so it does not matter whether the Hub or the runner is set up first.
	chiefMissing = 30 * time.Second
	// chiefRefused is the wait after any other refusal. Most need a new token, and so a new start.
	chiefRefused = 5 * time.Minute
	// chiefCall is how long a call of a tool is tried.
	chiefCall = 20 * time.Second
	// Text goes out at most once in chiefPace, and a sign of life without any once in chiefSign.
	chiefPace = time.Second
	chiefSign = 5 * time.Second

	maxChiefText   = 16_000 // characters, as in the contract
	maxChiefReason = 2_000
)

// ChiefAnswer is how the program of a question ended, beside its error.
type ChiefAnswer struct {
	Text  string
	Usage events.Usage
	// LimitedUntil is when a plan that is used up can be tried again, the zero time without one.
	LimitedUntil time.Time
}

// Chief asks the Hub for the owner's questions and has them answered, one at a time (ADR-0030). Every
// field but Client is required.
type Chief struct {
	URL, Token string
	Client     *http.Client
	Clock      clock.Clock
	Logger     *slog.Logger
	// Answer runs the program. It calls say with the whole text so far, and call for each call of a tool of the
	// turn, also for several at once. It returns soon after ctx has ended.
	Answer func(ctx context.Context, turn runner.ChiefTurn, say func(text string), call mcp.Call) (ChiefAnswer, error)
}

// refusedError is an answer that asking again does not change.
type refusedError struct {
	status int
	text   string
}

func (e *refusedError) Error() string { return fmt.Sprintf("the Hub answers %d: %s", e.status, e.text) }

// Run answers questions until ctx ends. It returns an error only for a wrong URL.
func (c Chief) Run(ctx context.Context) error {
	u, err := huburl.Parse(c.URL)
	if err != nil {
		return err
	}
	u.Scheme = strings.NewReplacer("wss", "https", "ws", "http").Replace(strings.ToLower(u.Scheme))
	c.Client, c.URL = huburl.Client(u, c.Client), u.JoinPath(runnerproto.ChiefPath).String()
	backoff, told := minBackoff, 0
	for ctx.Err() == nil {
		var turn runner.ChiefTurn
		got, err := c.post(ctx, "/next", runner.ChiefNext{Tools: true}, &turn)
		refused, isRefused := errors.AsType[*refusedError](err)
		switch {
		case ctx.Err() != nil:
		case isRefused:
			wait := chiefRefused
			if refused.status == http.StatusNotFound {
				wait = chiefMissing
			}
			if told != refused.status { // once, and not every time that it asks
				told = refused.status
				c.Logger.Warn("this runner gets no questions for the chief", "error", refused, "asks again every", wait)
			}
			c.pause(ctx, wait)
		case err != nil:
			c.Logger.Warn("no answer about questions for the chief", "error", err)
			c.pause(ctx, retryDelay(backoff))
			backoff = min(2*backoff, maxBackoff)
		default:
			backoff, told = minBackoff, 0
			if got {
				c.run(ctx, turn)
			}
		}
	}
	return nil
}

func (c Chief) pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-c.Clock.At(c.Clock.Now().Add(d)):
	}
}

// post sends a request and reads the answer into v, if there is one.
func (c Chief) post(ctx context.Context, path string, body, v any) (got bool, err error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, chiefWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+path, bytes.NewReader(raw))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close() //nolint:errcheck // it was only read
	raw, err = io.ReadAll(io.LimitReader(resp.Body, runnerproto.MaxMessageBytes))
	switch {
	case err != nil:
		return false, err
	case resp.StatusCode == http.StatusNoContent:
		return false, nil
	case resp.StatusCode == http.StatusOK && v != nil:
		return true, wire.Runner.Decode(raw, v)
	}
	text := clipText(strings.TrimSpace(string(raw)), 500)
	if resp.StatusCode >= 500 {
		return false, fmt.Errorf("the Hub answers %d: %s", resp.StatusCode, text)
	}
	return false, &refusedError{resp.StatusCode, text}
}

// said is the text so far, from the program to the requests, and the calls of tools whose result is there for it.
type said struct {
	mu   sync.Mutex
	text string
	read []int
	news chan struct{} // has an element when there is new text
}

func (s *said) say(text string) {
	s.mu.Lock()
	s.text = clipText(text, maxChiefText)
	s.mu.Unlock()
	select {
	case s.news <- struct{}{}:
	default:
	}
}

func (s *said) got(call int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = append(s.read, call)
}

func (s *said) now() (text string, read []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text, slices.Clone(s.read)
}

// run answers one question. When this runner ends, it says nothing to the Hub: the next runner, which
// may be this one again, gets the question.
func (c Chief) run(ctx context.Context, turn runner.ChiefTurn) {
	log := c.Logger.With("run", turn.Run)
	log.Info("question for the chief", "model", turn.Model)
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	text := &said{news: make(chan struct{}, 1)}
	var answer ChiefAnswer
	var failure error
	var calls atomic.Int64
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		answer, failure = c.Answer(work, turn, text.say, func(ctx context.Context, name string, args map[string]any) (string, bool) {
			id := int(calls.Add(1))
			result := c.call(ctx, turn, id, name, args)
			if !result.Failed { // before the program gets it and writes about it
				text.got(id)
			}
			return result.Text, result.Failed
		})
	}()
	over := c.follow(work, turn, text, ended, log)
	cancel()
	<-ended
	if over || ctx.Err() != nil {
		return
	}

	soFar, read := text.now()
	done := runner.ChiefDone{Status: runner.ChiefDoneStatusDone, Text: clipText(answer.Text, maxChiefText), Usage: answer.Usage, Read: read}
	if failure != nil {
		// Not the error: what a program says about its end can have words of the answer, and a log is
		// kept and read in other ways than the conversation. The page has the whole reason.
		log.Warn("the chief did not answer, and the page has the reason", "limit", !answer.LimitedUntil.IsZero())
		done.Status, done.Text, done.Reason = runner.ChiefDoneStatusFailed, soFar, new(clipText(failure.Error(), maxChiefReason))
		if !answer.LimitedUntil.IsZero() {
			done.LimitedForMs = new(int(max(1, answer.LimitedUntil.Sub(c.Clock.Now()).Milliseconds())))
		}
	}
	giveUp := c.Clock.Now().Add(chiefSilence)
	for {
		_, err := c.post(ctx, "/"+string(turn.Run)+"/done", done, nil)
		if err == nil {
			log.Info("the chief has answered", "status", done.Status)
			return
		}
		if errors.As(err, new(*refusedError)) || ctx.Err() != nil || !c.Clock.Now().Before(giveUp) {
			log.Warn("the Hub does not take the answer of the chief", "error", err)
			return
		}
		c.pause(ctx, minBackoff)
	}
}

// call passes the call of a tool on to the Hub. One whose answer was lost is sent again with its id, for example
// when the Hub starts again.
func (c Chief) call(ctx context.Context, turn runner.ChiefTurn, id int, name string, args map[string]any) runner.ChiefToolResult {
	if args == nil {
		args = map[string]any{} // the contract has no null
	}
	body := runner.ChiefToolCall{ID: id, Name: name, Args: args}
	try, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-c.Clock.At(c.Clock.Now().Add(chiefCall)): // also while a request hangs
			cancel()
		case <-try.Done():
		}
	}()
	for {
		var result runner.ChiefToolResult
		_, err := c.post(try, "/"+string(turn.Run)+"/tool", body, &result)
		switch {
		case err == nil:
			return result
		case errors.As(err, new(*refusedError)), ctx.Err() != nil:
			return runner.ChiefToolResult{Text: "this run is over", Failed: true}
		case try.Err() != nil:
			return runner.ChiefToolResult{Text: "the Hub gives no answer", Failed: true}
		}
		c.pause(try, minBackoff)
	}
}

// follow tells the Hub what there is so far until the program has ended. It returns true when nobody waits
// for the answer any more.
func (c Chief) follow(ctx context.Context, turn runner.ChiefTurn, text *said, ended <-chan struct{}, log *slog.Logger) (over bool) {
	heard := c.Clock.Now()
	for {
		sent := c.Clock.Now()
		var answer runner.ChiefGoOn
		soFar, read := text.now()
		_, err := c.post(ctx, "/"+string(turn.Run)+"/progress", runner.ChiefProgress{Text: soFar, Read: read}, &answer)
		switch {
		case ctx.Err() != nil:
			return true
		case err == nil && !answer.GoOn, errors.As(err, new(*refusedError)):
			log.Info("nobody waits for this answer any more")
			return true
		case err == nil:
			heard = sent
		case c.Clock.Now().Sub(heard) >= chiefSilence:
			log.Warn("the Hub has not answered for too long, so it gives the question to another run", "error", err)
			return true
		}
		// A program that has ended ends the wait, so a short answer is not held back.
		select {
		case <-ended:
			return false
		case <-ctx.Done():
			return true
		case <-c.Clock.At(sent.Add(chiefPace)):
		}
		select {
		case <-ended:
			return false
		case <-ctx.Done():
			return true
		case <-text.news:
		case <-c.Clock.At(sent.Add(chiefSign)):
		}
	}
}

// clipText keeps a text within so many characters, and marks one that was longer.
func clipText(text string, most int) string {
	text = strings.ToValidUTF8(text, "?")
	if utf8.RuneCountInString(text) <= most {
		return text
	}
	return string([]rune(text)[:most-2]) + " …"
}
