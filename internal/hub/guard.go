package hub

import (
	"errors"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// guard lets a request through only with a good token of the kind, or of one that may come here also.
func (h *Hub) guard(kind string, next func(http.ResponseWriter, *http.Request, store.Token), also ...string) http.HandlerFunc {
	kinds := append([]string{kind}, also...)
	return func(w http.ResponseWriter, r *http.Request) {
		token, err := auth.Check(r.Context(), h.Store, r, kinds...)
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
