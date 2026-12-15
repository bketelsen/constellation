package hub

import (
	"encoding/json"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/store"
)

// serveSnapshot returns the open tasks and the event-log cursor at one
// consistent read. A client continues with the event stream from that cursor.
func (h *Hub) serveSnapshot(w http.ResponseWriter, r *http.Request, token store.Token) {
	snap, err := h.Store.Snapshot(r.Context())
	if err != nil {
		h.Logger.Error("snapshot", "client", token.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h.writeJSON(w, http.StatusOK, token, snap)
}

func (h *Hub) writeJSON(w http.ResponseWriter, status int, token store.Token, answer any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		h.Logger.Warn("answer not written", "client", token.Name, "error", err)
	}
}
