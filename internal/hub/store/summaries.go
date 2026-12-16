package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

// newest is the place of the newest event of the delivery d in the log.
const newest = "(SELECT pos FROM events WHERE stream = 'delivery/' || d.id ORDER BY seq DESC LIMIT 1)"

// DeliverySummaries returns the deliveries that wait for the owner, then the other open ones,
// each in the order of the work, and then up to ended of those that have ended, the newest end first. All
// are from one moment.
func (s *Store) DeliverySummaries(ctx context.Context, ended int) ([]api.DeliverySummary, error) {
	return openAndEnded(ctx, s.read, ended)
}

func openAndEnded(ctx context.Context, db querier, ended int) ([]api.DeliverySummary, error) {
	return summaries(ctx, db, `WHERE d.waits_for <> 'nothing' OR d.id IN (
			SELECT d.id FROM deliveries d WHERE d.waits_for = 'nothing' ORDER BY `+newest+` DESC LIMIT ?)
		ORDER BY CASE d.waits_for WHEN 'owner' THEN 0 WHEN 'nothing' THEN 2 ELSE 1 END, CASE d.waits_for WHEN 'nothing' THEN -e.pos ELSE d.place END, d.ord`, ended)
}

// DeliverySummary returns where one delivery is.
func (s *Store) DeliverySummary(ctx context.Context, id string) (api.DeliverySummary, error) {
	return summary(ctx, s.read, id)
}

// Whole is all that the Hub keeps about a delivery, from one moment.
type Whole struct {
	At       time.Time
	Summary  api.DeliverySummary
	Delivery Delivery
	Results  []DeliveryResult
	Tasks    []api.DeliveryTaskRun
	Tries    []MergeTry
}

// WholeDelivery returns a delivery with its summary, its evidence and its tasks.
func (s *Store) WholeDelivery(ctx context.Context, id string) (w Whole, err error) {
	tx, err := s.read.BeginTx(ctx, nil)
	if err != nil {
		return w, err
	}
	defer tx.Rollback() //nolint:errcheck // a read has nothing to undo
	w.At = s.clock.Now().UTC()
	if w.Summary, err = summary(ctx, tx, id); err != nil {
		return w, err
	}
	if w.Delivery, err = delivery(ctx, tx, id); err != nil {
		return w, err
	}
	if w.Results, err = deliveryResults(ctx, tx, id); err != nil {
		return w, err
	}
	if w.Tries, err = mergeTries(ctx, tx, id); err != nil {
		return w, err
	}
	w.Tasks, err = deliveryTasks(ctx, tx, id)
	return w, err
}

func summary(ctx context.Context, db querier, id string) (api.DeliverySummary, error) {
	list, err := summaries(ctx, db, "WHERE d.id = ?", id)
	if err == nil && len(list) == 0 {
		err = ErrNoDelivery
	}
	if err != nil {
		return api.DeliverySummary{}, err
	}
	return list[0], nil
}

// summaries decodes nothing that can fail, so a delivery that the engine cannot read is in the
// list too, and hides no other.
func summaries(ctx context.Context, db querier, where string, args ...any) ([]api.DeliverySummary, error) {
	rows, err := db.QueryContext(ctx, `SELECT d.id, d.project_id, d.repo, d.issue, d.issue_title, d.created_at, coalesce(e.ts, ''),
			d.state, d.waits_for, coalesce(d.until, 0), d.reason, d.round, d.level, d.head, coalesce(d.pull, 0),
			t.id, coalesce(t.state, ''), coalesce(t.reason, ''), CASE WHEN json_valid(t.spec) THEN coalesce(t.spec ->> '$.model', '') ELSE '' END
		FROM deliveries d
		LEFT JOIN events e ON e.pos = `+newest+`
		LEFT JOIN tasks t ON t.id = d.task_id `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	out := []api.DeliverySummary{}
	heads := map[int]string{}
	for rows.Next() {
		var s api.DeliverySummary
		var d Delivery
		var id, projectID, updated, state, reason, model string
		var task sql.NullString
		var created, until int64
		if err := rows.Scan(&id, &projectID, &s.Repo, &s.Issue, &s.Title, &created, &updated,
			&d.State, &d.WaitsFor, &until, &d.Reason, &d.Round, &d.Level, &d.Head, &d.Pull, &task, &state, &reason, &model); err != nil {
			return nil, err
		}
		s.ID, s.Project, s.CreatedAt = events.Ulid(id), project.Name(projectID), time.UnixMilli(created).UTC()
		if s.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
			s.UpdatedAt = s.CreatedAt
		}
		if until > 0 {
			d.Until = time.UnixMilli(until)
		}
		if task.Valid {
			d.TaskID = task.String
			s.Task = &api.DeliveryTask{ID: events.Ulid(task.String), State: events.TaskState(state), Model: modelName(model)}
			if reason != "" {
				s.Task.Reason = &reason
			}
		}
		s.Status = d.status()
		if d.State == events.DeliveryStateStateReady {
			heads[len(out)] = d.Head
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// Only a delivery that waits for the owner has notes to show.
	for i, head := range heads {
		results, err := deliveryResults(ctx, db, string(out[i].ID))
		if err != nil {
			return nil, err
		}
		if n := len(Notes(head, results)); n > 0 {
			out[i].Notes = &n
		}
	}
	return out, nil
}

// modelName returns provider/id of a model, or "" when it cannot be read.
func modelName(raw string) string {
	var m sidecar.Model
	if wire.Sidecar.Decode([]byte(raw), &m) != nil || m.ID == nil {
		return ""
	}
	return Provider(m) + "/" + *m.ID
}
