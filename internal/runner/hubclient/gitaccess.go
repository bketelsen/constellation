package hubclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/huburl"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// accessTries is how often the runner asks while the Hub does not answer or says that it
// has trouble. With the pauses in between it goes on for about two minutes.
const accessTries = 8

// ErrNoAccess is in an error that does not go away when the runner asks again.
var ErrNoAccess = errors.New("the Hub gives no access to the repository")

// GitAccess returns the function that asks the Hub for access to the repository of a
// leased step (ADR-0020). The answer has a secret.
func GitAccess(hub, token string, client *http.Client, c clock.Clock) (func(ctx context.Context, leaseID string, push bool) (runner.GitAccess, error), error) {
	u, err := huburl.Parse(hub)
	if err != nil {
		return nil, err
	}
	u.Scheme = strings.NewReplacer("wss", "https", "ws", "http").Replace(strings.ToLower(u.Scheme))
	client, url := huburl.Client(u, client), u.JoinPath(runnerproto.GitAccessPath).String()
	ask := func(ctx context.Context, body []byte) (access runner.GitAccess, again bool, err error) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute) // the Hub asks GitHub up to four times
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return access, false, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return access, true, err
		}
		defer resp.Body.Close() //nolint:errcheck // it was only read
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if err != nil {
			return access, true, err
		}
		if resp.StatusCode != http.StatusOK {
			return access, resp.StatusCode >= 500, fmt.Errorf("the Hub answers %d: %s", resp.StatusCode, strings.ToValidUTF8(strings.TrimSpace(string(raw[:min(len(raw), 500)])), "?"))
		}
		return access, false, wire.Runner.Decode(raw, &access)
	}
	return func(ctx context.Context, leaseID string, push bool) (runner.GitAccess, error) {
		body, err := json.Marshal(runner.GitAccessRequest{LeaseID: events.Ulid(leaseID), Push: push})
		if err != nil {
			return runner.GitAccess{}, err
		}
		pause := minBackoff
		for try := 1; ; try++ {
			access, again, err := ask(ctx, body)
			switch {
			case err == nil:
				return access, nil
			case !again:
				return access, fmt.Errorf("%w: %w", ErrNoAccess, err)
			case try == accessTries || ctx.Err() != nil:
				return access, err
			}
			select {
			case <-ctx.Done():
				return access, context.Cause(ctx)
			case <-c.At(c.Now().Add(pause)):
			}
			pause = min(2*pause, maxBackoff)
		}
	}, nil
}
