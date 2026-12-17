package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

//go:embed looks.sql
var looksSQL string

// MaxOpenIdeas is how many open ideas a steward has at most when a look begins. With so many, the next ones would not be read.
const MaxOpenIdeas = 20

// What one look brings at most, and how many suggested lines wait at most.
const (
	MaxIdeas     = 5
	MaxLines     = 3
	maxWaiting   = 10
	ideaForgets  = 180 * Day // a declined one is told to the looks for so long
	ideaGoesAway = 60 * Day
)

// Errors of looks.
var (
	ErrNoLook = errors.New("the Hub does not have this look")
	// ErrLookMoved is returned for a change of a look that is not any more where the caller saw it.
	ErrLookMoved  = errors.New("the look has gone on since")
	ErrLooking    = errors.New("this steward looks already, or is about to")
	ErrNotLooking = errors.New("this steward does not look now")
	ErrNoProjects = errors.New("this steward has no project")
	ErrFullList   = fmt.Errorf("this steward has %d open ideas already: pick, park or decline some of them first", MaxOpenIdeas)
)

// Look is one look of a steward at one repository.
type Look struct {
	ID, Steward, Project, By string
	At, EndedAt              time.Time
	State                    api.LookState
	// Why is why it has failed or was dropped.
	Why string
	// Repo is what it reads, once it has had a task, and Issues has the titles of the open issues that it was told of.
	Repo   string
	Issues map[int]string
	// Head is the commit that it has read.
	Head string
	// Ideas is how many it has brought.
	Ideas int
	// Tasks are its tries, oldest first.
	Tasks []string
}

func (l Look) open() bool {
	return l.State == api.LookStateWaiting || l.State == api.LookStateWorking
}

// LookEnd is what has become of a look.
type LookEnd struct {
	State api.LookState
	Why   string
	Head  string
	Ideas []Idea
	Lines []string
	// Gone has the ids of open ideas of its repository that are not so any more.
	Gone []string
}

