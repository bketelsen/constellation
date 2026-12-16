package hub

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

// serveApplyProject saves a project's spec. The body is an ApplyProject of
// schema/api.schema.json and the answer a ProjectVersion: 201 for a new version,
// 200 when the current one already says the same. The answer is a ProjectProposal
// with 202 when the change weakens the project and so waits for the owner
// (ADR-0031). The author is the name of the client's token. Any client token can
// ask for a change of any project.
func (h *Hub) serveApplyProject(w http.ResponseWriter, r *http.Request, token store.Token) {
	var apply api.ApplyProject
	if !readBody(w, r, wire.API, 2*store.MaxProjectBytes, &apply) {
		return
	}
	if err := repourl.Check(apply.Spec.Repo); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	v, created, err := h.ApplyProject(r.Context(), apply.Spec, token.Name, apply.Reason)
	waits, waiting := errors.AsType[*store.WaitsError](err)
	switch {
	case waiting:
		h.Logger.Info("a change of a project waits for the owner", "client", token.Name, "project", waits.Proposal.Project, "proposal", waits.Proposal.ID)
		h.writeJSON(w, http.StatusAccepted, token, waits.Proposal)
	case errors.Is(err, store.ErrOtherOwner), errors.Is(err, store.ErrRepoInUse):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, store.ErrProjectTooLarge):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
	case err != nil:
		h.Logger.Error("apply project", "client", token.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	case !created:
		h.writeJSON(w, http.StatusOK, token, v)
	default:
		h.Logger.Info("project saved", "client", token.Name, "project", v.Spec.Project, "version", v.Version)
		h.writeJSON(w, http.StatusCreated, token, v)
	}
}

// serveProject returns the current version of a project, or the one that the
// parameter version names.
func (h *Hub) serveProject(w http.ResponseWriter, r *http.Request, token store.Token) {
	version := 0
	if q := r.URL.Query(); q.Has("version") {
		var err error
		if version, err = strconv.Atoi(q.Get("version")); err != nil || version < 1 {
			http.Error(w, "version is not a number from 1", http.StatusBadRequest)
			return
		}
	}
	v, err := h.Store.Project(r.Context(), r.PathValue("project"), version)
	switch {
	case errors.Is(err, store.ErrNoProject):
		http.Error(w, "the registry does not have this project or version", http.StatusNotFound)
	case err != nil:
		h.Logger.Error("project", "client", token.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	default:
		h.writeJSON(w, http.StatusOK, token, v)
	}
}

// readBody decodes a body of at most limit bytes, a type of the contract, into v. On false it has answered with the error, which
// for a body that breaks the schema says where.
func readBody(w http.ResponseWriter, r *http.Request, contract wire.Contract, limit int64, v any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		status := http.StatusBadRequest
		if errors.As(err, new(*http.MaxBytesError)) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, "read the body: "+err.Error(), status)
		return false
	}
	if err := contract.Decode(raw, v); err != nil {
		http.Error(w, "the body is invalid: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}
