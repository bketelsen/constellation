package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

const deliveryStream = "delivery/"

// DeliveryStream returns the stream of a delivery's delivery.state events.
func DeliveryStream(id string) string { return deliveryStream + id }

var (
	// ErrNoDelivery is returned for a delivery id that the store does not have.
	ErrNoDelivery = errors.New("no such delivery")
	// ErrStale is returned for a change of a delivery that someone else has
	// changed since it was read.
	ErrStale = errors.New("the delivery has changed meanwhile")
	// ErrWrongRepo is returned for an approval of an issue in another repository
	// than its project has.
	ErrWrongRepo = errors.New("the issue is not in the project's repository")
	// ErrOtherOpen is returned for the reopening of a delivery of an issue that has another open delivery.
	ErrOtherOpen = errors.New("the issue has another open delivery")
)

// Approval is what the owner approved: an issue as it read at that moment.
type Approval struct {
	// Key names the one act of approval, such as one setting of a label. The same
	// key again starts nothing.
	Key     string
	By      string // login on GitHub, or the name of a client token
	Project string
	Repo    string // owner/name on GitHub
	Issue   int
	Title   string
	Body    string
	// Level is the risk level that is expected, if one is known.
	Level string
	// Browser is the paired browser in which it was given, if it was.
	Browser string
	// Change is the id of the request of that browser.
	Change Change
	// Steered says that the chief gave it, see Delivery.Steered.
	Steered bool
}

// Delivery takes one approved issue to a pull request.
type Delivery struct {
	ID string
	// Rev grows with each change.
	Rev      int
	Approval Approval // only what comes before Level, without Key
	// Base is the branch that the change goes to, the project's one at the approval.
	Base      string
	CreatedAt time.Time

	State events.DeliveryStateState
	// WaitsFor is the one next step: the task TaskID or an event, both no longer
	// than Until, or the owner. Only a delivery that has ended waits for nothing.
	WaitsFor events.DeliveryStateWaitsFor
	TaskID   string
	Until    time.Time
	// StepUntil is when the last step that had a task has to end. The tasks that follow a
	// limited one share it.
	StepUntil time.Time
	// Reason says in words what it waits for.
	Reason string
	// Resume is the state in which a retry goes on, while it waits for the owner.
	Resume events.DeliveryStateState

	// Round counts the coding rounds since the owner last approved or retried it,
	// and Tries the tasks of the current step that ended without a usable result.
	Round, Tries int
	Level        string
	Plan         string
	// Findings are what the next coding round has to settle.
	Findings runner.Findings
	// Head is the commit that the delivery is at.
	Head                string
	PullTitle, PullBody string
	Pull                int
	// Coders are the vendors of the models that may have written what is at Head since
	// the last commit that a review has read. None of them may review it.
	Coders []string
	// Trying are the vendors whose coding task has not reported a commit: one can
	// still appear on the branch.
	Trying []string
	// Labelled is set before the pull request gets the label for the owner.
	Labelled bool
	// Steered is set when the chief started it, and once a note for its agents came with a client token or from
	// the chief, so the words may not be the owner's. No rule merges it then.
	Steered bool
}

// The kinds of evidence, beside the four kinds of a step.
const (
	ResultChecks = "checks" // the Hub's own checks of the diff
	ResultCI     = "ci"
	ResultPushed = "pushed" // somebody else pushed this commit to the branch
)

// DeliveryResult is one piece of evidence about a commit. It never changes.
type DeliveryResult struct {
	Kind     string
	Head     string // empty for a plan
	Pass     bool
	Findings runner.Findings
	TaskID   string // empty for what the Hub or GitHub said
	Model    string
	// Coders are those of the delivery, for a commit that it got to.
	Coders []string
	At     time.Time
	// Title and Body are the title and the text of the delivery then. The store sets them.
	Title, Body string
}

// DeliveryTask is the task of a step.
type DeliveryTask struct {
	Task api.NewTask
	Step runner.Step
}

// DeliveryChange is the next form of a delivery and what goes with it.
type DeliveryChange struct {
	Delivery Delivery
	// Task is the task that it waits for from now on.
	Task *DeliveryTask
	// Results is the evidence that led here.
	Results []DeliveryResult
	// GivesUp says that the change is only right while the task that the delivery
	// waited for has not ended.
	GivesUp bool
	// Change is the id of what the owner asked for, if this is that.
	Change Change
	// Try is what a merge rule does about the head, if it does something now.
	Try *MergeTry
	// Reopen says that the delivery was cancelled or closed and is open again in this change. It goes to the
	// end of the order. Without it, a delivery that has ended is only stored for its label.
	Reopen bool
}

