package hub

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/auth"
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
	answer, err := h.delivery(r.Context(), r.PathValue("delivery"))
	if err != nil {
		h.failed(w, token, "delivery", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, answer)
}

func (h *Hub) delivery(ctx context.Context, id string) (api.Delivery, error) {
	whole, err := h.Store.WholeDelivery(ctx, id)
	if err != nil {
		return api.Delivery{}, err
	}
	optional := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	d, results := whole.Delivery, whole.Results
	answer := api.Delivery{At: whole.At, App: h.app.Version(), Summary: whole.Summary, ApprovedBy: d.Approval.By, Body: d.Approval.Body, Base: d.Base, Branch: delivery.Branch(d),
		Plan: optional(d.Plan), PullTitle: optional(d.PullTitle), PullBody: optional(d.PullBody), Findings: listed(d.Findings), Notes: listed(store.Notes(d.Head, results)), Results: []api.DeliveryResult{}, Tasks: whole.Tasks, Merges: mergesOf(whole.Tries)}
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
	return answer, nil
}

// listed makes an empty list of none, because the contract has no null.
func listed(f runner.Findings) []runner.Finding { return append([]runner.Finding{}, f...) }

// serveRetry lets a delivery go on that waits for the owner. The body is a RetryDelivery of
// schema/api.schema.json.
func (h *Hub) serveRetry(w http.ResponseWriter, r *http.Request, token store.Token) {
	var retry api.RetryDelivery
	if !readBody(w, r, wire.API, 128<<10, &retry) {
		return
	}
	if retry.UpdatedAt != nil && token.Kind != auth.Browser {
		http.Error(w, "only a browser can say with updatedAt what it has shown", http.StatusBadRequest)
		return
	}
	h.changeDelivery(w, r, token, "retry", retry.ChangeID, func(ctx context.Context, changeID string) (_ string, err error) {
		id, note := r.PathValue("delivery"), strings.TrimSpace(retry.Note)
		switch {
		case token.Kind == auth.Chief:
			_, err = h.Deliveries.RetryByChief(ctx, id, note, changeID)
		case token.Kind != auth.Browser:
			_, err = h.Deliveries.RetryByClient(ctx, id, note, changeID)
		case retry.UpdatedAt != nil:
			_, err = h.Deliveries.RetryShown(ctx, id, note, changeID, *retry.UpdatedAt)
		default:
			_, err = h.Deliveries.Retry(ctx, id, note, changeID)
		}
		return id, err
	})
}

// serveReopen lets a delivery go on that was cancelled, or whose pull request was closed. The body is a
// ReopenDelivery of schema/api.schema.json.
func (h *Hub) serveReopen(w http.ResponseWriter, r *http.Request, token store.Token) {
	var reopen api.ReopenDelivery
	if !readBody(w, r, wire.API, 128<<10, &reopen) {
		return
	}
	h.changeDelivery(w, r, token, "reopen", reopen.ChangeID, func(ctx context.Context, changeID string) (_ string, err error) {
		id, note := r.PathValue("delivery"), strings.TrimSpace(reopen.Note)
		switch {
		case token.Kind == auth.Chief:
			_, err = h.Deliveries.ReopenByChief(ctx, id, note, changeID)
		case token.Kind != auth.Browser:
			_, err = h.Deliveries.ReopenByClient(ctx, id, note, changeID)
		default:
			_, err = h.Deliveries.Reopen(ctx, id, note, changeID)
		}
		return id, err
	})
}

// serveCancel ends a delivery and its task. The body is a CancelDelivery, or nothing.
func (h *Hub) serveCancel(w http.ResponseWriter, r *http.Request, token store.Token) {
	if changeID, ok := changeIn(w, r); ok {
		h.changeDelivery(w, r, token, "cancel", changeID, func(ctx context.Context, changeID string) (string, error) {
			id := r.PathValue("delivery")
			_, err := h.Deliveries.Cancel(ctx, id, changeID)
			return id, err
		})
	}
}

