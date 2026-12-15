package hub

import (
	"errors"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// guard lets a request through only with a good token of the kind.
func (h *Hub) guard(kind string, next func(http.ResponseWriter, *http.Request, store.Token)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, err := auth.Check(r.Context(), h.Store, r, kind)
		switch {
		case err == nil:
			next(w, r, token)
			return
		case errors.Is(err, auth.ErrUnauthenticated):
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, err.Error(), http.StatusUnauthorized)
		case errors.Is(err, auth.ErrWrongKind):
			http.Error(w, err.Error(), http.StatusForbidden)
		default:
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		h.Logger.Warn("request refused", "path", r.URL.Path, "remote", r.RemoteAddr, "error", err)
	}
}
