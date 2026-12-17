package hub

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

// Stewards and their notebooks (ADR-0037). The chief makes a steward and asks for another text of its notebook. Only a paired browser
// writes one, because each later plan gets it.

// notebookBody is enough for a notebook, also when JSON writes each character as an escape.
const notebookBody = 128 << 10

// olderNotebooks is how many versions the page has beside the one of now.
const olderNotebooks = 10

func (h *Hub) guardStewards(next func(http.ResponseWriter, *http.Request, store.Token), also ...string) http.HandlerFunc {
	return h.guardBrowser(func(w http.ResponseWriter, r *http.Request, token store.Token) {
		if h.Stewards == nil {
			http.Error(w, "this Hub runs no deliveries: it was started without -deliveries", http.StatusNotFound)
			return
		}
		next(w, r, token)
	}, also...)
}

func (h *Hub) serveStewards(w http.ResponseWriter, r *http.Request, token store.Token) {
	all, err := h.Store.Stewards(r.Context())
	if err != nil {
		h.failed(w, token, "stewards", err)
		return
	}
	free, err := h.Stewards.FreeProjects(r.Context())
	if err != nil {
		h.failed(w, token, "stewards", err)
		return
	}
	out := api.StewardList{At: h.Clock.Now().UTC(), App: h.app.Version(), Stewards: []api.Steward{}, Free: names(free)}
	for _, s := range all {
		out.Stewards = append(out.Stewards, stewardOf(s))
	}
	h.writeJSON(w, http.StatusOK, token, out)
}

func (h *Hub) serveSteward(w http.ResponseWriter, r *http.Request, token store.Token) {
	page, err := h.stewardPage(r.Context(), r.PathValue("steward"))
	switch {
	case errors.Is(err, store.ErrNoSteward):
		http.Error(w, err.Error(), http.StatusNotFound)
	case err != nil:
		h.failed(w, token, "steward", err)
	default:
		h.writeJSON(w, http.StatusOK, token, page)
	}
}

func (h *Hub) stewardPage(ctx context.Context, name string) (page api.StewardPage, err error) {
	s, err := h.Store.Steward(ctx, name)
	if err != nil {
		return page, err
	}
	repos, err := h.Stewards.StewardRepos(ctx, s)
	if err != nil {
		return page, err
	}
	free, err := h.Stewards.FreeProjects(ctx)
	if err != nil {
		return page, err
	}
	older, err := h.Store.Notebooks(ctx, name, olderNotebooks+1)
	if err != nil {
		return page, err
	}
	taps, err := h.Store.WaitingTaps(ctx)
	if err != nil {
		return page, err
	}
	page = api.StewardPage{At: h.Clock.Now().UTC(), App: h.app.Version(), Steward: stewardOf(s), Repos: []api.StewardRepo{}, Free: names(free), Older: []api.Notebook{}}
	for _, r := range repos {
		out := api.StewardRepo{Project: project.Name(r.Project)}
		if r.Repo != "" {
			out.Repo = &r.Repo
		}
		if r.Without != "" {
			out.Without = &r.Without
		}
		page.Repos = append(page.Repos, out)
	}
	for _, n := range older {
		if n.Version < s.Notebook.Version {
			page.Older = append(page.Older, notebookOf(n))
		}
	}
	for _, t := range taps {
		if t.Steward == s.Name {
			page.Taps = append(page.Taps, tapOf(t))
		}
	}
	return page, h.looked(ctx, name, &page)
}

func (h *Hub) serveSaveSteward(w http.ResponseWriter, r *http.Request, token store.Token) {
	var body api.SaveSteward
	if !readBody(w, r, wire.API, 16<<10, &body) {
		return
	}
	name := r.PathValue("steward")
	if !stewardName(name) {
		http.Error(w, "the name of a steward has only small letters, digits and -, and at most 40 characters", http.StatusBadRequest)
		return
	}
	h.changeSteward(w, r, token, name, "projects", func(ctx context.Context) error {
		return h.Stewards.SaveSteward(ctx, name, plain(body.Join), plain(body.Leave), token.Name, string(body.ChangeID))
	})
}

func (h *Hub) serveSaveNotebook(w http.ResponseWriter, r *http.Request, token store.Token) {
	var body api.SaveNotebook
	if !readBody(w, r, wire.API, notebookBody, &body) {
		return
	}
	name := r.PathValue("steward")
	h.changeSteward(w, r, token, name, "notebook", func(ctx context.Context) error {
		return h.Store.SaveNotebook(ctx, name, string(body.Text), int64(body.Seen), token.Name, store.Change{ID: string(body.ChangeID), Request: fmt.Sprintf("notebook %s %d %x", name, body.Seen, sha256.Sum256([]byte(body.Text)))})
	})
}

// changeSteward goes on when the connection ends, so that the same request again finds it done.
func (h *Hub) changeSteward(w http.ResponseWriter, r *http.Request, token store.Token, name, what string, change func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), changeTime)
	defer cancel()
	err := change(ctx)
	var no *delivery.Hindrance
	switch {
	case errors.As(err, &no), errors.Is(err, store.ErrNoSteward), errors.Is(err, store.ErrStewardKind), errors.Is(err, store.ErrStewardTaken), errors.Is(err, store.ErrManyStewards),
		errors.Is(err, store.ErrNotebookMoved), errors.Is(err, delivery.ErrNotAtGitHub), errors.Is(err, store.ErrChangeTime), errors.Is(err, store.ErrOtherChange),
		errors.Is(err, store.ErrLooking), errors.Is(err, store.ErrNotLooking), errors.Is(err, store.ErrNoProjects), errors.Is(err, store.ErrFullList), errors.Is(err, store.ErrNoLine), errors.Is(err, store.ErrFullNotebook):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, delivery.ErrKindUnknown):
		h.Logger.Warn("a steward cannot be changed", "steward", name, "error", err)
		http.Error(w, delivery.ErrKindUnknown.Error(), http.StatusBadGateway)
		return
	case err != nil:
		h.failed(w, token, "steward", err)
		return
	}
	h.Logger.Info("steward changed", "by", token.Name, "steward", name, "what", what)
	h.serveSteward(w, r, token)
}

func stewardName(name string) bool {
	if name == "" || len(name) > 40 || name[0] == '-' {
		return false
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func stewardOf(s store.Steward) api.Steward {
	kind := api.StewardKindPublic
	if s.Private {
		kind = api.StewardKindPrivate
	}
	out := api.Steward{Name: api.StewardName(s.Name), Kind: kind, Projects: names(s.Projects), Notebook: notebookOf(s.Notebook)}
	if s.Ideas > 0 {
		out.Ideas = &s.Ideas
	}
	return out
}

func notebookOf(n store.Notebook) api.Notebook {
	out := api.Notebook{Version: int(n.Version), Text: api.NotebookText(n.Text)}
	if n.Version > 0 {
		out.Browser, out.At = &n.Browser, &n.At
	}
	return out
}

func plain(all []project.Name) (out []string) {
	for _, n := range all {
		out = append(out, string(n))
	}
	return out
}

func names(all []string) []project.Name {
	out := []project.Name{}
	for _, n := range all {
		out = append(out, project.Name(n))
	}
	return out
}
