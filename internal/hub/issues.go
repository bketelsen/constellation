package hub

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

// guardIssues lets only a paired browser in. A start there is an approval by the owner, and a
// client token can be that of an agent.
func (h *Hub) guardIssues(next func(http.ResponseWriter, *http.Request, store.Token), also ...string) http.HandlerFunc {
	return h.guardBrowser(func(w http.ResponseWriter, r *http.Request, token store.Token) {
		if h.Issues == nil {
			http.Error(w, "this Hub runs no deliveries: it was started without -deliveries", http.StatusNotFound)
			return
		}
		next(w, r, token)
	}, also...)
}

// serveIssues answers with the open issues of all projects.
func (h *Hub) serveIssues(w http.ResponseWriter, r *http.Request, token store.Token) {
	list, err := h.issues(r.Context())
	if err != nil {
		h.failed(w, token, "issues", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, list)
}

func (h *Hub) issues(ctx context.Context) (api.IssueList, error) {
	all, err := h.Issues.Issues(ctx)
	if err != nil {
		return api.IssueList{}, err
	}
	// After GitHub, so that an issue that was started meanwhile has its delivery.
	home, err := h.Store.Home(ctx, 0)
	if err != nil {
		return api.IssueList{}, err
	}
	list := api.IssueList{At: home.At, App: h.app.Version(), Projects: []api.ProjectIssues{}}
	for _, p := range all {
		out := api.ProjectIssues{Project: project.Name(p.Project), Issues: []api.IssueLine{}, More: p.More}
		if p.Repo != "" {
			out.Repo = &p.Repo
		}
		if p.Err != nil {
			h.Logger.Warn("the issues of a project cannot be read", "project", p.Project, "error", p.Err)
			out.Error = new(p.Err.Error())
		}
		for _, i := range p.Issues {
			out.Issues = append(out.Issues, api.IssueLine{Number: i.Number, Title: i.Title, CreatedAt: i.CreatedAt, Delivery: openOf(home.Deliveries, p.Repo, i.Number), Refinement: refinedIn(home.Refinements, p.Repo, i.Number)})
		}
		list.Projects = append(list.Projects, out)
	}
	return list, nil
}

// openOf finds the delivery of an issue among the open ones.
func openOf(open []api.DeliverySummary, repo string, number int) *api.DeliverySummary {
	for _, d := range open {
		if d.Issue == number && strings.EqualFold(d.Repo, repo) {
			return &d
		}
	}
	return nil
}

// serveIssue answers with one open issue, as it is at GitHub now.
func (h *Hub) serveIssue(w http.ResponseWriter, r *http.Request, token store.Token) {
	name, number, ok := issueIn(w, r)
	if !ok {
		return
	}
	out, err := h.issue(r.Context(), name, number)
	switch {
	case errors.Is(err, delivery.ErrNoIssue), errors.Is(err, store.ErrNoProject):
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	case err != nil:
		h.Logger.Warn("an issue cannot be read", "project", name, "issue", number, "error", err)
		http.Error(w, "the Hub cannot read this issue at the moment: "+err.Error(), http.StatusBadGateway)
		return
	}
	h.writeJSON(w, http.StatusOK, token, out)
}

func (h *Hub) issue(ctx context.Context, name string, number int) (api.Issue, error) {
	repo, i, err := h.Issues.Issue(ctx, name, number)
	if err != nil {
		return api.Issue{}, err
	}
	home, err := h.Store.Home(ctx, 0)
	if err != nil {
		return api.Issue{}, err
	}
	out := api.Issue{At: home.At, App: h.app.Version(), Project: project.Name(name), Repo: repo, Number: i.Number, Title: i.Title, Body: i.Body,
		By: i.By, CreatedAt: i.CreatedAt, Digest: api.IssueDigest(i.Digest(repo)), Delivery: openOf(home.Deliveries, repo, i.Number), Refinement: refinedIn(home.Refinements, repo, i.Number)}
	if i.Level != "" {
		out.Level = new(api.IssueLevel(i.Level))
	}
	return out, nil
}

// serveStart starts a delivery of an issue, as an approval by the owner.
func (h *Hub) serveStart(w http.ResponseWriter, r *http.Request, token store.Token) {
	name, number, ok := issueIn(w, r)
	var start api.StartIssue
	if !ok || !readBody(w, r, wire.API, 4<<10, &start) {
		return
	}
	h.changeDelivery(w, r, token, "start", &start.ChangeID, func(ctx context.Context, changeID string) (string, error) {
		d, err := h.Issues.Start(ctx, delivery.Start{Project: name, Number: number, Digest: string(start.Digest), Browser: token.Name, ChangeID: changeID, Chief: token.Kind == auth.Chief})
		return d.ID, err
	})
}

// serveNewIssue opens an issue at GitHub with the words of the owner, and starts a delivery of it.
func (h *Hub) serveNewIssue(w http.ResponseWriter, r *http.Request, token store.Token) {
	var n api.NewIssue
	if !readBody(w, r, wire.API, 256<<10, &n) {
		return
	}
	h.changeDelivery(w, r, token, "new issue", &n.ChangeID, func(ctx context.Context, changeID string) (string, error) {
		d, err := h.Issues.Open(ctx, delivery.NewIssue{Project: r.PathValue("project"), Repo: n.Repo, Title: n.Title, Body: n.Text, Offer: string(n.Offer), Browser: token.Name, ChangeID: changeID, Chief: token.Kind == auth.Chief})
		return d.ID, err
	})
}

// issueIn returns the project and the number in the path.
func issueIn(w http.ResponseWriter, r *http.Request) (name string, number int, ok bool) {
	number, err := strconv.Atoi(r.PathValue("issue"))
	if err != nil || number < 1 {
		http.Error(w, "an issue has a number", http.StatusNotFound)
		return "", 0, false
	}
	return r.PathValue("project"), number, true
}
