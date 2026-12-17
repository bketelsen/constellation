package hub

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/chief"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

const (
	// chiefShown is how many turns the page has. The history of a question comes from them too.
	chiefShown = 30
	// chiefPoll is how long a runner's request for the next question stays open.
	chiefPoll = 25 * time.Second
	// chiefBody is more than the longest answer needs.
	chiefBody = 256 << 10
)

// errNewerAsk ends a request for the next question when its runner has made another one.
var errNewerAsk = errors.New("this runner has asked again since")

// chiefRunners is what the Hub knows of the runners of the chief only while it runs.
type chiefRunners struct {
	mu   sync.Mutex
	asks map[string]context.CancelCauseFunc // ends the open request of a runner
	seen map[string]time.Time
	news chan struct{} // closes with the next question
}

// ask makes this the one open request of a runner. The runner does not read the answer of an older
// one any more, so that must not take a question.
func (c *chiefRunners) ask(ctx context.Context, runnerID string) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if older := c.asks[runnerID]; older != nil {
		older(errNewerAsk)
	}
	if c.asks == nil {
		c.asks, c.seen = map[string]context.CancelCauseFunc{}, map[string]time.Time{}
	}
	c.asks[runnerID] = cancel
	return ctx, cancel
}

func (c *chiefRunners) saw(runnerID string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen != nil {
		c.seen[runnerID] = now
	}
}

// there says whether a runner has asked for work lately.
func (c *chiefRunners) there(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, at := range c.seen {
		if now.Sub(at) < store.ChiefPatience {
			return true
		}
	}
	return false
}

// next returns a channel that closes with the next question. Take it before looking for one.
func (c *chiefRunners) next() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.news == nil {
		c.news = make(chan struct{})
	}
	return c.news
}

func (c *chiefRunners) wake() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.news != nil {
		close(c.news)
		c.news = nil
	}
}

const noChief = "this Hub has no chief: its settings name no model for it"

// guardChief lets only a paired browser in. The answers have text of every project.
func (h *Hub) guardChief(next func(http.ResponseWriter, *http.Request, store.Token)) http.HandlerFunc {
	return h.guardBrowser(func(w http.ResponseWriter, r *http.Request, token store.Token) {
		if h.Chief == "" {
			http.Error(w, noChief, http.StatusNotFound)
			return
		}
		next(w, r, token)
	})
}

// guardChiefRunner lets only a runner in that the owner has registered for the chief.
func (h *Hub) guardChiefRunner(next func(http.ResponseWriter, *http.Request, store.Token)) http.HandlerFunc {
	return h.guard(auth.Runner, func(w http.ResponseWriter, r *http.Request, token store.Token) {
		may, err := h.Store.MayRunChief(r.Context(), token.ID)
		switch {
		case err != nil:
			h.failed(w, token, "chief", err)
		case !may:
			http.Error(w, "this runner may not run the chief: it was registered without -chief", http.StatusForbidden)
		case h.Chief == "":
			http.Error(w, noChief, http.StatusNotFound)
		default:
			next(w, r, token)
		}
	})
}

// serveChief answers with the conversation.
func (h *Hub) serveChief(w http.ResponseWriter, r *http.Request, token store.Token) {
	turns, err := h.Store.ChiefTurns(r.Context(), chiefShown)
	if err != nil {
		h.failed(w, token, "chief", err)
		return
	}
	orders, err := h.Store.ChiefOrders(r.Context(), chiefShown)
	if err != nil {
		h.failed(w, token, "chief", err)
		return
	}
	now := h.Clock.Now()
	out := api.Chief{At: now.UTC(), App: h.app.Version(), Turns: []api.ChiefTurn{}, Runner: h.chief.there(now)}
	var named []string
	for _, t := range turns {
		turn := chiefTurnOf(t)
		named = append(named, chief.Deliveries(turn.Text)...)
		for _, o := range orders {
			if o.TurnID == t.ID {
				turn.Order = chiefOrderOf(o)
				named = append(named, o.Deliveries...)
			}
		}
		if turn.Offers, err = h.offersOf(r.Context(), t); err != nil {
			h.failed(w, token, "chief", err)
			return
		}
		for _, o := range turn.Offers {
			if o.Delivery != nil {
				named = append(named, string(*o.Delivery))
			}
		}
		out.Turns = append(out.Turns, turn)
		out.Runner = out.Runner || t.State == api.ChiefTurnStateRunning
	}
	// As they are now, and not as they were when the chief spoke of them.
	if out.Deliveries, out.Proposals, err = h.Store.Named(r.Context(), named); err != nil {
		h.failed(w, token, "chief", err)
		return
	}
	out.Proposals = append([]api.ProjectProposal{}, out.Proposals...)
	for i := range out.Turns {
		settle(out.Turns[i].Offers, turns[i].Refs.Offers(), out.Deliveries)
	}
	h.writeJSON(w, http.StatusOK, token, out)
}