// AskLooks makes a look for each project of a steward. Its ideas that nobody has picked for long go away before.
func (s *Store) AskLooks(ctx context.Context, name, by string, c Change) error {
	return s.tx(ctx, func(tx *tx) error {
		if _, done, err := s.changeMade(ctx, tx, c); err != nil || done {
			return err
		}
		w, err := steward(ctx, tx, "WHERE s.name = ?", name)
		if err != nil {
			return err
		}
		if len(w.Projects) == 0 {
			return ErrNoProjects
		}
		var busy bool
		// A project can have come from another steward that still looks at it.
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM looks WHERE ended_at IS NULL AND (steward = ?1 OR project_id IN (SELECT project_id FROM steward_projects WHERE steward = ?1)))`, name).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return ErrLooking
		}
		now := s.clock.Now()
		if _, err := tx.ExecContext(ctx, "UPDATE ideas SET state = 'gone', reason = 'nobody has picked it for 60 days', changed_at = ?, changed_by = '' WHERE steward = ? AND state = 'open' AND coalesce(changed_at, at) <= ?",
			now.UnixMilli(), name, now.Add(-ideaGoesAway).UnixMilli()); err != nil {
			return err
		}
		if n, err := openIdeas(ctx, tx, name); err != nil {
			return err
		} else if n >= MaxOpenIdeas {
			return ErrFullList
		}
		for _, p := range w.Projects {
			if _, err := tx.ExecContext(ctx, "INSERT INTO looks (id, steward, project_id, author, at, state) VALUES (?, ?, ?, ?, ?, 'waiting')", ulid.Make().String(), name, p, by, now.UnixMilli()); err != nil {
				return err
			}
		}
		if err := s.stewardChanged(ctx, tx, name); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, c, name)
	})
}

// StopLooks ends all looks of a steward that wait or run. The runner of one that runs hears of it with its next heartbeat.
func (s *Store) StopLooks(ctx context.Context, name, by string, c Change) error {
	return s.tx(ctx, func(tx *tx) error {
		if _, done, err := s.changeMade(ctx, tx, c); err != nil || done {
			return err
		}
		if _, err := steward(ctx, tx, "WHERE s.name = ?", name); err != nil {
			return err
		}
		open, err := looks(ctx, tx, "WHERE steward = ? AND ended_at IS NULL", name)
		if err != nil {
			return err
		}
		if len(open) == 0 {
			return ErrNotLooking
		}
		for _, l := range open {
			state := api.LookStateDropped
			if n := len(l.Tasks); n > 0 {
				state = api.LookStateFailed
				if _, _, err := s.cancel(ctx, tx, l.Tasks[n-1]); err != nil && !errors.Is(err, ErrFinished) {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, "UPDATE looks SET state = ?, why = ?, ended_at = ? WHERE id = ?", string(state), "stopped by "+by, s.clock.Now().UnixMilli(), l.ID); err != nil {
				return err
			}
		}
		if err := s.stewardChanged(ctx, tx, name); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, c, name)
	})
}

// stewardChanged tells the pages to read again.
func (s *Store) stewardChanged(ctx context.Context, tx *tx, name string) error {
	_, err := s.append(ctx, tx, "steward/"+name, events.EventTypeStewardChanged, events.StewardChanged{Steward: name})
	return err
}

// OpenLooks returns those that have not ended, oldest first.
func (s *Store) OpenLooks(ctx context.Context) ([]Look, error) {
	return looks(ctx, s.read, "WHERE ended_at IS NULL ORDER BY ord")
}

// Looks returns the newest ones of a steward, newest first.
func (s *Store) Looks(ctx context.Context, steward string, most int) ([]Look, error) {
	return looks(ctx, s.read, "WHERE steward = ? ORDER BY ord DESC LIMIT ?", steward, most)
}

// Look returns one.
func (s *Store) Look(ctx context.Context, id string) (Look, error) {
	return look(ctx, s.read, id)
}

func look(ctx context.Context, q querier, id string) (Look, error) {
	all, err := looks(ctx, q, "WHERE id = ?", id)
	if err == nil && len(all) == 0 {
		err = ErrNoLook
	}
	if err != nil {
		return Look{}, err
	}
	return all[0], nil
}

func looks(ctx context.Context, q querier, where string, args ...any) (all []Look, err error) {
	rows, err := q.QueryContext(ctx, `SELECT id, steward, project_id, author, at, coalesce(ended_at, 0), state, why, repo, issues, head,
		(SELECT count(*) FROM ideas WHERE look_id = looks.id),
		coalesce((SELECT group_concat(task_id, ' ' ORDER BY n) FROM look_tasks WHERE look_id = looks.id), '') FROM looks `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var l Look
		var at, ended int64
		var issues, tasks string
		if err := rows.Scan(&l.ID, &l.Steward, &l.Project, &l.By, &at, &ended, &l.State, &l.Why, &l.Repo, &issues, &l.Head, &l.Ideas, &tasks); err != nil {
			return nil, err
		}
		if l.Issues, err = parseTitles(issues); err != nil {
			return nil, fmt.Errorf("look %s: %w", l.ID, err)
		}
		l.At, l.Tasks = time.UnixMilli(at).UTC(), strings.Fields(tasks)
		if ended != 0 {
			l.EndedAt = time.UnixMilli(ended).UTC()
		}
		all = append(all, l)
	}
	return all, rows.Err()
}

// TaskRuns describes tasks, as those of a delivery. The round is the place in the list.
func (s *Store) TaskRuns(ctx context.Context, ids []string) ([]api.DeliveryTaskRun, error) {
	out := []api.DeliveryTaskRun{}
	for i, id := range ids {
		run, ok, err := taskRun(ctx, s.read, id)
		if err != nil {
			return nil, err
		}
		if ok {
			run.Round = i + 1
			out = append(out, run)
		}
	}
	return out, nil
}

// BeginLook queues the next try of a look that has had so many tries, behind all other tasks.
func (s *Store) BeginLook(ctx context.Context, id string, tries int, repo string, issues map[int]string, t DeliveryTask) error {
	told, err := json.Marshal(issues)
	if err != nil {
		return err
	}
	if issues == nil {
		told = []byte("{}")
	}
	return s.tx(ctx, func(tx *tx) error {
		l, err := look(ctx, tx, id)
		if err != nil {
			return err
		}
		if !l.open() || len(l.Tasks) != tries {
			return ErrLookMoved
		}
		t.Step.DeliveryID, t.Step.Kind = events.Ulid(id), runner.StepKindLook
		task, err := s.createTask(ctx, tx, t.Task, &t.Step, Scheduled)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO look_tasks (look_id, n, task_id) VALUES (?, ?, ?)", id, tries+1, task); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE looks SET state = 'working', repo = ?, issues = ? WHERE id = ?", repo, string(told), id); err != nil {
			return err
		}
		return s.stewardChanged(ctx, tx, l.Steward)
	})
}

// EndLook ends a look and stores what it has brought, all or nothing. A look whose task still waits for a runner can end too, and the
// task then goes away. One whose task runs returns ErrLookMoved.
func (s *Store) EndLook(ctx context.Context, id string, tries int, e LookEnd) error {
	return s.tx(ctx, func(tx *tx) error {
		l, err := look(ctx, tx, id)
		if err != nil {
			return err
		}
		if !l.open() || len(l.Tasks) != tries {
			return ErrLookMoved
		}
		if tries > 0 {
			task := l.Tasks[tries-1]
			var state events.TaskState
			if err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE id = ?", task).Scan(&state); err != nil {
				return err
			}
			switch state {
			case events.TaskStateDone, events.TaskStateFailed, events.TaskStateCancelled:
			case events.TaskStateQueued:
				if _, _, err := s.cancel(ctx, tx, task); err != nil {
					return err
				}
			default:
				return ErrLookMoved
			}
		}
		now := s.clock.Now()
		if _, err := tx.ExecContext(ctx, "UPDATE looks SET state = ?, why = ?, head = ?, ended_at = ? WHERE id = ?", string(e.State), e.Why, e.Head, now.UnixMilli(), id); err != nil {
			return err
		}
		for _, g := range e.Gone {
			if _, err := tx.ExecContext(ctx, "UPDATE ideas SET state = 'gone', reason = 'a look says that it is not so any more', changed_at = ?1, changed_by = '' WHERE id = ?3 AND repo = ?4 COLLATE NOCASE AND project_id = ?5 AND state = 'open' AND steward IN "+sameKind,
				now.UnixMilli(), l.Steward, g, l.Repo, l.Project); err != nil {
				return err
			}
		}
		if err := s.addIdeas(ctx, tx, l, e.Ideas); err != nil {
			return err
		}
		if err := s.suggest(ctx, tx, l, e.Lines); err != nil {
			return err
		}
		return s.stewardChanged(ctx, tx, l.Steward)
	})
}

// addIdeas stores the ideas of a look, without those that there are already.
func (s *Store) addIdeas(ctx context.Context, tx *tx, l Look, ideas []Idea) error {
	if len(ideas) > MaxIdeas {
		ideas = ideas[:MaxIdeas]
	}
	known, err := s.knownIdeas(ctx, tx, "i.repo = ?1 COLLATE NOCASE AND i.steward IN "+sameKind, l.Repo, l.Steward)
	if err != nil {
		return err
	}
	for _, i := range ideas {
		if slices.ContainsFunc(known, func(k Idea) bool {
			return i.Issue != 0 && k.Issue == i.Issue || strings.EqualFold(strings.TrimSpace(k.Title), strings.TrimSpace(i.Title))
		}) {
			continue
		}
		if i.Issue != 0 {
			var busy bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM deliveries WHERE repo = ? COLLATE NOCASE AND issue = ? AND waits_for <> 'nothing')", l.Repo, i.Issue).Scan(&busy); err != nil {
				return err
			}
			if busy {
				continue
			}
		}
		known = append(known, i)
		evidence, err := json.Marshal(append(runner.EvidenceList{}, i.Evidence...))
		if err != nil {
			return err
		}
		var body, issue any = i.Body, nil
		if i.Issue != 0 {
			body, issue = nil, i.Issue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ideas (id, steward, project_id, repo, look_id, title, body, issue, why, evidence, benefit, size, weakness, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			ulid.Make().String(), l.Steward, l.Project, l.Repo, l.ID, i.Title, body, issue, i.Why, string(evidence), i.Benefit, i.Size, i.Weakness, s.clock.Now().UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

// suggest stores lines for the notebook, without those that it has, that wait, or that the owner did not want.
func (s *Store) suggest(ctx context.Context, tx *tx, l Look, lines []string) error {
	if len(lines) > MaxLines {
		lines = lines[:MaxLines]
	}
	w, err := steward(ctx, tx, "WHERE s.name = ?", l.Steward)
	if err != nil {
		return err
	}
	have := strings.Split(w.Notebook.Text, "\n")
	for _, line := range lines {
		if slices.ContainsFunc(have, func(h string) bool { return strings.EqualFold(strings.TrimSpace(h), line) }) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO suggested_lines (id, steward, look_id, text, at) SELECT ?1, ?2, ?3, ?4, ?5
			WHERE NOT EXISTS (SELECT 1 FROM suggested_lines WHERE steward = ?2 AND text = ?4 AND coalesce(added, 0) = 0)
			AND (SELECT count(*) FROM suggested_lines WHERE steward = ?2 AND added IS NULL) < ?6`,
			ulid.Make().String(), l.Steward, l.ID, line, s.clock.Now().UnixMilli(), maxWaiting); err != nil {
			return err
		}
	}
	return nil
}

