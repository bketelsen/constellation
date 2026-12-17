package hub

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

// What cannot be undone waits for a tap of the owner (ADR-0035). The chief can only ask, and what the owner
// reads before they tap comes from the records of the Hub and from GitHub, and never from the chief.

// tapsKept is how long the chief can read what the owner has decided.
const tapsKept = 24 * time.Hour

func (h *Hub) serveTaps(w http.ResponseWriter, r *http.Request, token store.Token) {
	all, err := h.Store.Taps(r.Context(), h.Clock.Now().Add(-tapsKept))
	if err != nil {
		h.failed(w, token, "taps", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, api.TapList{Taps: append([]api.Tap{}, tapsOf(all)...)})
}

// serveNewTap stores what the chief asks for. Nothing else happens.
func (h *Hub) serveNewTap(w http.ResponseWriter, r *http.Request, token store.Token) {
	if h.Merges == nil {
		http.Error(w, "this Hub runs no deliveries: it was started without -deliveries", http.StatusNotFound)
		return
	}
	var body api.NewTap
	if !readBody(w, r, wire.API, notebookBody, &body) {
		return
	}
	// What the same request has made before counts, also when it could not be asked for any more.
	change := store.Change{ID: string(body.ChangeID), Request: fmt.Sprintf("tap %s %s %d %s %s", body.Kind, deref(body.Repo), deref(body.Pull), deref(body.Base), deref(body.UpTo))}
	if body.Kind == api.TapKindNotebook {
		change.Request = fmt.Sprintf("tap notebook %s %d %x", deref(body.Steward), deref(body.Seen), sha256.Sum256([]byte(deref(body.Text))))
	}
	var t store.Tap
	id, done, err := h.Store.ChangeMade(r.Context(), change)
	if err == nil && done {
		t, err = h.Store.Tap(r.Context(), id)
	} else if err == nil {
		t, err = h.newTap(r.Context(), body)
	}
	if err == nil && !done {
		t.Author = token.Name
		h.tapping.Lock()
		t, err = h.Store.AskTap(r.Context(), t, change)
		h.tapping.Unlock()
	}
	var no *delivery.Hindrance
	switch {
	case errors.As(err, &no), errors.Is(err, store.ErrManyTaps), errors.Is(err, store.ErrNoTap), errors.Is(err, store.ErrChangeTime), errors.Is(err, store.ErrOtherChange):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		h.failed(w, token, "new tap", err)
		return
	}
	h.Logger.Info("the chief asks for a tap", "client", token.Name, "tap", t.ID, "kind", t.Kind, "repo", t.Repo, "pull", t.Pull, "steward", t.Steward)
	h.writeJSON(w, http.StatusOK, token, tapOf(t))
}

// newTap looks up what is asked for. An error that is a Hindrance says why it cannot be asked for.
func (h *Hub) newTap(ctx context.Context, body api.NewTap) (t store.Tap, err error) {
	no := func(format string, args ...any) (store.Tap, error) {
		return t, &delivery.Hindrance{Why: fmt.Sprintf(format, args...)}
	}
	t = store.Tap{Kind: body.Kind}
	if body.Kind == api.TapKindNotebook {
		if body.Steward == nil || body.Text == nil || body.Seen == nil || body.Repo != nil || body.Pull != nil || body.Base != nil || body.UpTo != nil {
			return no("a notebook needs a steward, a text and the version that it was made from, and nothing else")
		}
		text := store.NotebookText(string(*body.Text))
		s, err := h.Store.Steward(ctx, string(*body.Steward))
		switch {
		case errors.Is(err, store.ErrNoSteward):
			return no("%s", err)
		case err != nil:
			return t, err
		case s.Notebook.Version != int64(*body.Seen):
			return no("%s", store.ErrNotebookMoved)
		case s.Notebook.Text == text:
			return no("this is what the notebook says already")
		}
		t.Steward, t.Text, t.Seen = s.Name, text, s.Notebook.Version
		return t, nil
	}
	if body.Repo == nil || body.Steward != nil || body.Text != nil || body.Seen != nil {
		return no("this needs a repository, and nothing of a notebook")
	}
	if body.Kind == api.TapKindRule {
		if body.Base == nil || body.Pull != nil {
			return no("a merge rule needs a branch, and no pull request")
		}
		rules, err := h.Merges.MergeRules(ctx)
		if err != nil {
			return t, err
		}
		for _, r := range rules {
			if strings.EqualFold(r.Repo, *body.Repo) && r.Base == *body.Base {
				t.Repo, t.Base, t.Seen = r.Repo, r.Base, r.Changes
				if body.UpTo != nil {
					t.UpTo = string(*body.UpTo)
				}
				if upTo(r) == t.UpTo {
					return no("this is what holds already")
				}
				return t, nil
			}
		}
		return t, &delivery.Hindrance{Why: delivery.ErrNoBranch.Error()}
	}
	if body.Pull == nil || body.Base != nil || body.UpTo != nil {
		return no("a merge needs a pull request, and nothing else")
	}
	all, err := h.Store.Projects(ctx)
	if err != nil {
		return t, err
	}
	for _, p := range all {
		if name := repourl.GitHub(p.Spec.Repo); name != "" && strings.EqualFold(name, *body.Repo) {
			t.Repo = name
		}
	}
	if t.Repo == "" {
		return no("no project of this Hub has the repository %s", strconv.Quote(*body.Repo))
	}
	c, err := h.Merges.Look(ctx, t.Repo, *body.Pull)
	if err != nil {
		return t, err
	}
	if c.State != delivery.PullOpen {
		return no("pull request %d cannot be merged: %s", *body.Pull, c.Hindrance)
	}
	t.Pull, t.Title, t.Head, t.Base = *body.Pull, c.Title, c.Head, c.Base
	return t, nil
}

func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

func upTo(r delivery.Rule) string {
	if r.Rule == nil {
		return ""
	}
	return r.Rule.UpTo
}

// serveTap answers with the card of one.
func (h *Hub) serveTap(w http.ResponseWriter, r *http.Request, token store.Token) {
	page, err := h.tapPage(r.Context(), r.PathValue("tap"))
	switch {
	case errors.Is(err, store.ErrNoTap):
		http.Error(w, err.Error(), http.StatusNotFound)
	case err != nil:
		h.Logger.Error("tap", "client", token.Name, "tap", r.PathValue("tap"), "error", err)
		http.Error(w, "GitHub cannot be asked about this now", http.StatusBadGateway)
	default:
		h.writeJSON(w, http.StatusOK, token, page)
	}
}

func (h *Hub) tapPage(ctx context.Context, id string) (page api.TapPage, err error) {
	t, err := h.Store.Tap(ctx, id)
	if err != nil {
		return page, err
	}
	page.Tap = tapOf(t)
	if t.Outcome != "" {
		return page, nil
	}
	gone := func(why string) (api.TapPage, error) {
		page.Hindrance, page.Outdated = &why, new(true)
		return page, nil
	}
	if t.Kind == api.TapKindNotebook {
		s, err := h.Store.Steward(ctx, t.Steward)
		if err != nil {
			return page, err
		}
		if s.Notebook.Version != t.Seen {
			return gone("the notebook has been changed since")
		}
		page.Diff = new(store.NotebookDiff(s.Notebook.Text, t.Text))
		return page, nil
	}
	if t.Kind == api.TapKindRule {
		rules, err := h.Merges.MergeRules(ctx)
		if err != nil {
			return page, err
		}
		for _, r := range rules {
			if !strings.EqualFold(r.Repo, t.Repo) || r.Base != t.Base {
				continue
			}
			if now := upTo(r); now != "" {
				page.Now = new(api.MergeLevel(now))
			}
			if r.Changes != t.Seen {
				return gone("the rule has been changed since")
			}
			return page, nil
		}
		return gone(delivery.ErrNoBranch.Error())
	}
	c, err := h.Merges.Look(ctx, t.Repo, t.Pull)
	var no *delivery.Hindrance
	switch {
	case errors.As(err, &no) && no.Stays:
		return gone(no.Why)
	case err != nil:
		return page, err
	case c.State != delivery.PullOpen:
		return gone(c.Hindrance)
	}
	page.Pull = &api.TapPull{By: c.By, Files: c.Files, Additions: c.Additions, Removed: c.Removed, Level: c.Level}
	if c.Checks != "" {
		page.Pull.Checks = new(api.TapPullChecks(c.Checks))
	}
	if c.Head != t.Head || c.Base != t.Base {
		return gone("the pull request has changed since: it has another commit or another branch to go into")
	}
	why, err := h.unfinished(ctx, t)
	if err != nil {
		return page, err
	}
	if why == "" {
		why = c.Hindrance
	}
	if why != "" {
		page.Hindrance = &why
	}
	return page, nil
}

// unfinished says why the delivery of a pull request is not done with it, or "".
func (h *Hub) unfinished(ctx context.Context, t store.Tap) (string, error) {
	open, err := h.Store.DeliverySummaries(ctx, 0)
	if err != nil {
		return "", err
	}
	for _, d := range open {
		if strings.EqualFold(d.Repo, t.Repo) && d.Status.Pull != nil && *d.Status.Pull == t.Pull && d.Status.State != events.DeliveryStateStateReady {
			return fmt.Sprintf("its delivery is not ready: it is %s", strings.ReplaceAll(string(d.Status.State), "_", " ")), nil
		}
	}
	return "", nil
}

func (h *Hub) serveTapDone(w http.ResponseWriter, r *http.Request, token store.Token) {
	h.decideTap(w, r, token, true)
}

func (h *Hub) serveTapRejected(w http.ResponseWriter, r *http.Request, token store.Token) {
	h.decideTap(w, r, token, false)
}

// decideTap does what a paired browser has tapped, and nothing else than what its card has shown. It goes on when the connection
// ends, so that the same request again finds it done.
func (h *Hub) decideTap(w http.ResponseWriter, r *http.Request, token store.Token, approve bool) {
	var body api.DecideTap
	if !readBody(w, r, wire.API, 4<<10, &body) {
		return
	}
	id, changeID := r.PathValue("tap"), string(body.ChangeID)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), changeTime)
	defer cancel()
	h.tapping.Lock()
	defer h.tapping.Unlock()
	t, done, err := h.Store.TapMayChange(ctx, id, approve, changeID)
	if err == nil && !done {
		if approve {
			err = h.doTap(ctx, t, token, changeID, deref(body.Level))
		}
		if err == nil {
			err = h.Store.DecideTap(ctx, id, approve, token.Name, changeID)
		}
	}
	var no *delivery.Hindrance
	switch {
	case errors.As(err, &no), errors.Is(err, store.ErrNoTap), errors.Is(err, store.ErrTapDecided), errors.Is(err, delivery.ErrNoBranch), errors.Is(err, delivery.ErrRuleChanged), errors.Is(err, store.ErrNotebookMoved),
		errors.Is(err, store.ErrChangeTime), errors.Is(err, store.ErrOtherChange):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		h.failed(w, token, "tap", err)
		return
	}
	h.Logger.Info("the owner has tapped", "browser", token.Name, "tap", id, "kind", t.Kind, "repo", t.Repo, "pull", t.Pull, "steward", t.Steward, "approve", approve)
	if t, err = h.Store.Tap(ctx, id); err != nil {
		h.failed(w, token, "tap", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, api.TapPage{Tap: tapOf(t)})
}

