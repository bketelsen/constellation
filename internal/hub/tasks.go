package hub

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

// serveNewTask queues a task. The body is a NewTask of schema/api.schema.json: it
// names the project, whose spec comes from the registry and never from the
// client. The answer has the new task's id. Any client token can start a task
// for any project.
func (h *Hub) serveNewTask(w http.ResponseWriter, r *http.Request, token store.Token) {
	var n api.NewTask
	// A task must also fit into the message that offers it to a runner.
	if !readBody(w, r, wire.API, runnerproto.MaxMessageBytes, &n) {
		return
	}
	task, err := h.CreateTask(r.Context(), n, store.UserStarted)
	switch {
	case errors.Is(err, store.ErrNoProject):
		http.Error(w, fmt.Sprintf("no project %s in the registry", n.Project), http.StatusNotFound)
	case errors.Is(err, store.ErrSpecTooLarge):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
	case err != nil:
		h.Logger.Error("new task", "client", token.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	default:
		h.Logger.Info("task created", "client", token.Name, "task", task.ID)
		h.writeJSON(w, http.StatusCreated, token, api.TaskCreated{ID: events.Ulid(task.ID)})
	}
}
