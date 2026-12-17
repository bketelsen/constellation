package hub

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// What the looks of the stewards bring (ADR-0037). A look itself changes nothing here: the owner or the chief asks for it, and picks an idea.
// Only a paired browser puts a suggested line into a notebook.

const (
	decidedIdeas = 20
	lastLooks    = 10
)

func (h *Hub) serveIdeas(w http.ResponseWriter, r *http.Request, token store.Token) {
	open, parked, decided, err := h.Store.Ideas(r.Context(), decidedIdeas)
	if err != nil {
		h.failed(w, token, "ideas", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, api.IdeaList{At: h.Clock.Now().UTC(), App: h.app.Version(), Open: ideasOf(open), Parked: ideasOf(parked), Decided: ideasOf(decided)})
}

func (h *Hub) serveIdea(w http.ResponseWriter, r *http.Request, token store.Token) {
	i, err := h.Store.Idea(r.Context(), r.PathValue("idea"))
	switch {
	case errors.Is(err, store.ErrNoIdea):
		http.Error(w, err.Error(), http.StatusNotFound)
	case err != nil:
		h.failed(w, token, "idea", err)
	default:
		public := false
		if i.Weakness {
			s, err := h.Store.Steward(r.Context(), i.Steward)
			if err != nil {
				h.failed(w, token, "idea", err)
				return
			}
			public = !s.Private
		}
		h.writeJSON(w, http.StatusOK, token, h.ideaPage(i, public))
	}
}

// ideaPage has what is known without GitHub. Public says that the idea names a weakness of a public repository.
func (h *Hub) ideaPage(i store.Idea, public bool) api.IdeaPage {
	page := api.IdeaPage{At: h.Clock.Now().UTC(), App: h.app.Version(), Idea: ideaOf(i), Evidence: []api.IdeaEvidence{}}
	if !i.Named {
		page.Text = &i.Body
	}
	if i.Issue == 0 {
		page.Digest = new(api.IssueDigest(delivery.IdeaDigest(i)))
	}
	if i.Task != "" {
		page.Task = new(events.Ulid(i.Task))
	}
	for _, v := range i.Evidence {
		page.Evidence = append(page.Evidence, evidenceOf(i, v))
	}
	if i.State != api.IdeaStateOpen || i.Issue != 0 {
		return page
	}
	// Whether a private repository is still private is asked at the pick.
	switch asks := !i.AskedAt.IsZero(); {
	case public:
		page.Stops = new(delivery.ErrWeakness.Error())
	case asks && h.Clock.Now().Sub(i.AskedAt) < delivery.NewIssueTime:
		page.Stops = new("the Hub has asked GitHub to open its issue, and waits for the answer")
	case asks:
		page.Unsure = new(true)
	}
	return page
}

// evidenceOf makes the link itself, and only to the repository of the idea: what an agent returns is no address.
func evidenceOf(i store.Idea, v runner.Evidence) api.IdeaEvidence {
	out := api.IdeaEvidence{Note: v.Note}
	at := "https://github.com/" + i.Repo
	switch {
	case v.Path != nil:
		place, hash := *v.Path, ""
		if v.Line != nil {
			hash = fmt.Sprintf("#L%d", *v.Line)
			place += fmt.Sprintf(":%d", *v.Line)
		}
		out.Place = &place
		if i.Head != "" {
			parts := strings.Split(*v.Path, "/")
			for n := range parts {
				parts[n] = url.PathEscape(parts[n])
			}
			out.Url = new(at + "/blob/" + i.Head + "/" + strings.Join(parts, "/") + hash)
		}
	case v.Number != nil:
		// GitHub leads to the pull request when it is one.
		out.Place, out.Url = new(fmt.Sprintf("#%d", *v.Number)), new(fmt.Sprintf("%s/issues/%d", at, *v.Number))
	}
	return out
}

func (h *Hub) serveChangeIdea(w http.ResponseWriter, r *http.Request, token store.Token) {
	var body api.ChangeIdea
	if !readBody(w, r, wire.API, 256<<10, &body) {
		return
	}
	id := r.PathValue("idea")
	to := store.IdeaChange{Body: body.Text}
	if body.State != nil {
		to.State = api.IdeaState(*body.State)
	}
	if body.Reason != nil {
		to.Reason = strings.TrimSpace(*body.Reason)
	}
	if body.Title != nil {
		to.Title = new(string(*body.Title))
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), changeTime)
	defer cancel()
	text := func(s *string) string {
		if s == nil {
			return "-"
		}
		return fmt.Sprintf("%x", sha256.Sum256([]byte(*s)))
	}
	err := h.Store.ChangeIdea(ctx, id, to, token.Name, store.Change{ID: string(body.ChangeID), Request: fmt.Sprintf("idea %s %s %q %s %s", id, to.State, to.Reason, text(to.Title), text(to.Body))})
	switch {
	case errors.Is(err, store.ErrNoIdea), errors.Is(err, store.ErrIdeaMoved), errors.Is(err, store.ErrIdeaText), errors.Is(err, store.ErrChangeTime), errors.Is(err, store.ErrOtherChange):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		h.failed(w, token, "idea", err)
		return
	}
	h.Logger.Info("idea changed", "by", token.Name, "idea", id, "state", to.State, "text", to.Title != nil || to.Body != nil)
	h.serveIdea(w, r, token)
}

