package hub

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

// refinedIn finds the refinement of an issue among those that go on.
func refinedIn(open []api.RefinementLine, repo string, number int) *api.RefinementLine {
	for _, r := range open {
		if r.Number == number && strings.EqualFold(r.Repo, repo) {
			return &r
		}
	}
	return nil
}

// serveRefine lets an agent read an issue and the code (ADR-0034).
func (h *Hub) serveRefine(w http.ResponseWriter, r *http.Request, token store.Token) {
	name, number, ok := issueIn(w, r)
	var ask api.RefineIssue
	if !ok || !readBody(w, r, wire.API, 4<<10, &ask) {
		return
	}
	h.changeRefinement(w, r, token, "begin", func(ctx context.Context) (string, error) {
		return h.Issues.Refine(ctx, delivery.Start{Project: name, Number: number, Digest: string(ask.Digest), Browser: token.Name, ChangeID: string(ask.ChangeID)})
	})
}

func (h *Hub) serveAnswer(w http.ResponseWriter, r *http.Request, token store.Token) {
	var a api.AnswerRefinement
	if !readBody(w, r, wire.API, 64<<10, &a) {
		return
	}
	note := ""
	if a.Note != nil {
		note = *a.Note
	}
	id := r.PathValue("refinement")
	h.changeRefinement(w, r, token, "answer", func(ctx context.Context) (string, error) {
		return id, h.Issues.Answer(ctx, id, a.Round, note, string(a.ChangeID))
	})
}

func (h *Hub) serveUpdate(w http.ResponseWriter, r *http.Request, token store.Token) {
	var u api.UpdateIssue
	if !readBody(w, r, wire.API, 256<<10, &u) {
		return
	}
	id := r.PathValue("refinement")
	h.changeRefinement(w, r, token, "update", func(ctx context.Context) (string, error) {
		return id, h.Issues.Update(ctx, delivery.Update{ID: id, Title: u.Title, Text: u.Text, Start: u.Start, Browser: token.Name, ChangeID: string(u.ChangeID), Chief: token.Kind == auth.Chief})
	})
}

func (h *Hub) serveEnd(w http.ResponseWriter, r *http.Request, token store.Token) {
	var e api.EndRefinement
	if !readBody(w, r, wire.API, 4<<10, &e) {
		return
	}
	id := r.PathValue("refinement")
	h.changeRefinement(w, r, token, "end", func(ctx context.Context) (string, error) {
		return id, h.Issues.End(ctx, id, string(e.ChangeID))
	})
}

// changeRefinement does what a page asks for once, as changeDelivery does, and answers with the line of the refinement.
// With 409 and 502 it is not done, and with 500 nobody knows, so the page asks again.
func (h *Hub) changeRefinement(w http.ResponseWriter, r *http.Request, token store.Token, what string, change func(ctx context.Context) (id string, err error)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), changeTime)
	defer cancel()
	id, err := change(ctx)
	if err != nil {
		code, text := http.StatusBadGateway, "the Hub cannot do this at the moment: "+err.Error()
		for _, refused := range []error{delivery.ErrIssueChanged, delivery.ErrIssueMoved, delivery.ErrNoIssue, delivery.ErrNoAnswer, delivery.ErrNoTitle, delivery.ErrTooLong,
			delivery.ErrDelivered, delivery.ErrOnlyUpdated, delivery.ErrUpdateLost, store.ErrRefinementMoved, store.ErrNoRefinement, store.ErrNoProject, store.ErrChangeTime, store.ErrOtherChange} {
			if errors.Is(err, refused) {
				code, text = http.StatusConflict, err.Error()
			}
		}
		if errors.Is(err, delivery.ErrUnsure) {
			code, text = http.StatusInternalServerError, err.Error()
		}
		if code != http.StatusConflict {
			h.Logger.Error(what+" of a refinement", "browser", token.Name, "refinement", id, "error", err)
		}
		http.Error(w, text, code)
		return
	}
	h.Logger.Info(what+" of a refinement", "browser", token.Name, "refinement", id)
	after, err := h.refinement(ctx, id)
	if err != nil {
		h.Logger.Error("refinement", "browser", token.Name, "refinement", id, "error", err)
		http.Error(w, "this is done, but the Hub cannot read where it is now", http.StatusInternalServerError)
		return
	}
	h.writeJSON(w, http.StatusOK, token, api.RefinementLine{ID: after.ID, Project: after.Project, Repo: after.Repo, Number: after.Number, Title: after.Title, State: after.State})
}

// serveRefinement answers with what was said about an issue. It asks nothing of GitHub.
func (h *Hub) serveRefinement(w http.ResponseWriter, r *http.Request, token store.Token) {
	out, err := h.refinement(r.Context(), r.PathValue("refinement"))
	switch {
	case errors.Is(err, store.ErrNoRefinement):
		http.Error(w, err.Error(), http.StatusNotFound)
	case err != nil:
		h.failed(w, token, "refinement", err)
	default:
		h.writeJSON(w, http.StatusOK, token, out)
	}
}

func (h *Hub) refinement(ctx context.Context, id string) (api.Refinement, error) {
	r, err := h.Store.Refinement(ctx, id)
	if err != nil {
		return api.Refinement{}, err
	}
	home, err := h.Store.Home(ctx, 0)
	if err != nil {
		return api.Refinement{}, err
	}
	out := api.Refinement{At: home.At, App: h.app.Version(), ID: events.Ulid(r.ID), Project: project.Name(r.Project), Repo: r.Repo, Number: r.Issue,
		Title: r.Title, Body: r.Body, By: r.By, Delivery: openOf(home.Deliveries, r.Repo, r.Issue), Rounds: []api.RefinementRound{}}
	if r.Keeps != "" {
		out.Keeps = &r.Keeps
	}
	for _, n := range r.Rounds {
		round := api.RefinementRound{At: n.At}
		if n.Note != "" {
			round.Note = new(n.Note)
		}
		state, why := delivery.RoundState(n)
		out.State, out.Waits = state, nil
		switch state {
		case api.RefinementStateAsks:
			round.Questions = new(cleantext.Clean(*n.Task.Result.Blocked))
		case api.RefinementStateDraft:
			// The owner changes it and sends it back, so it has no character that they cannot see.
			round.Title, round.Text = new(cleantext.Clean(strings.Join(strings.Fields(*n.Task.Result.Title), " "))), new(cleantext.Clean(*n.Task.Result.Body))
		case api.RefinementStateFailed:
			if why == "" {
				why = "it does not say why"
			}
			round.Failed = &why
		case api.RefinementStateWorking:
			if why != "" {
				out.Waits = &why
			}
		}
		out.Rounds = append(out.Rounds, round)
	}
	if !r.Open {
		out.State, out.Waits = api.RefinementStateEnded, nil
		if r.NewTitle != "" && !r.Updated {
			out.Unsure = new(true)
		}
		if r.Updated {
			out.State = api.RefinementStateUpdated
		}
	}
	return out, nil
}
