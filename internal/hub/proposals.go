package hub

import (
	"errors"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

// serveProposal returns a change of a project that needs the owner's approval, with all that it
// changes.
func (h *Hub) serveProposal(w http.ResponseWriter, r *http.Request, token store.Token) {
	page, err := h.Store.Proposal(r.Context(), r.PathValue("proposal"))
	switch {
	case errors.Is(err, store.ErrNoProposal):
		http.Error(w, err.Error(), http.StatusNotFound)
	case err != nil:
		h.failed(w, token, "proposal", err)
	default:
		page.App = h.app.Version()
		h.writeJSON(w, http.StatusOK, token, page)
	}
}

func (h *Hub) serveApprove(w http.ResponseWriter, r *http.Request, token store.Token) {
	h.decide(w, r, token, true)
}

func (h *Hub) serveReject(w http.ResponseWriter, r *http.Request, token store.Token) {
	h.decide(w, r, token, false)
}

// decide stores the decision of a paired browser. A client's token can ask for a change and can
// be that of an agent, so it decides nothing.
func (h *Hub) decide(w http.ResponseWriter, r *http.Request, token store.Token, approve bool) {
	var body api.DecideProjectProposal
	if !readBody(w, r, wire.API, 4<<10, &body) {
		return
	}
	id, what := r.PathValue("proposal"), "reject"
	if approve {
		what = "approve"
	}
	err := h.Store.DecideProposal(r.Context(), id, approve, store.PairedBrowser(token), string(body.ChangeID))
	switch {
	// 409 also for one that is gone: the page that asks again after a lost answer learns from it
	// that nothing was done.
	case errors.Is(err, store.ErrNoProposal), errors.Is(err, store.ErrDecided), errors.Is(err, store.ErrOutdated), errors.Is(err, store.ErrRepoInUse),
		errors.Is(err, store.ErrChangeTime), errors.Is(err, store.ErrOtherChange):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, store.ErrNoToken): // it was revoked a moment ago
		http.Error(w, "this browser is not paired any more", http.StatusUnauthorized)
		return
	case err != nil:
		h.failed(w, token, what+" a change of a project", err)
		return
	}
	h.poke() // a queued task may now fit a runner
	h.Logger.Info(what+" a change of a project", "browser", token.Name, "proposal", id)
	h.serveProposal(w, r, token)
}