func (h *Hub) servePickIdea(w http.ResponseWriter, r *http.Request, token store.Token) {
	var body api.PickIdea
	if !readBody(w, r, wire.API, 256<<10, &body) {
		return
	}
	if h.Issues == nil {
		http.Error(w, "this Hub runs no deliveries: it was started without -deliveries", http.StatusNotFound)
		return
	}
	p := delivery.Pick{Idea: r.PathValue("idea"), Browser: token.Name, Chief: token.Kind == auth.Chief}
	switch {
	case body.Title != nil && body.Text != nil && body.Digest == nil:
		p.Title, p.Body = string(*body.Title), *body.Text
	case body.Title == nil && body.Text == nil && body.Digest != nil:
		p.Digest = string(*body.Digest)
	default:
		http.Error(w, "a pick has either the title and the text, or the digest of both", http.StatusBadRequest)
		return
	}
	h.changeDelivery(w, r, token, "pick", &body.ChangeID, func(ctx context.Context, changeID string) (string, error) {
		p.ChangeID = changeID
		d, err := h.Issues.Pick(ctx, p)
		return d.ID, err
	})
}

func (h *Hub) serveLook(w http.ResponseWriter, r *http.Request, token store.Token) {
	var body api.LookNow
	if !readBody(w, r, wire.API, 4<<10, &body) {
		return
	}
	name := r.PathValue("steward")
	if body.Stop != nil && *body.Stop {
		h.changeSteward(w, r, token, name, "stop looks", func(ctx context.Context) error {
			return h.Store.StopLooks(ctx, name, token.Name, store.Change{ID: string(body.ChangeID), Request: "stop looks " + name})
		})
		return
	}
	h.changeSteward(w, r, token, name, "look", func(ctx context.Context) error {
		if h.Looks == nil {
			return &delivery.Hindrance{Why: "this Hub has nobody who can look"}
		}
		return h.Looks.Ask(ctx, name, token.Name, string(body.ChangeID))
	})
}

func (h *Hub) serveDecideLine(w http.ResponseWriter, r *http.Request, token store.Token) {
	var body api.DecideLine
	if !readBody(w, r, wire.API, 4<<10, &body) {
		return
	}
	name, id := r.PathValue("steward"), r.PathValue("line")
	h.changeSteward(w, r, token, name, "suggested line", func(ctx context.Context) error {
		return h.Store.DecideLine(ctx, name, id, body.Add, int64(body.Seen), token.Name, store.Change{ID: string(body.ChangeID), Request: fmt.Sprintf("line %s %s %t %d", name, id, body.Add, body.Seen)})
	})
}

// looked adds to the page of a steward what its looks have brought.
func (h *Hub) looked(ctx context.Context, name string, page *api.StewardPage) error {
	lines, err := h.Store.SuggestedLines(ctx, name)
	if err != nil {
		return err
	}
	for _, l := range lines {
		page.Lines = append(page.Lines, api.SuggestedLine{ID: events.Ulid(l.ID), Text: l.Text, Project: project.Name(l.Project), At: l.At})
	}
	looks, err := h.Store.Looks(ctx, name, lastLooks)
	if err != nil {
		return err
	}
	for _, l := range looks {
		runs, err := h.Store.TaskRuns(ctx, l.Tasks)
		if err != nil {
			return err
		}
		out := api.Look{ID: events.Ulid(l.ID), Project: project.Name(l.Project), By: l.By, At: l.At, State: l.State, Ideas: l.Ideas, Tasks: runs}
		if !l.EndedAt.IsZero() {
			out.EndedAt = &l.EndedAt
		}
		if l.Why != "" {
			out.Why = &l.Why
		} else if n := len(runs); l.State == api.LookStateWorking && n > 0 {
			out.Why = runs[n-1].Reason
		}
		page.Looks = append(page.Looks, out)
	}
	return nil
}

func ideasOf(all []store.Idea) []api.Idea {
	out := []api.Idea{}
	for _, i := range all {
		out = append(out, ideaOf(i))
	}
	return out
}

func ideaOf(i store.Idea) api.Idea {
	out := api.Idea{ID: events.Ulid(i.ID), Steward: api.StewardName(i.Steward), Project: project.Name(i.Project), Repo: i.Repo, Title: i.Title, Why: i.Why,
		Benefit: api.IdeaBenefit(i.Benefit), Size: api.IdeaSize(i.Size), State: i.State, At: i.At}
	if i.Issue != 0 {
		out.Issue = &i.Issue
	}
	if i.Weakness {
		out.Weakness = &i.Weakness
	}
	if i.Reason != "" {
		out.Reason = &i.Reason
	}
	if !i.ChangedAt.IsZero() {
		out.ChangedAt = &i.ChangedAt
	}
	if i.By != "" {
		out.By = &i.By
	}
	if i.Delivery != "" {
		out.Delivery = new(events.Ulid(i.Delivery))
	}
	return out
}