// offersOf returns what a turn has prepared, once its answer is there. settle says which of it can still be done.
func (h *Hub) offersOf(ctx context.Context, t store.ChiefTurn) (all []api.ChiefOffer, err error) {
	if t.State != api.ChiefTurnStateDone {
		return nil, nil
	}
	for _, o := range t.Refs.Offers() {
		out := api.ChiefOffer{Kind: api.ChiefOfferKind(o.Kind)}
		if o.Note != "" {
			out.Note = &o.Note
		}
		if out.Kind == api.ChiefOfferKindStart {
			out.Project, out.Number = new(project.Name(o.Project)), &o.Number
			if o.Repo != "" { // what was prepared before the Hub kept it has none
				out.Repo = &o.Repo
			}
			if o.Delivery, err = h.Store.DeliveryOfIssue(ctx, o.Project, o.Repo, o.Number, t.At); err != nil {
				return nil, err
			}
			out.Open = o.Delivery == ""
		}
		if out.Kind == api.ChiefOfferKindIssue {
			if o.Delivery, err = h.offeredIssue(ctx, o, &out); err != nil {
				return nil, err
			}
		}
		if o.Delivery != "" {
			out.Delivery = new(events.Ulid(o.Delivery))
		}
		all = append(all, out)
	}
	return all, nil
}

// offeredIssue says what has become of a new issue that the chief has prepared, and returns its delivery.
func (h *Hub) offeredIssue(ctx context.Context, o store.ChiefOffer, out *api.ChiefOffer) (id string, err error) {
	out.ID, out.Project, out.Repo, out.Title, out.Text = new(events.Ulid(o.ID)), new(project.Name(o.Project)), &o.Repo, &o.Title, &o.Text
	asked, err := h.Store.NewIssues(ctx, o.ID, "")
	if err != nil {
		return "", err
	}
	out.Open = true
	for _, a := range asked {
		switch {
		case a.Number != 0:
			out.Number, out.Unsure, out.Open = &a.Number, nil, false
			return h.Store.DeliveryOfIssue(ctx, a.Project, a.Repo, a.Number, a.At)
		case !a.Unknown():
		case h.Clock.Now().Sub(a.At) < delivery.NewIssueTime:
			out.Open = false // until then the Hub still looks for it
		default:
			out.Unsure = new(true)
		}
	}
	return "", nil
}

// settle says of each cancel and retry whether it can still be done. A retry that was prepared before the
// delivery went on is not for where it has stopped since.
func settle(offers []api.ChiefOffer, prepared []store.ChiefOffer, now []api.DeliverySummary) {
	for i := range offers {
		for _, d := range now {
			if o := &offers[i]; (o.Kind == api.ChiefOfferKindCancel || o.Kind == api.ChiefOfferKindRetry) && o.Delivery != nil && *o.Delivery == d.ID {
				o.Open = o.Kind == api.ChiefOfferKindCancel && d.Status.WaitsFor != events.DeliveryStateWaitsForNothing ||
					o.Kind == api.ChiefOfferKindRetry && d.Status.WaitsFor == events.DeliveryStateWaitsForOwner && d.UpdatedAt.Equal(prepared[i].Since)
			}
		}
	}
}

func chiefOrderOf(o store.ChiefOrder) *api.ChiefOrder {
	out := api.ChiefOrder{Turn: events.Ulid(o.TurnID), At: o.At, Undo: o.Undo, Deliveries: []events.Ulid{}}
	for _, id := range o.Deliveries {
		out.Deliveries = append(out.Deliveries, events.Ulid(id))
	}
	if !o.Undone.IsZero() {
		out.UndoneAt = &o.Undone
	}
	return &out
}

