package hub

import (
	"context"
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

// serveTasks returns the tasks that have not ended, oldest first. It reads the summaries
// only: the specs of the tasks, which can be large, are not loaded.
func (h *Hub) serveTasks(w http.ResponseWriter, r *http.Request, token store.Token) {
	list, err := h.Store.TaskSummaries(r.Context())
	if err != nil {
		h.Logger.Error("tasks", "client", token.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h.writeJSON(w, http.StatusOK, token, api.TaskList{Tasks: list})
}

// serveCancelTask cancels a task that is queued or running, and answers with where it is
// after that. A step of a delivery is refused, because the delivery would start it again.
// Any client token can do it.
func (h *Hub) serveCancelTask(w http.ResponseWriter, r *http.Request, token store.Token) {
	id := r.PathValue("task")
	task, step, err := h.Store.TaskSummary(r.Context(), id)
	if err == nil && step && task.State != events.TaskStateDone && task.State != events.TaskStateFailed && task.State != events.TaskStateCancelled {
		http.Error(w, "this task is a step of a delivery, and the delivery would start it again: use hub delivery cancel", http.StatusConflict)
		return
	}
	if err == nil {
		err = h.CancelTask(r.Context(), id)
	}
	switch {
	case errors.Is(err, store.ErrNoTask):
		http.Error(w, "the Hub does not have this task", http.StatusNotFound)
		return
	case errors.Is(err, store.ErrFinished):
		http.Error(w, "the task has already ended", http.StatusConflict)
		return
	case err != nil:
		h.Logger.Error("cancel of a task", "client", token.Name, "task", id, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h.Logger.Info("task cancelled", "client", token.Name, "task", id)
	// It is done, so the end of the request must not make an error of it.
	after, _, err := h.Store.TaskSummary(context.WithoutCancel(r.Context()), id)
	if err != nil {
		h.Logger.Error("task", "client", token.Name, "task", id, "error", err)
		http.Error(w, "this is done, but the Hub cannot read where the task is now", http.StatusInternalServerError)
		return
	}
	h.writeJSON(w, http.StatusOK, token, after)
}
