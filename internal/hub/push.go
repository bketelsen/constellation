package hub

import (
	"encoding/base64"
	"errors"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/push"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

// servePush tells a browser how to turn its notifications on, and whether they are.
func (h *Hub) servePush(w http.ResponseWriter, r *http.Request, token store.Token) {
	if h.Push == nil {
		http.Error(w, "this Hub sends no notifications: it was started without -deliveries", http.StatusNotFound)
		return
	}
	endpoints, err := h.Store.PushEndpoints(r.Context(), token.ID)
	if err != nil {
		h.failed(w, token, "push", err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, api.PushState{Key: h.Push.Key(), Endpoints: append([]string{}, endpoints...)})
}

// serveSubscribe turns the notifications of a browser on.
func (h *Hub) serveSubscribe(w http.ResponseWriter, r *http.Request, token store.Token) {
	if h.Push == nil {
		http.Error(w, "this Hub sends no notifications: it was started without -deliveries", http.StatusNotFound)
		return
	}
	var body api.PushSubscription
	if !readBody(w, r, wire.API, 4<<10, &body) {
		return
	}
	key, keyErr := base64.RawURLEncoding.DecodeString(body.PublicKey)
	auth, authErr := base64.RawURLEncoding.DecodeString(body.Auth)
	err := errors.Join(keyErr, authErr)
	if err != nil {
		err = push.ErrKeys
	} else {
		err = h.Push.Subscribe(r.Context(), store.PushSubscription{BrowserID: token.ID, Name: token.Name, Endpoint: body.Endpoint, PublicKey: key, Auth: auth})
	}
	switch {
	case err == nil:
		h.Logger.Info("notifications are on", "browser", token.Name)
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, push.ErrService), errors.Is(err, push.ErrKeys):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, push.ErrNotStored):
		h.failed(w, token, "push", err)
	default:
		h.Logger.Warn("notifications cannot be turned on", "browser", token.Name, "error", err)
		http.Error(w, "notifications are not on: "+err.Error(), http.StatusBadGateway)
	}
}

// serveUnsubscribe turns the notifications of a browser off.
func (h *Hub) serveUnsubscribe(w http.ResponseWriter, r *http.Request, token store.Token) {
	var body api.EndPush
	if !readBody(w, r, wire.API, 4<<10, &body) {
		return
	}
	if err := h.Store.Unsubscribe(r.Context(), token.ID, body.Endpoint); err != nil {
		h.failed(w, token, "push", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