func chiefTurnOf(t store.ChiefTurn) api.ChiefTurn {
	out := api.ChiefTurn{ID: events.Ulid(t.ID), At: t.At, Question: t.Question, Fresh: t.Fresh, State: t.State, Text: written(t)}
	if t.Reason != "" {
		out.Reason = &t.Reason
	}
	if t.Model != "" {
		out.Model = &t.Model
	}
	if !t.Retry.IsZero() {
		out.RetryAt = &t.Retry
	}
	after := func(at time.Time) *int { return new(int(max(0, at.Sub(t.At).Milliseconds()))) }
	if !t.First.IsZero() {
		out.FirstMs = after(t.First)
	}
	if !t.Ended.IsZero() {
		out.TookMs = after(t.Ended)
	}
	if sum := t.Input + t.Output + t.CacheRead + t.CacheWrite; sum > 0 {
		out.Tokens = &api.TaskTokens{Input: t.Input, Output: t.Output, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite, Total: sum}
	}
	return out
}

// written is the answer with the references that its run was given, and no other.
func written(t store.ChiefTurn) string {
	return chief.Refs{All: t.Refs.Read(), NeedsYou: t.Refs.NeedsYou}.Write(t.Answer, t.State == api.ChiefTurnStateDone)
}

// serveAskChief takes a question. The same request again finds its turn.
func (h *Hub) serveAskChief(w http.ResponseWriter, r *http.Request, token store.Token) {
	var ask api.AskChief
	if !readBody(w, r, wire.API, 64<<10, &ask) {
		return
	}
	t, err := h.Store.AskChief(r.Context(), string(ask.ChangeID), token.Name, ask.Question, ask.Fresh)
	switch {
	case errors.Is(err, store.ErrChiefBusy), errors.Is(err, store.ErrChiefTime), errors.Is(err, store.ErrChiefOther):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		h.failed(w, token, "chief", err)
		return
	}
	h.chief.wake()
	h.Logger.Info("question for the chief", "browser", token.Name, "turn", t.ID, "state", t.State)
	h.writeJSON(w, http.StatusOK, token, chiefTurnOf(t))
}

// serveStopChief ends a turn. One that has ended stays as it is.
func (h *Hub) serveStopChief(w http.ResponseWriter, r *http.Request, token store.Token) {
	t, stopped, err := h.Store.StopChief(r.Context(), r.PathValue("turn"))
	switch {
	case errors.Is(err, store.ErrNoTurn):
		http.Error(w, err.Error(), http.StatusConflict) // it was there, so a page need not ask again
		return
	case err != nil:
		h.failed(w, token, "chief", err)
		return
	}
	if stopped {
		h.Logger.Info("the chief was stopped", "browser", token.Name, "turn", t.ID)
	}
	h.writeJSON(w, http.StatusOK, token, chiefTurnOf(t))
}

// serveOldOrder puts the order back that a turn has changed. The same request again, or one of another page,
// finds it back. The body is a CancelDelivery, which has the id of the change.
func (h *Hub) serveOldOrder(w http.ResponseWriter, r *http.Request, token store.Token) {
	if id, ok := changeIn(w, r); !ok {
		return
	} else if id == nil {
		http.Error(w, "a change from a browser needs a changeId", http.StatusBadRequest)
		return
	}
	turn := r.PathValue("turn")
	o, undone, err := h.Store.UndoChiefOrder(r.Context(), turn, token.Name)
	switch {
	case errors.Is(err, store.ErrNoOrder), errors.Is(err, store.ErrOrderStays):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		h.failed(w, token, "chief", err)
		return
	}
	if undone {
		h.Logger.Info("the order from before the chief is back", "browser", token.Name, "turn", turn)
		h.Wake()
	}
	h.writeJSON(w, http.StatusOK, token, chiefOrderOf(o))
}

