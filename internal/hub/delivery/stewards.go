package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// ErrNotAtGitHub is returned for a project whose repository is not at GitHub, or that the Hub does not have.
var ErrNotAtGitHub = errors.New("no such project with a repository at GitHub")

// ErrKindUnknown is returned when GitHub does not say whether a repository is public. Nothing has changed then.
var ErrKindUnknown = errors.New("GitHub does not say now whether the repository is public")

// StewardRepo is a repository of a steward, and why its deliveries go without the notebook, if they do.
type StewardRepo struct{ Project, Repo, Without string }

// kindAsked is how long GitHub may take to say of all repositories of a steward whether they are public.
const kindAsked = 8 * time.Second

func (e *Engine) githubRepos(ctx context.Context) (repos map[string]string, names []string, err error) {
	all, err := e.Store.Projects(ctx)
	var unreadable store.UnreadableProjects
	if err != nil && !errors.As(err, &unreadable) {
		return nil, nil, err
	}
	repos = map[string]string{}
	for _, p := range all {
		if repo := repourl.GitHub(p.Spec.Repo); repo != "" {
			repos[string(p.Spec.Project)] = repo
			names = append(names, string(p.Spec.Project))
		}
	}
	return repos, names, nil
}

// SaveSteward makes a steward with these projects, or gives it these. All their repositories are public at GitHub, or all are
// private, because the notebook of the steward gets into the texts of their pull requests.
func (e *Engine) SaveSteward(ctx context.Context, name string, projects []string, author, changeID string) error {
	c := store.Change{ID: changeID, Request: fmt.Sprintf("steward %s %q", name, projects)}
	if _, done, err := e.Store.ChangeMade(ctx, c); err != nil || done {
		return err
	}
	old, err := e.Store.Steward(ctx, name)
	isNew := errors.Is(err, store.ErrNoSteward)
	if err != nil && !isNew {
		return err
	}
	if isNew && len(projects) == 0 {
		return &Hindrance{Why: "a new steward needs at least one project"}
	}
	repos, _, err := e.githubRepos(ctx)
	if err != nil {
		return err
	}
	for i, p := range projects {
		if repos[p] == "" {
			return fmt.Errorf("%w: %s", ErrNotAtGitHub, p)
		}
		private, err := e.GitHub.Private(ctx, repos[p])
		if err != nil {
			return fmt.Errorf("%w: %w", ErrKindUnknown, err)
		}
		if isNew && i == 0 {
			old.Private = private
		}
		if private != old.Private {
			return fmt.Errorf("%w: %s is %s", store.ErrStewardKind, repos[p], kind(private))
		}
	}
	return e.Store.SaveSteward(ctx, store.Steward{Name: name, Private: old.Private, Projects: projects}, author, c)
}

// FreeProjects returns the projects at GitHub that no steward has, by name.
func (e *Engine) FreeProjects(ctx context.Context) (free []string, err error) {
	_, names, err := e.githubRepos(ctx)
	if err != nil {
		return nil, err
	}
	all, err := e.Store.Stewards(ctx)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, s := range all {
		for _, p := range s.Projects {
			taken[p] = true
		}
	}
	for _, n := range names {
		if !taken[n] {
			free = append(free, n)
		}
	}
	return free, nil
}

// StewardRepos asks GitHub whether the repositories of a steward are still of its kind.
func (e *Engine) StewardRepos(ctx context.Context, s store.Steward) (all []StewardRepo, err error) {
	repos, _, err := e.githubRepos(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, kindAsked)
	defer cancel()
	for _, p := range s.Projects {
		r := StewardRepo{Project: p, Repo: repos[p]}
		if r.Repo == "" {
			r.Without = "the project has no repository at GitHub now"
		} else if private, err := e.GitHub.Private(ctx, r.Repo); err != nil {
			r.Without = ErrKindUnknown.Error()
		} else if private != s.Private {
			r.Without = fmt.Sprintf("the repository is %s now, and this steward is for %s ones", kind(private), kind(s.Private))
		}
		all = append(all, r)
	}
	return all, nil
}

func kind(private bool) string {
	if private {
		return "private"
	}
	return "public"
}

// notebook is what the steward of a repository knows, for a step that gets it, or "".
func (e *Engine) notebook(ctx context.Context, d store.Delivery, step runner.StepKind) (string, error) {
	if step != runner.StepKindPlan && step != runner.StepKindAccept {
		return "", nil
	}
	s, err := e.Store.StewardOf(ctx, d.Approval.Project)
	if errors.Is(err, store.ErrNoSteward) || err == nil && s.Notebook.Text == "" {
		return "", nil
	} else if err != nil {
		return "", err
	}
	private, err := e.GitHub.Private(ctx, d.Approval.Repo)
	if err != nil {
		return "", err
	}
	if private != s.Private {
		e.Logger.Warn("a step goes without the notebook of its steward", "delivery", d.ID, "steward", s.Name, "repo", d.Approval.Repo, "is", kind(private))
		return "", nil
	}
	return s.Notebook.Text, nil
}
