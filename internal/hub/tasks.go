package hub

import (
	"errors"
	"io"
	"net/http"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// serveNewTask queues a task. The body is a TaskSpec of schema/runner.schema.json,
// and the answer has the new task's id. Any client token can start a task for
// any owner and project.
func (h *Hub) serveNewTask(w http.ResponseWriter, r *http.Request, token store.Token) {
	// A task must also fit into the message that offers it to a runner.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, runnerproto.MaxMessageBytes))
	if err != nil {
		status := http.StatusBadRequest
		if errors.As(err, new(*http.MaxBytesError)) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, "read the task: "+err.Error(), status)
		return
	}
	var spec runner.TaskSpec
	if err := wire.Runner.Decode(raw, &spec); err != nil {
		http.Error(w, "the body is not a TaskSpec: "+err.Error(), http.StatusBadRequest)
		return
	}
	task, err := h.CreateTask(r.Context(), spec, store.UserStarted)
	if errors.Is(err, store.ErrSpecTooLarge) {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		h.Logger.Error("new task", "client", token.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h.Logger.Info("task created", "client", token.Name, "task", task.ID)
	h.writeJSON(w, http.StatusCreated, token, map[string]string{"id": task.ID})
}