func (h *Hub) doTap(ctx context.Context, t store.Tap, token store.Token, changeID, level string) error {
	if t.Kind == api.TapKindNotebook {
		return h.Store.SaveNotebook(ctx, t.Steward, t.Text, t.Seen, token.Name, store.Change{ID: changeID, Request: "notebook by tap " + t.ID})
	}
	if t.Kind == api.TapKindRule {
		return h.Merges.SetMergeRule(ctx, t.Repo, t.Base, t.UpTo, t.Seen, token.Name, changeID)
	}
	if why, err := h.unfinished(ctx, t); err != nil {
		return err
	} else if why != "" {
		return &delivery.Hindrance{Why: why}
	}
	// A label, or the list of risky paths in the base, can have changed while the card was on the screen.
	c, err := h.Merges.Look(ctx, t.Repo, t.Pull)
	if err != nil {
		return err
	}
	if c.State == delivery.PullOpen && (level == "" || c.Level < level) {
		return &delivery.Hindrance{Why: fmt.Sprintf("its level is %s now, and the card has shown %s: look at it again", c.Level, cmp.Or(level, "none"))}
	}
	return h.Merges.MergeTapped(ctx, t.Repo, t.Pull, t.Base, t.Head, t.Title)
}

func tapsOf(all []store.Tap) (out []api.Tap) {
	for _, t := range all {
		out = append(out, tapOf(t))
	}
	return out
}

func tapOf(t store.Tap) api.Tap {
	out := api.Tap{ID: events.Ulid(t.ID), Kind: t.Kind, Author: t.Author, CreatedAt: t.CreatedAt, State: api.TapStateOpen}
	switch t.Kind {
	case api.TapKindNotebook:
		out.Steward, out.Text = new(api.StewardName(t.Steward)), new(api.NotebookText(t.Text))
	case api.TapKindMerge:
		out.Repo, out.Base, out.Pull, out.Title, out.Head = &t.Repo, &t.Base, &t.Pull, &t.Title, &t.Head
	default:
		out.Repo, out.Base = &t.Repo, &t.Base
		if t.UpTo != "" {
			out.UpTo = new(api.MergeLevel(t.UpTo))
		}
	}
	if t.Outcome != "" {
		out.State, out.DecidedBy, out.DecidedAt = api.TapState(t.Outcome), &t.By, &t.DecidedAt
	}
	return out
}