// Admit stores a delivery for an approved issue. It waits until then for the
// engine to take it up. An approval that was seen before, or an issue with an open
// delivery, gets the delivery that there is, and created is false.
func (s *Store) Admit(ctx context.Context, a Approval, until time.Time) (d Delivery, created bool, err error) {
	if a.Key == "" || a.By == "" || a.Repo == "" {
		return d, false, errors.New("an approval needs a key, who gave it and a repository")
	}
	id := ulid.Make().String()
	err = s.tx(ctx, func(tx *tx) error {
		err := tx.QueryRowContext(ctx, "SELECT delivery_id FROM delivery_approvals WHERE approval = ?", a.Key).Scan(&id)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		p, err := currentProject(ctx, tx, a.Project)
		if err != nil {
			return err
		}
		if name := repourl.GitHub(p.Spec.Repo); name == "" || !strings.EqualFold(name, a.Repo) {
			return fmt.Errorf("%w: %s of %s", ErrWrongRepo, a.Repo, a.Project)
		}
		err = tx.QueryRowContext(ctx, "SELECT id FROM deliveries WHERE repo = ? COLLATE NOCASE AND issue = ? AND waits_for <> 'nothing'", a.Repo, a.Issue).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			created = true
			d = Delivery{State: events.DeliveryStateStateAdmitted, WaitsFor: events.DeliveryStateWaitsForEvent, Reason: "the Hub takes it up", Level: a.Level}
			if _, err = tx.ExecContext(ctx, `INSERT INTO deliveries (id, rev, project_id, repo, base, issue, issue_title, issue_body, approved_by, created_at, state, waits_for, until, reason, resume, level, steered)
				VALUES (?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)`, id, a.Project, a.Repo, p.Spec.Branch, a.Issue, a.Title, a.Body, a.By, s.clock.Now().UnixMilli(),
				string(d.State), string(d.WaitsFor), until.UnixMilli(), d.Reason, a.Level, a.Steered); err == nil {
				d.Until = until
				err = s.reportDelivery(ctx, tx, id, d)
			}
		}
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO delivery_approvals (approval, delivery_id, browser) VALUES (?, ?, ?)", a.Key, id, a.Browser); err != nil {
			return err
		}
		if err = s.pickIdeas(ctx, tx, a, id); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, a.Change, id)
	})
	if err != nil {
		return Delivery{}, false, err
	}
	d, err = s.Delivery(ctx, id)
	return d, created, err
}

// OpenDelivery returns the id of the open delivery of an issue, "" when there is none.
func (s *Store) OpenDelivery(ctx context.Context, repo string, issue int) (id string, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT id FROM deliveries WHERE repo = ? COLLATE NOCASE AND issue = ? AND waits_for <> 'nothing'", repo, issue).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return id, err
}

// Approved says whether an approval with this key has been taken.
func (s *Store) Approved(ctx context.Context, key string) (yes bool, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM delivery_approvals WHERE approval = ?)", key).Scan(&yes)
	return yes, err
}