// serveChiefNext answers with the next question as soon as there is one, or with 204 after a while.
func (h *Hub) serveChiefNext(w http.ResponseWriter, r *http.Request, token store.Token) {
	// The server sees that a runner has gone only after the body was read. One that is gone must
	// not get a question.
	var asks runner.ChiefNext
	if !readBody(w, r, wire.Runner, 1<<10, &asks) {
		return
	}
	ctx, end := h.chief.ask(r.Context(), token.ID)
	defer end(nil)
	until := h.Clock.Now().Add(chiefPoll)
	for {
		// The time is from before the look: one that passes during it leads to another look, not to an end.
		news, now, wake := h.chief.next(), h.Clock.Now(), until
		h.chief.saw(token.ID, now)
		turns, err := h.Store.ChiefTurns(ctx, chiefShown)
		if err != nil && ctx.Err() == nil {
			h.failed(w, token, "chief", err)
			return
		}
		if len(turns) > 0 && turns[0].Open() {
			// One that this runner has is one that it does not know of: it asks only when it is idle.
			if turns[0].State == api.ChiefTurnStateWaiting || turns[0].RunnerID == token.ID {
				given, ok, err := h.giveChief(ctx, token, turns, asks.Tools)
				if errors.Is(err, store.ErrNoToken) { // it was revoked while this request was open
					http.Error(w, auth.ErrUnauthenticated.Error(), http.StatusUnauthorized)
					return
				}
				if err != nil && ctx.Err() == nil {
					h.failed(w, token, "chief", err)
					return
				}
				if ok {
					h.writeJSON(w, http.StatusOK, token, given)
					return
				}
				if ctx.Err() == nil {
					continue // another runner was faster, or the owner has stopped it
				}
			}
			if turns[0].Until.Before(wake) {
				wake = turns[0].Until // the runner that has it may be lost then
			}
		}
		if !now.Before(until) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		select {
		case <-news:
		case <-h.Clock.At(wake):
		case <-ctx.Done():
			status := http.StatusServiceUnavailable // the Hub ends, so the runner asks again soon
			if errors.Is(context.Cause(ctx), errNewerAsk) {
				status = http.StatusConflict
			}
			http.Error(w, context.Cause(ctx).Error(), status)
			return
		}
	}
}

// giveChief makes a run of the newest turn. The records are those of this moment.
func (h *Hub) giveChief(ctx context.Context, token store.Token, turns []store.ChiefTurn, tools bool) (out runner.ChiefTurn, ok bool, err error) {
	home, err := h.home(ctx)
	if err != nil {
		return out, false, err
	}
	before, err := h.saidBefore(ctx, turns)
	if err != nil {
		return out, false, err
	}
	prompt, refs, err := chief.Prompt(home, before, turns[0].Question)
	if err != nil {
		return out, false, err
	}
	t, ok, err := h.Store.TakeChief(ctx, turns[0].ID, token.ID, h.Chief, store.ChiefRefs{All: refs.All, NeedsYou: refs.NeedsYou})
	if err != nil || !ok {
		return out, false, err
	}
	h.Logger.Info("a runner has the question", "runner", token.Name, "turn", t.ID, "run", t.RunID, "model", t.Model)
	out = runner.ChiefTurn{Run: events.Ulid(t.RunID), Model: t.Model, System: chief.Rules(tools), Prompt: prompt}
	if tools {
		out.Tools = chief.Tools()
	}
	return out, true, nil
}

// draftsOf returns the new issues that a turn has prepared.
func (h *Hub) draftsOf(ctx context.Context, t store.ChiefTurn) (all []chief.NewIssue, err error) {
	for _, o := range t.Refs.Offers() {
		if o.Kind != string(api.ChiefOfferKindIssue) {
			continue
		}
		asked, err := h.Store.NewIssues(ctx, o.ID, "")
		if err != nil {
			return nil, err
		}
		state := chief.DraftWaits
		for _, a := range asked {
			if a.Number != 0 {
				state = chief.DraftOpened
				break
			}
			if a.Unknown() {
				state = chief.DraftAsked
			} else if state == chief.DraftWaits {
				state = chief.DraftRefused
			}
		}
		all = append(all, chief.NewIssue{Project: o.Project, Title: o.Title, Text: o.Text, State: state})
	}
	return all, nil
}

