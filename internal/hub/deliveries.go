package hub

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// endedShown is how many of the deliveries that have ended a list has.
const endedShown = 50

// serveDeliveries returns the open deliveries and the last ones that have ended.
func (h *Hub) serveDeliveries(w http.ResponseWriter, r *http.Request, token store.Token) {
	list, err := h.Store.DeliverySummaries(r.Context(), endedShown)
	if err != nil {
		h.failed(w, token, "deliveries", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, api.DeliveryList{Deliveries: list})
}

// serveDelivery returns one delivery with its plan, its findings and its evidence.
func (h *Hub) serveDelivery(w http.ResponseWriter, r *http.Request, token store.Token) {
	whole, err := h.Store.WholeDelivery(r.Context(), r.PathValue("delivery"))
	if err != nil {
		h.failed(w, token, "delivery", err)
		return
	}
	optional := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	d, results := whole.Delivery, whole.Results
	answer := api.Delivery{At: whole.At, App: h.app.Version(), Summary: whole.Summary, ApprovedBy: d.Approval.By, Body: d.Approval.Body, Base: d.Base, Branch: delivery.Branch(d),
		Plan: optional(d.Plan), PullTitle: optional(d.PullTitle), PullBody: optional(d.PullBody), Findings: listed(d.Findings), Notes: listed(store.Notes(d.Head, results)), Results: []api.DeliveryResult{}, Tasks: whole.Tasks}
	for _, r := range results {
		out := api.DeliveryResult{Kind: api.DeliveryResultKind(r.Kind), Passed: r.Pass, Findings: listed(r.Findings), Model: optional(r.Model), At: r.At}
		if r.Head != "" {
			out.Head = new(runner.Commit(r.Head))
		}
		if r.TaskID != "" {
			out.TaskID = new(events.Ulid(r.TaskID))
		}
		answer.Results = append(answer.Results, out)
	}
	h.writeJSON(w, http.StatusOK, token, answer)
}

// listed makes an empty list of none, because the contract has no null.
func listed(f runner.Findings) []runner.Finding { return append([]runner.Finding{}, f...) }

// serveRetry lets a delivery go on that waits for the owner. The body is a RetryDelivery of
// schema/api.schema.json. Any client token can do it.
func (h *Hub) serveRetry(w http.ResponseWriter, r *http.Request, token store.Token) {
	var retry api.RetryDelivery
	if !readBody(w, r, wire.API, 128<<10, &retry) {
		return
	}
	h.changeDelivery(w, r, token, "retry", func(ctx context.Context, id string) (store.Delivery, error) {
		return h.Deliveries.Retry(ctx, id, strings.TrimSpace(retry.Note))
	})
}

// serveCancel ends a delivery and its task. Any client token can do it.
func (h *Hub) serveCancel(w http.ResponseWriter, r *http.Request, token store.Token) {
	h.changeDelivery(w, r, token, "cancel", func(ctx context.Context, id string) (store.Delivery, error) {
		return h.Deliveries.Cancel(ctx, id)
	})
}

// changeDelivery answers with where the delivery is after the change.
func (h *Hub) changeDelivery(w http.ResponseWriter, r *http.Request, token store.Token, what string, change func(context.Context, string) (store.Delivery, error)) {
	if h.Deliveries == nil {
		http.Error(w, "this Hub runs no deliveries: it was started without -deliveries", http.StatusNotFound)
		return
	}
	id := r.PathValue("delivery")
	_, err := change(r.Context(), id)
	switch {
	case errors.Is(err, delivery.ErrNotWaiting), errors.Is(err, delivery.ErrNoNote), errors.Is(err, delivery.ErrEnded), errors.Is(err, store.ErrStale):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, store.ErrNoDelivery):
		h.failed(w, token, "delivery", err)
		return
	case err != nil:
		// Such as GitHub, which a retry can need.
		h.Logger.Error(what+" of a delivery", "client", token.Name, "delivery", id, "error", err)
		http.Error(w, "the Hub cannot do this at the moment: "+err.Error(), http.StatusBadGateway)
		return
	}
	h.Logger.Info(what+" of a delivery", "client", token.Name, "delivery", id)
	// It is done, so the end of the request must not make an error of it.
	summary, err := h.Store.DeliverySummary(context.WithoutCancel(r.Context()), id)
	if err != nil {
		h.Logger.Error("delivery", "client", token.Name, "delivery", id, "error", err)
		http.Error(w, "this is done, but the Hub cannot read where the delivery is now", http.StatusInternalServerError)
		return
	}
	h.writeJSON(w, http.StatusOK, token, summary)
}

// failed answers a request that the store could not serve.
func (h *Hub) failed(w http.ResponseWriter, token store.Token, what string, err error) {
	if errors.Is(err, store.ErrNoDelivery) {
		http.Error(w, "the Hub does not have this delivery", http.StatusNotFound)
		return
	}
	h.Logger.Error(what, "client", token.Name, "error", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
