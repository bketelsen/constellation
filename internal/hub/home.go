package hub

import (
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

// recentShown is how many of the deliveries that have ended the home page has.
const recentShown = 10

// serveHome answers all that the home page of the web app shows.
func (h *Hub) serveHome(w http.ResponseWriter, r *http.Request, token store.Token) {
	home, err := h.Store.Home(r.Context(), recentShown)
	if err != nil {
		h.failed(w, token, "home", err)
		return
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
	h.writeJSON(w, http.StatusOK, token, api.Home{At: home.At, App: h.app.Version(), Deliveries: home.Deliveries,
		MovesDeliveries: h.Deliveries != nil, Runners: runners, Drain: drainOf(home.Drain, home.Draining, home.Running)})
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
