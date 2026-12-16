package hub

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

// StartDrain stops the Hub from leasing tasks to runners until the drain's time, which is
// length from now, DefaultDrain for 0. The tasks that run go on, and new tasks wait. A drain
// that is on is replaced.
func (h *Hub) StartDrain(ctx context.Context, reason string, length time.Duration) (store.Drain, error) {
	d, err := h.Store.StartDrain(ctx, reason, length)
	h.poke()
	return d, err
}

// EndDrain ends the drain, so the waiting tasks start.
func (h *Hub) EndDrain(ctx context.Context) error {
	err := h.Store.EndDrain(ctx)
	h.poke()
	return err
}

// drainAnswer says whether a drain is on and how many tasks still run.
func (h *Hub) drainAnswer(ctx context.Context) (api.Drain, error) {
	d, on, err := h.Store.Drain(ctx)
	if err != nil {
		return api.Drain{}, err
	}
	running, err := h.Store.Running(ctx)
	if err != nil {
		return api.Drain{}, err
	}
	return drainOf(d, on, running), nil
}

func drainOf(d store.Drain, on bool, running int) api.Drain {
	answer := api.Drain{On: on, Running: running}
	if on {
		answer.Reason, answer.Since, answer.Until = &d.Reason, &d.Since, &d.Until
	}
	return answer
}

// serveDrain tells whether a drain is on. The drain is for client and updater tokens only.
func (h *Hub) serveDrain(w http.ResponseWriter, r *http.Request, token store.Token) {
	answer, err := h.drainAnswer(r.Context())
	if err != nil {
		h.failed(w, token, "drain", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, answer)
}

// serveStartDrain starts a drain, or replaces the one that is on. The body is a StartDrain of
// schema/api.schema.json and the answer a Drain.
func (h *Hub) serveStartDrain(w http.ResponseWriter, r *http.Request, token store.Token) {
	var start api.StartDrain
	if !readBody(w, r, wire.API, 16<<10, &start) {
		return
	}
	var length time.Duration
	if start.DurationMs != nil {
		length = time.Duration(*start.DurationMs) * time.Millisecond
	}
	if _, err := h.StartDrain(r.Context(), start.Reason, length); err != nil {
		h.failed(w, token, "start of a drain", err)
		return
	}
	h.Logger.Info("drain started", "client", token.Name, "reason", start.Reason)
	// It is done, so the end of the request must not make an error of it.
	answer, err := h.drainAnswer(context.WithoutCancel(r.Context()))
	if err != nil {
		h.failed(w, token, "drain", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, answer)
}

// serveEndDrain ends the drain. Without one it changes nothing.
func (h *Hub) serveEndDrain(w http.ResponseWriter, r *http.Request, token store.Token) {
	if err := h.EndDrain(r.Context()); err != nil {
		h.failed(w, token, "end of a drain", err)
		return
	}
	h.Logger.Info("drain ended", "client", token.Name)
	answer, err := h.drainAnswer(context.WithoutCancel(r.Context()))
	if err != nil {
		h.failed(w, token, "drain", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, answer)
}

// serveRunners tells which runners are connected, and with which version. An updater asks it too: the
// Hub's takes a release when they have it.
func (h *Hub) serveRunners(w http.ResponseWriter, _ *http.Request, token store.Token) {
	list := api.RunnerList{Runners: []api.ConnectedRunner{}}
	h.mu.Lock()
	for _, c := range h.conns {
		if c != nil {
			list.Runners = append(list.Runners, api.ConnectedRunner{Name: c.Name, Version: c.Hello.Version})
		}
	}
	h.mu.Unlock()
	slices.SortFunc(list.Runners, func(a, b api.ConnectedRunner) int { return strings.Compare(a.Name, b.Name) })
	h.writeJSON(w, http.StatusOK, token, list)
}