// saidBefore is the conversation before the first one of these turns, which are the newest first. It
// has only questions with a whole answer, and names in place of the references.
func (h *Hub) saidBefore(ctx context.Context, turns []store.ChiefTurn) (all []chief.Message, err error) {
	var named []string
	for i := 1; i < len(turns) && !turns[i-1].Fresh; i++ {
		if t := turns[i]; t.State == api.ChiefTurnStateDone {
			drafts, err := h.draftsOf(ctx, t)
			if err != nil {
				return nil, err
			}
			answer := written(t)
			named = append(named, chief.Deliveries(answer)...)
			all = append([]chief.Message{{By: "owner", At: t.At, Text: t.Question}, {By: "chief", At: t.Ended, Text: answer, NewIssues: drafts}}, all...)
		}
	}
	deliveries, changes, err := h.Store.Named(ctx, named)
	for i := range all {
		if all[i].By == "chief" {
			all[i].Text = chief.Names(all[i].Text, deliveries, changes)
		}
	}
	return all, err
}

// serveChiefProgress takes what a run has written so far, and says whether it goes on.
func (h *Hub) serveChiefProgress(w http.ResponseWriter, r *http.Request, token store.Token) {
	var p runner.ChiefProgress
	if !readBody(w, r, wire.Runner, chiefBody, &p) {
		return
	}
	goOn, err := h.Store.SayChief(r.Context(), token.ID, r.PathValue("run"), p.Text, p.Read)
	if err != nil {
		h.failed(w, token, "chief", err)
		return
	}
	h.chief.saw(token.ID, h.Clock.Now())
	h.writeJSON(w, http.StatusOK, token, runner.ChiefGoOn{GoOn: goOn})
}

// serveChiefTool calls a tool for a run. Its answer is stored nowhere, only which records it had.
func (h *Hub) serveChiefTool(w http.ResponseWriter, r *http.Request, token store.Token) {
	var call runner.ChiefToolCall
	if !readBody(w, r, wire.Runner, chiefBody, &call) {
		return
	}
	run := r.PathValue("run")
	try, goOn, err := h.Store.ChiefCall(r.Context(), token.ID, run, call.ID, chief.MaxCalls)
	if err != nil {
		h.failed(w, token, "chief", err)
		return
	}
	var out runner.ChiefToolResult
	if goOn && try == 0 {
		out = runner.ChiefToolResult{Text: "You have used all your calls. Answer now, with what you have.", Failed: true}
	} else if goOn {
		result, err := chief.Call(r.Context(), records{h, token, run}, call.Name, call.Args)
		if err != nil {
			out = runner.ChiefToolResult{Text: chief.Explain(err), Failed: true}
			// Not the name, which can be any word of the model.
			h.Logger.Warn("a tool of the chief has no result", "run", run, "error", err)
		} else {
			out.Text = result.Text
			// The run can have ended meanwhile, its runner was revoked, or it has sent the call again.
			if goOn, err = h.Store.GiveChief(r.Context(), token.ID, run, call.ID, try, result.Refs, prepared(result.Offer)); err != nil {
				h.failed(w, token, "chief", err)
				return
			}
		}
	}
	if !goOn {
		http.Error(w, "this run is over", http.StatusConflict)
		return
	}
	h.writeJSON(w, http.StatusOK, token, out)
}

func prepared(o *chief.Offer) *store.ChiefOffer {
	if o == nil {
		return nil
	}
	out := store.ChiefOffer{Kind: string(o.Kind), Project: o.Project, Number: o.Number, Delivery: o.Delivery, Note: o.Note, Since: o.Since, Repo: o.Repo, Title: o.Title, Text: o.Text}
	if o.Kind == api.ChiefOfferKindIssue {
		out.ID = ulid.Make().String()
	}
	return &out
}

// records is all that the tools of the chief get of the Hub. They are of one run of a runner.
type records struct {
	h      *Hub
	runner store.Token
	run    string
}

// errRunOver is for a call whose run has ended while it was on its way.
var errRunOver = errors.New("this run is over")

func (r records) Order(ctx context.Context, deliveries []string) (changed bool, err error) {
	changed, goOn, err := r.h.Store.OrderChief(ctx, r.runner.ID, r.run, deliveries)
	switch {
	case errors.Is(err, store.ErrOrderedBefore), errors.Is(err, store.ErrNotMoving):
		return false, chief.Problem(err.Error())
	case err == nil && !goOn:
		return false, errRunOver
	case err == nil && changed:
		r.h.Logger.Info("the chief has changed the order", "runner", r.runner.Name, "run", r.run, "first", deliveries)
		r.h.Wake()
	}
	return changed, err
}

