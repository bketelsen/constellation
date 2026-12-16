package hub

import (
	"context"
	"errors"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// guard lets a request through only with a good token of the kind.
func (h *Hub) guard(kind string, next func(http.ResponseWriter, *http.Request, store.Token)) http.HandlerFunc {
	return h.guarded(auth.Check, kind, "Bearer", "", next)
}

// guardPage is guard for a page in a browser, which asks for a client's token as a password.
// The page must change nothing, see auth.CheckPassword.
func (h *Hub) guardPage(next func(http.ResponseWriter, *http.Request, store.Token)) http.HandlerFunc {
	return h.guarded(auth.CheckPassword, auth.Client, `Basic realm="Constellation", charset="UTF-8"`,
		": sign in with any name and, as the password, a client token from hubd token client", next)
}

type check func(ctx context.Context, db *store.Store, r *http.Request, kind string) (store.Token, error)

// guarded answers a request without a good token with the challenge and the hint.
func (h *Hub) guarded(check check, kind, challenge, hint string, next func(http.ResponseWriter, *http.Request, store.Token)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, err := check(r.Context(), h.Store, r, kind)
		switch {
		case err == nil:
			next(w, r, token)
			return
		case errors.Is(err, auth.ErrUnauthenticated):
			w.Header().Set("WWW-Authenticate", challenge)
			http.Error(w, err.Error()+hint, http.StatusUnauthorized)
		case errors.Is(err, auth.ErrWrongKind):
			http.Error(w, err.Error(), http.StatusForbidden)
		default:
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		h.Logger.Warn("request refused", "path", r.URL.Path, "remote", r.RemoteAddr, "error", err)
	}
}