// serveFirst puts a delivery before all others. The body is a CancelDelivery, or nothing.
func (h *Hub) serveFirst(w http.ResponseWriter, r *http.Request, token store.Token) {
	if changeID, ok := changeIn(w, r); ok {
		h.changeDelivery(w, r, token, "move", changeID, func(ctx context.Context, changeID string) (string, error) {
			id := r.PathValue("delivery")
			_, err := h.Deliveries.First(ctx, id, changeID)
			return id, err
		})
	}
}

// changeIn reads a body that has only the id of a change. Without a body there is none.
func changeIn(w http.ResponseWriter, r *http.Request) (*events.Ulid, bool) {
	body := bufio.NewReader(r.Body)
	if _, err := body.Peek(1); errors.Is(err, io.EOF) {
		return nil, true
	}
	r.Body = io.NopCloser(body)
	var c api.CancelDelivery
	ok := readBody(w, r, wire.API, 4<<10, &c)
	return c.ChangeID, ok
}

// changeTime is how long a change with an id may take when nobody waits for its answer any more.
const changeTime = 5 * time.Minute

// changeDelivery answers with where the delivery is after the change. One with an id goes on when
// the connection ends, so that the same request again finds it done and need not begin anew.
func (h *Hub) changeDelivery(w http.ResponseWriter, r *http.Request, token store.Token, what string, changeID *events.Ulid, change func(ctx context.Context, changeID string) (id string, err error)) {
	ctx, once := r.Context(), ""
	if changeID != nil {
		once = string(*changeID)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), changeTime)
		defer cancel()
	} else if token.Kind == auth.Browser {
		http.Error(w, "a change from a browser needs a changeId", http.StatusBadRequest)
		return
	}
	if h.Deliveries == nil {
		http.Error(w, "this Hub runs no deliveries: it was started without -deliveries", http.StatusNotFound)
		return
	}
	id, err := change(ctx, once)
	switch {
	case errors.Is(err, delivery.ErrNotWaiting), errors.Is(err, delivery.ErrMovedOn), errors.Is(err, delivery.ErrNoNote), errors.Is(err, delivery.ErrEnded),
		errors.Is(err, delivery.ErrNotEnded), errors.Is(err, delivery.ErrNoReopenNote), errors.Is(err, delivery.ErrPullMerged), errors.Is(err, delivery.ErrIssueClosed),
		errors.Is(err, delivery.ErrProjectChanged), errors.Is(err, delivery.ErrBranchGone), errors.Is(err, store.ErrOtherOpen),
		errors.Is(err, store.ErrStale), errors.Is(err, store.ErrChangeTime), errors.Is(err, store.ErrOtherChange), errors.Is(err, delivery.ErrIssueChanged),
		errors.Is(err, delivery.ErrNewRepo), errors.Is(err, delivery.ErrOpened), errors.Is(err, delivery.ErrOpening), errors.Is(err, delivery.ErrNobodyKnows), errors.Is(err, delivery.ErrOnlyOpened):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, store.ErrNoIdea), errors.Is(err, delivery.ErrHasIssue), errors.Is(err, delivery.ErrNotOpen), errors.Is(err, delivery.ErrIdeaChanged), errors.Is(err, delivery.ErrWeakness), errors.Is(err, delivery.ErrIdeaKind):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, store.ErrNoDelivery):
		h.failed(w, token, "delivery", err)
		return
	case errors.Is(err, delivery.ErrNoIssue), errors.Is(err, store.ErrNoProject):
		// It may have been there for an earlier request, but then the Hub would know the id.
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, delivery.ErrUnsure):
		h.Logger.Error(what+" of a delivery", "client", token.Name, "delivery", id, "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	case err != nil:
		// Nothing was changed. The reason can be GitHub, which a retry can need.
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