func (r records) Home(ctx context.Context) (api.Home, error) { return r.h.home(ctx) }

func (r records) Deliveries(ctx context.Context) ([]api.DeliverySummary, error) {
	return r.h.Store.DeliverySummaries(ctx, endedShown)
}

func (r records) Delivery(ctx context.Context, id string) (api.Delivery, error) {
	d, err := r.h.delivery(ctx, id)
	if errors.Is(err, store.ErrNoDelivery) {
		err = chief.Problem(err.Error())
	}
	return d, err
}

const noIssues = chief.Problem("this Hub reads no issues: it was started without -deliveries")

func (r records) Issues(ctx context.Context) (api.IssueList, error) {
	if r.h.Issues == nil {
		return api.IssueList{}, noIssues
	}
	return r.h.issues(ctx)
}

func (r records) Issue(ctx context.Context, project string, number int) (api.Issue, error) {
	if r.h.Issues == nil {
		return api.Issue{}, noIssues
	}
	i, err := r.h.issue(ctx, project, number)
	if errors.Is(err, delivery.ErrNoIssue) || errors.Is(err, store.ErrNoProject) {
		err = chief.Problem(err.Error())
	}
	return i, err
}

func (r records) Projects(ctx context.Context) (all []api.ProjectVersion, unreadable []string, err error) {
	all, err = r.h.Store.Projects(ctx)
	if some, ok := errors.AsType[store.UnreadableProjects](err); ok {
		for _, one := range some.Unwrap() {
			unreadable = append(unreadable, one.Error())
		}
		err = nil
	}
	return all, unreadable, err
}

// serveChiefDone ends a turn with the result of its run.
func (h *Hub) serveChiefDone(w http.ResponseWriter, r *http.Request, token store.Token) {
	var done runner.ChiefDone
	if !readBody(w, r, wire.Runner, chiefBody, &done) {
		return
	}
	end := store.ChiefEnd{Text: done.Text, Usage: done.Usage, Read: done.Read}
	switch {
	case done.Status == runner.ChiefDoneStatusFailed:
		end.Reason = "The program failed."
		if done.Reason != nil && *done.Reason != "" {
			end.Reason = *done.Reason
		}
		if done.LimitedForMs != nil {
			end.Limited = time.Duration(min(*done.LimitedForMs, int(24*time.Hour/time.Millisecond))) * time.Millisecond
		}
	case strings.TrimSpace(done.Text) == "":
		end.Text = ""
		end.Reason = "The model gave no answer."
	}
	t, ok, err := h.Store.EndChief(r.Context(), token.ID, r.PathValue("run"), end)
	switch {
	case err != nil:
		h.failed(w, token, "chief", err)
		return
	case !ok:
		http.Error(w, "this run is over", http.StatusConflict)
		return
	}
	// Never the text: a log is kept and read in other ways than the conversation.
	h.Logger.Info("the chief has answered", "runner", token.Name, "turn", t.ID, "state", t.State, "limit", !t.Retry.IsZero(),
		"took", t.Ended.Sub(t.At), "calls", t.Calls, "input", t.Input+t.CacheRead+t.CacheWrite, "output", t.Output)
	w.WriteHeader(http.StatusNoContent)
}

// ForgetChief deletes each turn after so many days, until ctx ends. It counts them as Prune does, so no
// wrong time of day deletes what is recent. It does so also without a chief: the owner may have
// turned it off.
func (h *Hub) ForgetChief(ctx context.Context) {
	due, err := h.Store.NextChiefDay(ctx)
	if err != nil && ctx.Err() == nil {
		h.Logger.Error("old turns of the chief are not deleted today", "error", err)
	}
	h.eachDay(ctx, due, err != nil, func() {
		switch n, err := h.Store.ChiefDay(ctx); {
		case err != nil && ctx.Err() == nil:
			h.Logger.Error("old turns of the chief are not deleted today", "error", err)
		case n > 0:
			h.Logger.Info("old turns of the chief are deleted", "turns", n)
		}
	})
}
