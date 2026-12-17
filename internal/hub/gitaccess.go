package hub

import (
	"context"
	"errors"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// serveGitAccess gives a runner access to the repository of a step that it holds the
// lease of (ADR-0020). An answer from 500 on says that the runner can ask again.
func (h *Hub) serveGitAccess(w http.ResponseWriter, r *http.Request, token store.Token) {
	var ask runner.GitAccessRequest
	if !readBody(w, r, wire.Runner, 1<<10, &ask) {
		return
	}
	fail := func(what string, err error) {
		h.Logger.Error(what, "runner", token.Name, "lease", ask.LeaseID, "error", err)
		http.Error(w, "the Hub cannot get access at the moment: "+what, http.StatusBadGateway)
	}
	step, err := h.Store.LeasedStep(r.Context(), token.ID, string(ask.LeaseID))
	switch {
	case errors.Is(err, store.ErrLeaseLost):
		http.Error(w, "the runner does not hold this lease, or its task is cancelled", http.StatusConflict)
		return
	case err != nil:
		fail("read the lease", err)
		return
	case step == nil || ask.Push && step.Kind != runner.StepKindCode:
		http.Error(w, "the task needs no such access", http.StatusForbidden)
		return
	case h.GitAccess == nil:
		http.Error(w, "this Hub runs no deliveries", http.StatusNotFound)
		return
	}
	// The repository that the owner approved the issue in, whatever the project says.
	repo, err := h.repoOf(r.Context(), step)
	if err != nil {
		fail("read what the step is for", err)
		return
	}
	access, err := h.GitAccess(r.Context(), repo, ask.Push)
	if err != nil {
		fail("ask GitHub", err)
		return
	}
	h.Logger.Info("access to a repository", "runner", token.Name, "repo", repo, "push", ask.Push, "step", step.Kind, "of", step.DeliveryID)
	h.writeJSON(w, http.StatusOK, token, access)
}

// repoOf returns the repository of the issue that the owner approved, for a step of its delivery or of its refinement, or the one that a
// look began with.
func (h *Hub) repoOf(ctx context.Context, step *runner.Step) (string, error) {
	if step.Kind == runner.StepKindRefine {
		r, err := h.Store.Refinement(ctx, string(step.DeliveryID))
		return r.Repo, err
	}
	if step.Kind == runner.StepKindLook {
		l, err := h.Store.Look(ctx, string(step.DeliveryID))
		return l.Repo, err
	}
	d, err := h.Store.Delivery(ctx, string(step.DeliveryID))
	return d.Approval.Repo, err
}
