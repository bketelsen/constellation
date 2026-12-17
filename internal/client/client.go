// Package client speaks the Hub's client API for the command-line client.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/huburl"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

const (
	requestTimeout = 30 * time.Second
	// changeTimeout is for a change of a delivery: the Hub first ends what it does with it at
	// GitHub, and then may have to ask there too.
	changeTimeout = 3 * time.Minute
	// The largest answer is a delivery with all that was said about it.
	maxAnswer = 64 << 20
)

// Client calls one Hub with one client token.
type Client struct {
	url    *url.URL
	token  string
	http   *http.Client
	clock  clock.Clock
	notice func(string)
}

// New returns a client for the Hub at address. notice gets a line for the user
// when an event stream breaks and continues.
func New(address, token string, c clock.Clock, notice func(string)) (*Client, error) {
	u, err := huburl.Parse(address)
	if err != nil {
		return nil, err
	}
	if _, ok := huburl.TokenID(token, "client"); !ok {
		return nil, errors.New("the token is not a client's token, from hubd token client")
	}
	// huburl also allows the WebSocket schemes, for the runner.
	u.Scheme = strings.Replace(strings.ToLower(u.Scheme), "ws", "http", 1)
	return &Client{url: u, token: token, http: huburl.Client(u, nil), clock: c, notice: notice}, nil
}

// ApplyProject saves a project's spec, which is JSON that the Hub checks. created
// is false when the current version already says the same. waits is there instead of a version
// when the change weakens the project, so that the owner must approve it first.
func (c *Client) ApplyProject(ctx context.Context, spec json.RawMessage, reason string) (v api.ProjectVersion, created bool, waits *api.ProjectProposal, err error) {
	body := struct {
		Spec   json.RawMessage `json:"spec"`
		Reason string          `json:"reason,omitempty"`
	}{spec, reason}
	status, raw, err := c.call(ctx, http.MethodPost, c.url.JoinPath("v1/projects"), body)
	if err != nil {
		return v, false, nil, err
	}
	if status == http.StatusAccepted {
		waits = new(api.ProjectProposal)
		return v, false, waits, wire.API.Decode(raw, waits)
	}
	return v, status == http.StatusCreated, nil, wire.API.Decode(raw, &v)
}

// Project returns a version of a project, or the current one for 0.
func (c *Client) Project(ctx context.Context, name string, version int) (v api.ProjectVersion, err error) {
	u := c.url.JoinPath("v1/projects", url.PathEscape(name))
	if version != 0 {
		u.RawQuery = url.Values{"version": {strconv.Itoa(version)}}.Encode()
	}
	_, raw, err := c.call(ctx, http.MethodGet, u, nil)
	if err != nil {
		return v, err
	}
	return v, wire.API.Decode(raw, &v)
}

// NewTask queues a task and returns its id.
func (c *Client) NewTask(ctx context.Context, n api.NewTask) (string, error) {
	_, raw, err := c.call(ctx, http.MethodPost, c.url.JoinPath("v1/tasks"), n)
	if err != nil {
		return "", err
	}
	var task api.TaskCreated
	err = wire.API.Decode(raw, &task)
	return string(task.ID), err
}

// Tasks returns the tasks that have not ended, oldest first.
func (c *Client) Tasks(ctx context.Context) ([]api.TaskSummary, error) {
	_, raw, err := c.call(ctx, http.MethodGet, c.url.JoinPath("v1/tasks"), nil)
	if err != nil {
		return nil, err
	}
	var list api.TaskList
	err = wire.API.Decode(raw, &list)
	return list.Tasks, err
}

// CancelTask cancels a task and returns where it is after that.
func (c *Client) CancelTask(ctx context.Context, id string) (t api.TaskSummary, err error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	_, raw, err := c.call(ctx, http.MethodPost, c.url.JoinPath("v1/tasks", url.PathEscape(id), "cancel"), nil)
	if err != nil {
		return t, err
	}
	return t, wire.API.Decode(raw, &t)
}

// Drain tells whether the Hub drains.
func (c *Client) Drain(ctx context.Context) (d api.Drain, err error) {
	_, raw, err := c.call(ctx, http.MethodGet, c.url.JoinPath("v1/drain"), nil)
	if err != nil {
		return d, err
	}
	return d, wire.API.Decode(raw, &d)
}

