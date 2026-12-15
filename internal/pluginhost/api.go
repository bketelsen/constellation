package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/plugin"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

// tasksRead lets a plugin see where a task stands.
const tasksRead plugin.HubPermission = "tasks.read"

// apis are the Hub APIs that a plugin may call, each with the permission that it
// needs. No API may return a credential: a plugin's permissions are for the
// Hub's state, and who holds a sign-in is another question (ADR-0017).
var apis = map[string]struct {
	permission plugin.HubPermission
	call       func(ctx context.Context, db *store.Store, params json.RawMessage) (any, error)
}{
	"tasks.get": {tasksRead, tasksGet},
}

func offered(permission plugin.HubPermission) bool {
	for _, api := range apis {
		if api.permission == permission {
			return true
		}
	}
	return false
}

// callError is an answer that the plugin may read.
type callError struct {
	code    plugin.ErrorCode
	message string
}

func (e callError) Error() string { return e.message }

// hubCall answers a plugin's hub.call with what its approved manifest allows.
func (h *Host) hubCall(ctx context.Context, granted plugin.Permissions, p plugin.HubCallParams) (any, error) {
	api, ok := apis[p.Api]
	if !ok {
		return nil, callError{codePermissionDenied, fmt.Sprintf("no permission gives %s", p.Api)}
	}
	if !slices.Contains(granted.Hub, api.permission) {
		return nil, callError{codePermissionDenied, fmt.Sprintf("%s needs the permission %s, which the approved manifest does not have", p.Api, api.permission)}
	}
	params := p.Params
	if params == nil {
		params = plugin.HubCallParamsParams{}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return api.call(ctx, h.cfg.Store, raw)
}

func tasksGet(ctx context.Context, db *store.Store, raw json.RawMessage) (any, error) {
	var params plugin.TasksGetParams
	if err := wire.Plugin.Decode(raw, &params); err != nil {
		return nil, callError{codeInvalidParams, err.Error()}
	}
	task, err := db.Task(ctx, string(params.TaskID))
	if errors.Is(err, store.ErrNoTask) {
		return nil, callError{codeInvalidParams, "no task " + string(params.TaskID)}
	}
	if err != nil {
		return nil, err
	}
	return plugin.TasksGetResult{
		ID: events.Ulid(task.ID), State: task.State, Reason: task.Reason,
		Project: project.Name(task.Spec.Project.Project), Owner: project.Name(task.Spec.Project.Owner),
	}, nil
}
