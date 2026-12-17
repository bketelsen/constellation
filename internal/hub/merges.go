package hub

import (
	"cmp"
	"context"
	"errors"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// guardMerges lets only a paired browser in: what the Hub may merge is the owner's to say, and a
// client token can be that of an agent.
func (h *Hub) guardMerges(next func(http.ResponseWriter, *http.Request, store.Token), also ...string) http.HandlerFunc {
	return h.guardBrowser(func(w http.ResponseWriter, r *http.Request, token store.Token) {
		if h.Merges == nil {
			http.Error(w, "this Hub runs no deliveries: it was started without -deliveries", http.StatusNotFound)
			return
		}
		next(w, r, token)
	}, also...)
}

// serveMergeRules answers with each branch that the Hub could merge into, and the rule for it.
func (h *Hub) serveMergeRules(w http.ResponseWriter, r *http.Request, token store.Token) {
	all, err := h.Merges.MergeRules(r.Context())
	if err != nil {
		h.failed(w, token, "merge rules", err)
		return
	}
	out := api.MergeRules{At: h.Clock.Now().UTC(), App: h.app.Version(), Branches: []api.MergeBranch{}}
	for _, b := range all {
		branch := api.MergeBranch{Repo: b.Repo, Base: b.Base, Projects: []project.Name{}, Changes: int(b.Changes)}
		for _, p := range b.Projects {
			branch.Projects = append(branch.Projects, project.Name(p))
		}
		if b.Rule != nil {
			branch.Rule = new(ruleOf(*b.Rule))
		}
		out.Branches = append(out.Branches, branch)
	}
	h.writeJSON(w, http.StatusOK, token, out)
}

// serveSetMergeRule changes one rule. The body is a SetMergeRule of schema/api.schema.json. It goes
// on when the connection ends, so that the same request again finds it done.
func (h *Hub) serveSetMergeRule(w http.ResponseWriter, r *http.Request, token store.Token) {
	var body api.SetMergeRule
	if !readBody(w, r, wire.API, 4<<10, &body) {
		return
	}
	upTo, seen := "", delivery.NotSeen
	if body.UpTo != nil {
		if body.Seen == nil {
			http.Error(w, "to turn a rule on, the request has to say which changes the page has seen", http.StatusBadRequest)
			return
		}
		upTo, seen = string(*body.UpTo), *body.Seen
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), changeTime)
	defer cancel()
	err := h.Merges.SetMergeRule(ctx, body.Repo, body.Base, upTo, int64(seen), token.Name, string(body.ChangeID))
	switch {
	case errors.Is(err, delivery.ErrNoBranch), errors.Is(err, delivery.ErrRuleChanged), errors.Is(err, store.ErrChangeTime), errors.Is(err, store.ErrOtherChange):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		h.failed(w, token, "merge rule", err)
		return
	}
	h.Logger.Info("merge rule", "browser", token.Name, "repo", body.Repo, "base", body.Base, "upTo", cmp.Or(upTo, "off"))
	h.serveMergeRules(w, r, token)
}

func ruleOf(r store.MergeRule) api.MergeRule {
	return api.MergeRule{UpTo: api.MergeLevel(r.UpTo), Browser: r.Browser, At: r.At}
}

// mergesOf says what rules did about a delivery, nil when none did anything.
func mergesOf(tries []store.MergeTry) (out []api.MergeTry) {
	for _, t := range tries {
		m := api.MergeTry{Head: runner.Commit(t.Head), Rule: ruleOf(t.Rule), At: t.At}
		if !t.AskedAt.IsZero() {
			m.AskedAt = &t.AskedAt
		}
		if t.Refused != "" {
			m.Refused = &t.Refused
		}
		out = append(out, m)
	}
	return out
}
