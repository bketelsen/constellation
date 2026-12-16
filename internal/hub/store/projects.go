package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bketelsen/constellation/internal/hub/weaken"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

var (
	// ErrNoProject is returned for a project, or a version of one, that the
	// registry does not have.
	ErrNoProject = errors.New("no such project")
	// ErrOtherOwner is returned for a spec that names another owner than the
	// project has.
	ErrOtherOwner = errors.New("the project belongs to another owner")
	// ErrRepoInUse is returned for a spec with another repository while the project
	// has an open delivery: its issue was approved for the repository it has.
	ErrRepoInUse = errors.New("the project has an open delivery for its repository")
	// ErrProjectTooLarge is returned for a spec over MaxProjectBytes.
	ErrProjectTooLarge = errors.New("the project spec is too large")
)

// MaxProjectBytes is the most that a stored spec can have. CreateTask keeps that
// much room in each task, so no later version makes a queued task too large.
const MaxProjectBytes = 64 << 10

// ApplyProject saves a spec as the next version of its project, which the first
// one creates, and moves the project's tasks that never had a lease to it. A
// spec equal to the current version changes nothing: the answer is then that
// version, and created is false. One that weakens the project (see
// weaken.Weakens) is stored as a proposal instead, and the error is a
// *WaitsError; only DecideProposal makes a version of it. Each call takes back
// what the author asked for before.
func (s *Store) ApplyProject(ctx context.Context, spec project.ProjectSpec, author, reason string) (v api.ProjectVersion, created bool, err error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return v, false, err
	}
	// Decoded and marshalled once more, so that every stored spec has its
	// defaults and equal specs have equal bytes.
	if err := wire.Project.Decode(raw, &spec); err != nil {
		return v, false, err
	}
	if raw, err = json.Marshal(spec); err != nil {
		return v, false, err
	}
	if len(raw) > MaxProjectBytes {
		return v, false, fmt.Errorf("%w: %d bytes, the most is %d", ErrProjectTooLarge, len(raw), MaxProjectBytes)
	}
	id, owner := string(spec.Project), string(spec.Owner)
	var waits *WaitsError
	err = s.tx(ctx, func(tx *tx) error {
		current, err := currentProject(ctx, tx, id)
		if err != nil && !errors.Is(err, ErrNoProject) {
			return err
		}
		switch {
		case err == nil && current.owner != owner:
			return fmt.Errorf("%w: %s", ErrOtherOwner, id)
		case err == nil && current.raw == string(raw):
			v = current.ProjectVersion
			return withdraw(ctx, tx, id, author)
		}
		var before *project.ProjectSpec
		if current.raw != "" {
			before = &current.Spec
		}
		weakens, err := weaken.Weakens(before, spec)
		if err != nil {
			return err
		}
		if len(weakens) > 0 {
			p, err := s.propose(ctx, tx, api.ProjectProposal{Project: spec.Project, BaseVersion: current.Version, Author: author, Reason: reason, Weakens: weakens}, spec, string(raw), current.raw)
			waits = &WaitsError{p}
			return err
		}
		if err := withdraw(ctx, tx, id, author); err != nil {
			return err
		}
		created = true
		v, err = s.saveVersion(ctx, tx, api.ProjectVersion{Version: current.Version + 1, Author: author, Reason: reason, Spec: spec}, string(raw), optionalSpec(current.raw))
		return err
	})
	if err == nil && waits != nil {
		err = waits
	}
	return v, created && err == nil, err
}

// repoMayChange refuses another repository while the project has an open delivery. raw is the
// current spec, empty for a new project.
func repoMayChange(ctx context.Context, tx *tx, raw string, spec project.ProjectSpec) error {
	if raw == "" {
		return nil
	}
	var current project.ProjectSpec
	if err := wire.Project.Decode([]byte(raw), &current); err != nil || current.Repo == spec.Repo {
		return err
	}
	var open bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM deliveries WHERE project_id = ? AND waits_for <> 'nothing')", string(spec.Project)).Scan(&open); err != nil {
		return err
	}
	if open {
		return fmt.Errorf("%w: %s", ErrRepoInUse, spec.Project)
	}
	return nil
}

