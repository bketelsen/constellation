package hub

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// recentShown is how many of the deliveries that have ended the home page has.
const recentShown = 10

// serveHome answers all that the home page of the web app shows.
func (h *Hub) serveHome(w http.ResponseWriter, r *http.Request, token store.Token) {
	home, err := h.home(r.Context())
	if err != nil {
		h.failed(w, token, "home", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, home)
}

func (h *Hub) home(ctx context.Context) (api.Home, error) {
	var pulls []delivery.RepoPulls
	if h.Pulls != nil {
		pulls = h.Pulls.Latest() // before the deliveries: what has changed since is in them
	}
	home, err := h.Store.Home(ctx, recentShown)
	if err != nil {
		return api.Home{}, err
	}
	// Which runners are connected is not in the database.
	h.mu.Lock()
	runners := 0
	for _, c := range h.conns {
		if c != nil {
			runners++
		}
	}
	h.mu.Unlock()
	var chat *bool
	if h.Chat != "" {
		chat = new(true)
	}
	out := api.Home{Chat: chat, At: home.At, App: h.app.Version(), Deliveries: home.Deliveries, OtherPulls: otherPulls(pulls, home.Deliveries),
		Proposals: home.Proposals, Refinements: home.Refinements, Taps: tapsOf(home.Taps), MovesDeliveries: h.Deliveries != nil, Runners: runners, Drain: drainOf(home.Drain, home.Draining, home.Running), Chief: h.Chief != ""}
	if home.Ideas > 0 {
		out.Ideas = &home.Ideas
	}
	// Without a chief nothing can put the order back.
	if home.ChiefOrder != nil && h.Chief != "" {
		out.ChiefOrder = chiefOrderOf(*home.ChiefOrder)
	}
	return out, nil
}

// otherPulls returns the pull requests without those of deliveries. One that has an ended delivery
// counts as another one, such as after a cancel, because no card shows it for long. But when
// the delivery has changed since GitHub was asked, its card knows better.
func otherPulls(all []delivery.RepoPulls, deliveries []api.DeliverySummary) []api.RepoPulls {
	if all == nil {
		return nil
	}
	out := []api.RepoPulls{}
	for _, r := range all {
		repo := api.RepoPulls{Pulls: []api.PullLine{}, More: r.More}
		if r.Repo != "" {
			repo.Repo = &r.Repo
		}
		if r.Project != "" {
			repo.Project = new(project.Name(r.Project))
		}
		if !r.At.IsZero() {
			repo.At = &r.At
		}
		if r.Err != nil {
			repo.Error = new(r.Err.Error())
		}
		for _, p := range r.Pulls {
			if slices.ContainsFunc(deliveries, func(d api.DeliverySummary) bool {
				// It is at GitHub before the delivery has its number, and only the branch tells then.
				its := d.Status.Pull != nil && int(*d.Status.Pull) == p.Number || p.Branch == delivery.BranchOf(int(d.Issue), string(d.ID))
				return its && strings.EqualFold(d.Repo, r.Repo) && (d.Status.WaitsFor != events.DeliveryStateWaitsForNothing || !d.UpdatedAt.Before(r.At))
			}) {
				continue
			}
			line := api.PullLine{Number: p.Number, Title: p.Title, By: p.By, CreatedAt: p.CreatedAt, Draft: p.Draft, Review: api.PullLineReview(p.Review)}
			if p.Checks != "" {
				line.Checks = new(api.PullLineChecks(p.Checks))
			}
			repo.Pulls = append(repo.Pulls, line)
		}
		out = append(out, repo)
	}
	return out
}

// servePage serves the files of the web app. They are the same for everybody, so they need no
// session, but only the addresses of the app have them.
func (h *Hub) servePage(w http.ResponseWriter, r *http.Request) {
	if _, _, err := h.way(r); err != nil {
		h.refuse(w, r, err)
		return
	}
	h.app.ServeHTTP(w, r)
}