// SaveDelivery stores a change of a delivery, with the event that reports it, in
// one transaction. It returns ErrStale when the change does not come from the
// newest form. The task that the delivery no longer waits for is cancelled if it
// has not ended. An error says that nothing is stored.
//
// A change after the end has no event: only the label goes then, and the newest event still
// says when the delivery ended.
func (s *Store) SaveDelivery(ctx context.Context, c DeliveryChange) (Delivery, error) {
	d, task := c.Delivery, c.Task
	d.Reason = clip(d.Reason)
	findings, err := formatFindings(d.Findings)
	if err != nil {
		return Delivery{}, err
	}
	err = s.tx(ctx, func(tx *tx) error {
		old, err := deliveries(ctx, tx, "WHERE id = ?", d.ID)
		switch {
		case err != nil:
			return err
		case len(old) == 0:
			return ErrNoDelivery
		case old[0].Rev != d.Rev:
			return ErrStale
		}
		if err := s.keepChange(ctx, tx, c.Change, d.ID); err != nil {
			return err
		}
		if c.Reopen {
			if old[0].WaitsFor != events.DeliveryStateWaitsForNothing || old[0].State == events.DeliveryStateStateMerged {
				return ErrStale
			}
			var other string
			err := tx.QueryRowContext(ctx, "SELECT id FROM deliveries WHERE repo = ? COLLATE NOCASE AND issue = ? AND waits_for <> 'nothing' AND id <> ?", old[0].Approval.Repo, old[0].Approval.Issue, d.ID).Scan(&other)
			if err == nil {
				return ErrOtherOpen
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if task != nil {
			if d.TaskID, err = s.createTask(ctx, tx, task.Task, &task.Step, UserStarted); err != nil {
				return err
			}
		}
		if before := old[0].TaskID; before != "" && before != d.TaskID {
			_, _, err := s.cancel(ctx, tx, before)
			if errors.Is(err, ErrFinished) && c.GivesUp {
				return ErrStale
			}
			if err != nil && !errors.Is(err, ErrFinished) {
				return err
			}
		}
		for _, r := range c.Results {
			verdict := "changes"
			if r.Pass {
				verdict = "pass"
			}
			list, err := formatFindings(r.Findings)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO delivery_results (delivery_id, kind, head, verdict, findings, task_id, model, coders, at, title, body) VALUES (?, ?, ?, ?, ?, nullif(?, ''), ?, ?, ?, ?, ?)",
				d.ID, r.Kind, r.Head, verdict, list, r.TaskID, r.Model, formatList(r.Coders), s.clock.Now().UnixMilli(), d.PullTitle, d.PullBody); err != nil {
				return err
			}
		}
		if c.Try != nil {
			if err := s.keepTry(ctx, tx, d.ID, *c.Try); err != nil {
				return err
			}
		}
		var until *int64
		if !d.Until.IsZero() {
			until = new(d.Until.UnixMilli())
		}
		var stepUntil int64
		if !d.StepUntil.IsZero() {
			stepUntil = d.StepUntil.UnixMilli()
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET rev = rev + 1, state = ?, waits_for = ?, task_id = nullif(?, ''), until = ?, reason = ?, resume = ?, round = ?, tries = ?,
			level = ?, plan = ?, findings = ?, head = ?, pull_title = ?, pull_body = ?, pull = nullif(?, 0), coders = ?, trying = ?, labelled = ?, step_until = ?, steered = ? WHERE id = ?`,
			string(d.State), string(d.WaitsFor), d.TaskID, until, d.Reason, string(d.Resume), d.Round, d.Tries,
			d.Level, d.Plan, findings, d.Head, d.PullTitle, d.PullBody, d.Pull, formatList(d.Coders), formatList(d.Trying), d.Labelled, stepUntil, d.Steered, d.ID); err != nil {
			return err
		}
		if c.Reopen {
			if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET place = (SELECT max(place) + 1 FROM deliveries) WHERE id = ?", d.ID); err != nil {
				return err
			}
			if err := orderChanged(ctx, tx); err != nil {
				return err
			}
		}
		if old[0].WaitsFor != events.DeliveryStateWaitsForNothing || c.Reopen {
			if err := s.reportDelivery(ctx, tx, d.ID, d); err != nil {
				return err
			}
		}
		d, err = delivery(ctx, tx, d.ID)
		return err
	})
	if err != nil {
		return Delivery{}, err
	}
	return d, nil
}

// reportDelivery writes the delivery.state event of a change.
func (s *Store) reportDelivery(ctx context.Context, tx *tx, id string, d Delivery) error {
	_, err := s.append(ctx, tx, DeliveryStream(id), events.EventTypeDeliveryState, d.status())
	return err
}

// status is where a delivery is, as its readers get it.
func (d Delivery) status() events.DeliveryState {
	change := events.DeliveryState{State: d.State, WaitsFor: d.WaitsFor, Round: d.Round}
	if !d.Until.IsZero() {
		change.Until = new(d.Until.UTC())
	}
	if d.TaskID != "" {
		change.TaskID = new(events.Ulid(d.TaskID))
	}
	if d.Reason != "" {
		change.Reason = &d.Reason
	}
	if d.Level != "" {
		change.Level = new(events.DeliveryStateLevel(d.Level))
	}
	if d.Head != "" {
		change.Head = &d.Head
	}
	if d.Pull != 0 {
		change.Pull = &d.Pull
	}
	return change
}

// Delivery returns one delivery.
func (s *Store) Delivery(ctx context.Context, id string) (Delivery, error) {
	return delivery(ctx, s.read, id)
}

func delivery(ctx context.Context, db querier, id string) (Delivery, error) {
	list, err := deliveries(ctx, db, "WHERE id = ?", id)
	if err == nil && len(list) == 0 {
		err = ErrNoDelivery
	}
	if err != nil {
		return Delivery{}, err
	}
	return list[0], nil
}

// OpenDeliveries returns the deliveries that have not ended, in the order of their places.
func (s *Store) OpenDeliveries(ctx context.Context) ([]Delivery, error) {
	return deliveries(ctx, s.read, "WHERE waits_for <> 'nothing' ORDER BY place, ord")
}

// MoveFirst puts an open delivery before all others. The tasks that run go on. It returns ErrStale
// for one that has ended.
func (s *Store) MoveFirst(ctx context.Context, id string, c Change) error {
	return s.tx(ctx, func(tx *tx) error {
		if err := s.keepChange(ctx, tx, c, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "UPDATE deliveries SET place = (SELECT min(place) - 1 FROM deliveries WHERE waits_for <> 'nothing') WHERE id = ? AND waits_for <> 'nothing'", id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrStale
		}
		return orderChanged(ctx, tx)
	})
}

// DeliveriesToMove returns the ids of the deliveries that can have something to do,
// in the order of their places: the open ones, and those that have ended and left a label on their
// pull request. It reads nothing else, so one that cannot be read hides no other.
func (s *Store) DeliveriesToMove(ctx context.Context) (ids []string, err error) {
	rows, err := s.read.QueryContext(ctx, "SELECT id FROM deliveries WHERE waits_for <> 'nothing' OR labelled = 1 ORDER BY place, ord")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Notes are the findings that the reviews and the steward's checks named while they passed
// the commit head. What they said about an older commit stays in the evidence.
func Notes(head string, results []DeliveryResult) runner.Findings {
	var notes runner.Findings
	if head == "" {
		return notes
	}
	for _, r := range results {
		if r.Pass && r.Head == head && (r.Kind == string(runner.StepKindReview) || r.Kind == string(runner.StepKindAccept)) {
			notes = append(notes, r.Findings...)
		}
	}
	return notes
}

// DeliveryResults returns the evidence of a delivery, oldest first.
func (s *Store) DeliveryResults(ctx context.Context, id string) ([]DeliveryResult, error) {
	return deliveryResults(ctx, s.read, id)
}

func deliveryResults(ctx context.Context, db querier, id string) ([]DeliveryResult, error) {
	rows, err := db.QueryContext(ctx, "SELECT kind, head, verdict = 'pass', findings, coalesce(task_id, ''), model, coders, at, title, body FROM delivery_results WHERE delivery_id = ? ORDER BY ord", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var out []DeliveryResult
	for rows.Next() {
		var r DeliveryResult
		var findings, coders string
		var at int64
		if err := rows.Scan(&r.Kind, &r.Head, &r.Pass, &findings, &r.TaskID, &r.Model, &coders, &at, &r.Title, &r.Body); err != nil {
			return nil, err
		}
		if r.Coders, err = parseList(coders); err != nil {
			return nil, fmt.Errorf("delivery %s: %w", id, err)
		}
		r.Findings = readFindings(findings)
		r.At = time.UnixMilli(at).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// querier is the readers' connection or a write transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func deliveries(ctx context.Context, db querier, where string, args ...any) ([]Delivery, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, rev, project_id, repo, base, issue, issue_title, issue_body, approved_by, created_at, state, waits_for, coalesce(task_id, ''), coalesce(until, 0),
		reason, resume, round, tries, level, plan, findings, head, pull_title, pull_body, coalesce(pull, 0), coders, trying, labelled, step_until, steered FROM deliveries `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var out []Delivery
	for rows.Next() {
		var d Delivery
		var findings, coders, trying string
		var created, until, stepUntil int64
		if err := rows.Scan(&d.ID, &d.Rev, &d.Approval.Project, &d.Approval.Repo, &d.Base, &d.Approval.Issue, &d.Approval.Title, &d.Approval.Body, &d.Approval.By, &created,
			&d.State, &d.WaitsFor, &d.TaskID, &until, &d.Reason, &d.Resume, &d.Round, &d.Tries, &d.Level, &d.Plan, &findings, &d.Head,
			&d.PullTitle, &d.PullBody, &d.Pull, &coders, &trying, &d.Labelled, &stepUntil, &d.Steered); err != nil {
			return nil, err
		}
		d.Findings = readFindings(findings)
		if d.Coders, err = parseList(coders); err != nil {
			return nil, fmt.Errorf("delivery %s: %w", d.ID, err)
		}
		if d.Trying, err = parseList(trying); err != nil {
			return nil, fmt.Errorf("delivery %s: %w", d.ID, err)
		}
		d.CreatedAt = time.UnixMilli(created).UTC()
		if until > 0 {
			d.Until = time.UnixMilli(until).UTC()
		}
		if stepUntil > 0 {
			d.StepUntil = time.UnixMilli(stepUntil).UTC()
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// formatFindings refuses what parseFindings could not read again. The list can be
// longer than the one of a single result, because it can come from several.
func formatFindings(list runner.Findings) (string, error) {
	if len(list) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(list)
	if err == nil {
		_, err = parseFindings(string(raw))
	}
	return string(raw), err
}

func parseFindings(raw string) (list runner.Findings, err error) {
	items, err := parseItems(raw)
	if err != nil {
		return nil, err
	}
	for i, item := range items {
		var f runner.Finding
		if err := wire.Runner.Decode(item, &f); err != nil {
			return nil, fmt.Errorf("finding %d: %w", i+1, err)
		}
		list = append(list, f)
	}
	return list, nil
}

// readFindings never fails: a list that a later schema refuses must not stop the
// delivery that has it, nor the others.
func readFindings(raw string) runner.Findings {
	list, err := parseFindings(raw)
	if err != nil {
		return runner.Findings{{Title: "The stored findings cannot be read", Detail: err.Error()}}
	}
	return list
}
