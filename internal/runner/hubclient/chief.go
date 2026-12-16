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
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/huburl"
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
	// chiefRefused is the wait after a Hub that has no chief, or does not want this runner for it.
	chiefRefused = 5 * time.Minute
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
	// Answer runs the program. It calls say with the whole text so far, and returns soon after ctx
	// has ended.
	Answer func(ctx context.Context, turn runner.ChiefTurn, say func(text string)) (ChiefAnswer, error)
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
	backoff := minBackoff
	for ctx.Err() == nil {
		var turn runner.ChiefTurn
		got, err := c.post(ctx, "/next", struct{}{}, &turn)
		refused, isRefused := errors.AsType[*refusedError](err)
		switch {
		case ctx.Err() != nil:
		case isRefused:
			c.Logger.Warn("this runner gets no questions for the chief", "error", refused, "again", chiefRefused)
			c.pause(ctx, chiefRefused)
		case err != nil:
			c.Logger.Warn("no answer about questions for the chief", "error", err)
			c.pause(ctx, retryDelay(backoff))
			backoff = min(2*backoff, maxBackoff)
		default:
			backoff = minBackoff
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

// said is the text so far, from the program to the requests.
type said struct {
	mu   sync.Mutex
	text string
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

func (s *said) now() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text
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
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		answer, failure = c.Answer(work, turn, text.say)
	}()
	over := c.follow(work, turn, text, ended, log)
	cancel()
	<-ended
	if over || ctx.Err() != nil {
		return
	}

	done := runner.ChiefDone{Status: runner.ChiefDoneStatusDone, Text: clipText(answer.Text, maxChiefText), Usage: answer.Usage}
	if failure != nil {
		log.Warn("the chief did not answer", "error", failure)
		done.Status, done.Text, done.Reason = runner.ChiefDoneStatusFailed, text.now(), new(clipText(failure.Error(), maxChiefReason))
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

// follow tells the Hub what there is so far until the program has ended. It returns true when nobody waits
// for the answer any more.
func (c Chief) follow(ctx context.Context, turn runner.ChiefTurn, text *said, ended <-chan struct{}, log *slog.Logger) (over bool) {
	heard := c.Clock.Now()
	for {
		sent := c.Clock.Now()
		var answer runner.ChiefGoOn
		_, err := c.post(ctx, "/"+string(turn.Run)+"/progress", runner.ChiefProgress{Text: text.now()}, &answer)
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
