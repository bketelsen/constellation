package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

// DeliverySummaries returns the deliveries that wait for the owner, then the other open ones,
// each oldest first, and then up to ended of those that have ended, the newest end first. All
// are from one moment.
func (s *Store) DeliverySummaries(ctx context.Context, ended int) ([]api.DeliverySummary, error) {
	return s.summaries(ctx, `WHERE d.waits_for <> 'nothing' OR d.id IN (
			SELECT o.id FROM deliveries o WHERE o.waits_for = 'nothing'
			ORDER BY (SELECT max(pos) FROM events WHERE stream = 'delivery/' || o.id) DESC LIMIT ?)
		ORDER BY CASE d.waits_for WHEN 'owner' THEN 0 WHEN 'nothing' THEN 2 ELSE 1 END, CASE d.waits_for WHEN 'nothing' THEN -e.pos ELSE d.ord END`, ended)
}

// DeliverySummary returns where one delivery is.
func (s *Store) DeliverySummary(ctx context.Context, id string) (api.DeliverySummary, error) {
	list, err := s.summaries(ctx, "WHERE d.id = ?", id)
	if err == nil && len(list) == 0 {
		err = ErrNoDelivery
	}
	if err != nil {
		return api.DeliverySummary{}, err
	}
	return list[0], nil
}

// summaries reads the state of a delivery from its newest event, which is stored with each
// change and never changes itself.
func (s *Store) summaries(ctx context.Context, where string, args ...any) ([]api.DeliverySummary, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT d.id, d.project_id, d.repo, d.issue, d.issue_title, d.created_at, e.ts, e.data,
			t.id, coalesce(t.state, ''), coalesce(t.reason, ''), CASE WHEN json_valid(t.spec) THEN coalesce(t.spec ->> '$.model', '') ELSE '' END
		FROM deliveries d
		JOIN events e ON e.pos = (SELECT max(pos) FROM events WHERE stream = 'delivery/' || d.id)
		LEFT JOIN tasks t ON t.id = d.task_id `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	out := []api.DeliverySummary{}
	for rows.Next() {
		var d api.DeliverySummary
		var id, projectID, updated, status, state, reason, model string
		var task sql.NullString
		var created int64
		if err := rows.Scan(&id, &projectID, &d.Repo, &d.Issue, &d.Title, &created, &updated, &status, &task, &state, &reason, &model); err != nil {
			return nil, err
		}
		d.ID, d.Project, d.CreatedAt = events.Ulid(id), project.Name(projectID), time.UnixMilli(created).UTC()
		if d.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
			return nil, fmt.Errorf("delivery %s: %w", id, err)
		}
		if err := wire.Events.Decode([]byte(status), &d.Status); err != nil {
			return nil, fmt.Errorf("delivery %s: %w", id, err)
		}
		if task.Valid {
			d.Task = &api.DeliveryTask{ID: events.Ulid(task.String), State: events.TaskState(state), Model: modelName(model)}
			if reason != "" {
				d.Task.Reason = &reason
			}
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// modelName returns provider/id of a model, or "" when it cannot be read.
func modelName(raw string) string {
	var m sidecar.Model
	if json.Unmarshal([]byte(raw), &m) != nil || m.ID == nil {
		return ""
	}
	return Provider(m) + "/" + *m.ID
}
