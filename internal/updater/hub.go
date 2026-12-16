package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/bketelsen/constellation/internal/huburl"
)

// HubAPI asks the Hub with a token for the drain, or with a client's, which can do more. Unlike the command hub, it ignores what it does not
// know in an answer: the Hub may be a newer version, and that is no reason to take it back.
type HubAPI struct {
	url       *url.URL
	token, id string
	http      *http.Client
}

// Drain is what the updater has to know of the Hub's drain. Running tasks are counted also
// without one.
type Drain struct {
	On      bool   `json:"on"`
	Reason  string `json:"reason"`
	Running *int   `json:"running"`
}

// NewHubAPI returns the API of the Hub at address, with the client caller, which may be nil.
func NewHubAPI(address, token string, caller *http.Client) (*HubAPI, error) {
	u, err := huburl.Parse(address)
	if err != nil {
		return nil, err
	}
	id, ok := huburl.TokenID(token, "updater")
	if !ok {
		id, ok = huburl.TokenID(token, "client")
	}
	if !ok {
		return nil, errors.New("the token is not an updater's token, from hubd token updater")
	}
	return &HubAPI{url: u, token: token, id: id, http: huburl.Client(u, caller)}, nil
}

// Name is the name of the machine with the end of the token's id, which is no secret. Two
// runners' VMs can have the same name, and each updater has a token of its own.
func (h *HubAPI) Name(machine string) string {
	return machine + " " + h.id[max(0, len(h.id)-6):]
}

// Drain tells whether the Hub drains, and how many tasks run.
func (h *HubAPI) Drain(ctx context.Context) (Drain, error) {
	var d Drain
	err := h.call(ctx, http.MethodGet, "v1/drain", nil, &d)
	if err == nil && d.Running == nil {
		err = errors.New("the Hub does not say how many tasks run")
	}
	return d, err
}

// ConnectedRunner is a runner that is connected to the Hub.
type ConnectedRunner struct {
	Name    string `json:"name"`
	Version string `json:"version"` // such as 1.1.0
}

// Runners returns the runners that are connected.
func (h *HubAPI) Runners(ctx context.Context) ([]ConnectedRunner, error) {
	var list struct {
		Runners []ConnectedRunner `json:"runners"`
	}
	err := h.call(ctx, http.MethodGet, "v1/runners", nil, &list)
	return list.Runners, err
}

// StartDrain starts a drain.
func (h *HubAPI) StartDrain(ctx context.Context, reason string, length time.Duration) error {
	return h.call(ctx, http.MethodPost, "v1/drain", map[string]any{"reason": reason, "durationMs": length.Milliseconds()}, nil)
}

// EndDrain ends the drain that is on.
func (h *HubAPI) EndDrain(ctx context.Context) error {
	return h.call(ctx, http.MethodDelete, "v1/drain", nil, nil)
}

func (h *HubAPI) call(ctx context.Context, method, path string, body, answer any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var content io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		content = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.url.JoinPath(path).String(), content)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := h.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // only read
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSmall))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the Hub answers %s to %s %s", resp.Status, method, path)
	}
	if answer == nil {
		return nil
	}
	return json.Unmarshal(raw, answer)
}