// SuggestedLine is a line that a look suggests for the notebook of its steward.
type SuggestedLine struct {
	ID, Text, Project string
	At                time.Time
}

// ErrNoLine is returned for a suggested line that does not wait any more.
var ErrNoLine = errors.New("this line does not wait any more")

// SuggestedLines returns those that wait, oldest first.
func (s *Store) SuggestedLines(ctx context.Context, steward string) (all []SuggestedLine, err error) {
	rows, err := s.read.QueryContext(ctx, "SELECT s.id, s.text, l.project_id, s.at FROM suggested_lines s JOIN looks l ON l.id = s.look_id WHERE s.steward = ? AND s.added IS NULL ORDER BY s.ord", steward)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var l SuggestedLine
		var at int64
		if err := rows.Scan(&l.ID, &l.Text, &l.Project, &at); err != nil {
			return nil, err
		}
		l.At = time.UnixMilli(at).UTC()
		all = append(all, l)
	}
	return all, rows.Err()
}

// DecideLine puts a suggested line at the end of the notebook, of which the owner saw this version, or away.
func (s *Store) DecideLine(ctx context.Context, name, id string, add bool, seen int64, browser string, c Change) error {
	return s.tx(ctx, func(tx *tx) error {
		if _, done, err := s.changeMade(ctx, tx, c); err != nil || done {
			return err
		}
		var line string
		err := tx.QueryRowContext(ctx, "SELECT text FROM suggested_lines WHERE id = ? AND steward = ? AND added IS NULL", id, name).Scan(&line)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoLine
		}
		if err != nil {
			return err
		}
		if add {
			w, err := steward(ctx, tx, "WHERE s.name = ?", name)
			if err != nil {
				return err
			}
			text := line
			if w.Notebook.Text != "" {
				text = w.Notebook.Text + "\n" + line
			}
			if len([]rune(text)) > MaxNotebook {
				return ErrFullNotebook
			}
			if err := s.saveNotebook(ctx, tx, name, text, seen, browser); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE suggested_lines SET added = ?, browser = ?, decided_at = ? WHERE id = ?", add, browser, s.clock.Now().UnixMilli(), id); err != nil {
			return err
		}
		if err := s.stewardChanged(ctx, tx, name); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, c, name)
	})
}

// MaxNotebook is how many characters a notebook can have, as NotebookText in api.schema.json.
const MaxNotebook = 8_000

// ErrFullNotebook is returned for a line that has no place.
var ErrFullNotebook = fmt.Errorf("the notebook has no room for this line: it can have %d characters", MaxNotebook)