// saveVersion stores the next version of a project, whose number v has. raw is its spec, and
// previous the one before, nil for the first version.
func (s *Store) saveVersion(ctx context.Context, tx *tx, v api.ProjectVersion, raw string, previous json.RawMessage) (api.ProjectVersion, error) {
	id, now := string(v.Spec.Project), s.clock.Now().UnixMilli()
	v.CreatedAt = time.UnixMilli(now).UTC()
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, owner, version, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET version = excluded.version`, id, string(v.Spec.Owner), v.Version, now); err != nil {
		return v, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO project_versions (project_id, version, spec, author, reason, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		id, v.Version, raw, v.Author, v.Reason, now); err != nil {
		return v, err
	}
	if err := s.follow(ctx, tx, v); err != nil {
		return v, err
	}
	return v, s.announce(ctx, tx, v, previous)
}

// announce writes the project.changed event of a new version, in the transaction
// that stores it. The event's reason is never empty, as its schema asks.
func (s *Store) announce(ctx context.Context, tx *tx, v api.ProjectVersion, previous json.RawMessage) error {
	diff, err := specDiff(previous, v.Spec, v.Version-1, v.Version)
	if err != nil {
		return err
	}
	_, err = s.append(ctx, tx, ProjectStream(string(v.Spec.Project)), events.EventTypeProjectChanged, events.ProjectChanged{
		ProjectID: string(v.Spec.Project), Version: v.Version, Author: v.Author, Reason: reasonOf(v.Reason), Diff: diff,
	})
	return err
}

func reasonOf(given string) string {
	if given == "" {
		return "no reason given"
	}
	return given
}

// follow moves the tasks of a project that are not pinned to its new version.
func (s *Store) follow(ctx context.Context, tx *tx, v api.ProjectVersion) error {
	rows, err := tx.QueryContext(ctx, "SELECT id, spec FROM tasks WHERE project_id = ? AND pinned = 0 AND state = 'queued'", string(v.Spec.Project))
	if err != nil {
		return err
	}
	stored := map[string]string{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return errors.Join(err, rows.Close())
		}
		stored[id] = raw
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	need := needsOf(v.Spec)
	for id, raw := range stored {
		spec, err := s.decodeSpec(id, raw)
		if err != nil {
			continue // the scheduler finds it and fails it
		}
		spec.Project, spec.ProjectVersion = v.Spec, v.Version
		changed, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		if _, err := update(ctx, tx, "UPDATE tasks SET spec = ?, project_version = ?, project_slots = ?, memory_mib = ?, cpus = ? WHERE id = ?",
			string(changed), v.Version, slotsOf(v.Spec), need.MemoryMiB, need.CPUs, id); err != nil {
			return err
		}
	}
	return nil
}

// Project returns a version of a project, 0 for the current one.
func (s *Store) Project(ctx context.Context, id string, version int) (api.ProjectVersion, error) {
	p, err := scanProject(s.read.QueryRowContext(ctx, projectQuery+"iif(?2 = 0, p.version, ?2)", id, version))
	return p.ProjectVersion, err
}

// UnreadableProjects is the error of Projects for those that it could not read, by name.
type UnreadableProjects []UnreadableProject

// UnreadableProject is a project that is there, and why it cannot be read.
type UnreadableProject struct {
	Project string
	// Repo is the clone URL in what is stored, "" when that does not say one either.
	Repo string
	Err  error
}

func (u UnreadableProjects) Error() string { return errors.Join(u.Unwrap()...).Error() }

// Unwrap returns the error of each project, with its name.
func (u UnreadableProjects) Unwrap() (all []error) {
	for _, p := range u {
		all = append(all, fmt.Errorf("project %s: %w", p.Project, p.Err))
	}
	return all
}

// Projects returns the current version of each project, by name. One that cannot be read hides no
// other: the error is then UnreadableProjects, and the others are there.
func (s *Store) Projects(ctx context.Context) (all []api.ProjectVersion, err error) {
	rows, err := s.read.QueryContext(ctx, "SELECT id FROM projects ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var unreadable UnreadableProjects
	for _, id := range ids {
		p, err := s.Project(ctx, id, 0)
		if err != nil {
			u := UnreadableProject{Project: id, Err: err}
			// A spec of a newer Hub has one. Without an answer it stays empty.
			_ = s.read.QueryRowContext(ctx, `SELECT coalesce(v.spec ->> '$.repo', '') FROM projects p JOIN project_versions v ON v.project_id = p.id AND v.version = p.version
				WHERE p.id = ? AND json_valid(v.spec)`, id).Scan(&u.Repo)
			unreadable = append(unreadable, u)
			continue
		}
		all = append(all, p)
	}
	if len(unreadable) > 0 {
		return all, unreadable
	}
	return all, nil
}

const projectQuery = `SELECT p.owner, v.version, v.spec, v.author, v.reason, v.created_at
	FROM projects p JOIN project_versions v ON v.project_id = p.id WHERE p.id = ?1 AND v.version = `

// projectRow is a version with what the registry compares: the project's owner
// and the spec's bytes.
type projectRow struct {
	api.ProjectVersion
	owner, raw string
}

func currentProject(ctx context.Context, tx *tx, id string) (projectRow, error) {
	return scanProject(tx.QueryRowContext(ctx, projectQuery+"p.version", id))
}

func scanProject(row *sql.Row) (p projectRow, err error) {
	var created int64
	err = row.Scan(&p.owner, &p.Version, &p.raw, &p.Author, &p.Reason, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return projectRow{}, ErrNoProject
	}
	if err != nil {
		return projectRow{}, err
	}
	p.CreatedAt = time.UnixMilli(created).UTC()
	return p, wire.Project.Decode([]byte(p.raw), &p.Spec)
}

// Resources are what running tasks reserve on a runner.
type Resources struct{ MemoryMiB, CPUs int }

// needsOf returns the runner.resources of a spec, 0 for what it does not say.
func needsOf(p project.ProjectSpec) (r Resources) {
	if p.Runner == nil || p.Runner.Resources == nil {
		return r
	}
	if m := p.Runner.Resources.MemoryMiB; m != nil {
		r.MemoryMiB = *m
	}
	if c := p.Runner.Resources.Cpus; c != nil {
		r.CPUs = *c
	}
	return r
}

func slotsOf(p project.ProjectSpec) int {
	if p.Limits == nil || p.Limits.Slots == nil {
		return 0
	}
	return *p.Limits.Slots
}