// StartDrain starts a drain for the duration, or for the Hub's default when it is 0, and
// replaces the one that is on.
func (c *Client) StartDrain(ctx context.Context, reason string, length time.Duration) (d api.Drain, err error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	start := api.StartDrain{Reason: reason}
	if length > 0 {
		start.DurationMs = new(int(length.Milliseconds()))
	}
	_, raw, err := c.call(ctx, http.MethodPost, c.url.JoinPath("v1/drain"), start)
	if err != nil {
		return d, err
	}
	return d, wire.API.Decode(raw, &d)
}

// EndDrain ends the drain.
func (c *Client) EndDrain(ctx context.Context) (d api.Drain, err error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	_, raw, err := c.call(ctx, http.MethodDelete, c.url.JoinPath("v1/drain"), nil)
	if err != nil {
		return d, err
	}
	return d, wire.API.Decode(raw, &d)
}

// Deliveries returns the open deliveries and the last ones that have ended.
func (c *Client) Deliveries(ctx context.Context) ([]api.DeliverySummary, error) {
	_, raw, err := c.call(ctx, http.MethodGet, c.url.JoinPath("v1/deliveries"), nil)
	if err != nil {
		return nil, err
	}
	var list api.DeliveryList
	err = wire.API.Decode(raw, &list)
	return list.Deliveries, err
}

// Delivery returns all that the Hub keeps about a delivery.
func (c *Client) Delivery(ctx context.Context, id string) (d api.Delivery, err error) {
	_, raw, err := c.call(ctx, http.MethodGet, c.url.JoinPath("v1/deliveries", url.PathEscape(id)), nil)
	if err != nil {
		return d, err
	}
	return d, wire.API.Decode(raw, &d)
}

// RetryDelivery lets a delivery go on that waits for the owner.
func (c *Client) RetryDelivery(ctx context.Context, id, note string) (api.DeliverySummary, error) {
	return c.changeDelivery(ctx, id, "retry", api.RetryDelivery{Note: note})
}

// ReopenDelivery lets a delivery go on that was cancelled, or whose pull request was closed. The note says what to do
// differently, and the Hub refuses one that is empty.
func (c *Client) ReopenDelivery(ctx context.Context, id, note string) (api.DeliverySummary, error) {
	return c.changeDelivery(ctx, id, "reopen", api.ReopenDelivery{Note: note})
}

// CancelDelivery ends a delivery.
func (c *Client) CancelDelivery(ctx context.Context, id string) (api.DeliverySummary, error) {
	return c.changeDelivery(ctx, id, "cancel", nil)
}

func (c *Client) changeDelivery(ctx context.Context, id, what string, body any) (d api.DeliverySummary, err error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	_, raw, err := c.call(ctx, http.MethodPost, c.url.JoinPath("v1/deliveries", url.PathEscape(id), what), body)
	if err != nil {
		return d, err
	}
	return d, wire.API.Decode(raw, &d)
}

// call sends one request and returns the body of a successful answer. Its time is limited,
// unless ctx has a limit already.
func (c *Client) call(ctx context.Context, method string, u *url.URL, body any) (int, []byte, error) {
	if _, limited := ctx.Deadline(); !limited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, requestTimeout)
		defer cancel()
	}
	var content io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		content = bytes.NewReader(raw)
	}
	resp, err := c.do(ctx, method, u, content, nil)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // only read
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err == nil && len(raw) > maxAnswer {
		err = errors.New("the Hub's answer is too large")
	}
	return resp.StatusCode, raw, err
}

// statusError is an answer other than a success.
type statusError struct {
	status int
	text   string
}

func (e statusError) Error() string { return "the Hub answered " + e.text }

// do sends a request with the token. An answer other than a success, such as a
// redirect, is a statusError.
func (c *Client) do(ctx context.Context, method string, u *url.URL, body io.Reader, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if header != nil {
		req.Header = header
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close() //nolint:errcheck // only read
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		return nil, statusError{resp.StatusCode, fmt.Sprintf("%d: %s", resp.StatusCode, bytes.TrimSpace(text))}
	}
	return resp, nil
}
