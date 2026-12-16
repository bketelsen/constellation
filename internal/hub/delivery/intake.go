package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
)

// Issues is what the intake reads and does at GitHub.
type Issues interface {
	// Labelled returns the open issues that have a label now.
	Labelled(ctx context.Context, repo, label string) ([]Issue, error)
	// Refuse takes the label away from an issue and says there why nothing starts.
	Refuse(ctx context.Context, repo string, issue int, label, why string) error
}

// Issue is an issue with the label that asks for a delivery.
type Issue struct {
	Number      int
	Title, Body string
	// Key names the last setting of the label, and By is the login of who did it. An app
	// ends with [bot], which no login of a person can.
	Key, By string
	// ChangedBy is who changed the issue since then, also when it was By.
	ChangedBy string
	// Level is the risk level that its labels name, if any: such a change gets a plan first.
	// It does not matter who set them, because the level of the real change counts later.
	Level string
}

// Intake starts a delivery for each issue that the owner labels.
type Intake struct {
	Engine *Engine
	Issues Issues
	// Label is the label that starts a delivery.
	Label string
	// Every is the time between two looks, 1 min by default.
	Every time.Duration

	// done has the key of the last label that was dealt with, for each issue. The store
	// knows them too: this only saves it the question.
	done map[string]string
}

// Run looks for labels until ctx ends.
func (i *Intake) Run(ctx context.Context) error {
	for {
		i.Pass(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-i.clock().At(i.clock().Now().Add(cmp.Or(i.Every, time.Minute))):
		}
	}
}

func (i *Intake) clock() clock.Clock   { return i.Engine.Clock }
func (i *Intake) logger() *slog.Logger { return i.Engine.Logger }

// Pass looks once at each project with a repository at GitHub. What goes wrong with one
// does not hold up the others.
func (i *Intake) Pass(ctx context.Context) {
	projects, err := i.Engine.Store.Projects(ctx)
	if err != nil {
		i.logger().Error("the projects cannot be read", "error", err)
	}
	if i.done == nil {
		i.done = map[string]string{}
	}
	owners := map[string][]string{} // repository -> projects
	var repos []string
	var unreadable store.UnreadableProjects
	_ = errors.As(err, &unreadable)
	for _, p := range projects {
		if repo := repourl.GitHub(p.Spec.Repo); repo != "" {
			if owners[repo] == nil {
				repos = append(repos, repo)
			}
			owners[repo] = append(owners[repo], string(p.Spec.Project))
		}
	}
	for _, u := range unreadable { // it starts nothing, and still has its repository
		if repo := repourl.GitHub(u.Repo); owners[repo] != nil {
			owners[repo] = append(owners[repo], u.Project)
		}
	}
	for _, repo := range repos {
		if names := owners[repo]; len(names) > 1 {
			i.logger().Error("labels start nothing in a repository of more than one project", "repo", repo, "projects", strings.Join(names, ", "))
			continue
		}
		if err := i.look(ctx, owners[repo][0], repo); err != nil && ctx.Err() == nil {
			i.logger().Warn("labels cannot be read, trying again later", "repo", repo, "error", err)
		}
	}
}

func (i *Intake) look(ctx context.Context, project, repo string) error {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	issues, err := i.Issues.Labelled(ctx, repo, i.Label)
	if err != nil {
		return err
	}
	var failed error
	for _, issue := range issues {
		name := fmt.Sprintf("%s#%d", repo, issue.Number)
		if i.done[name] == issue.Key {
			continue
		}
		if err := i.take(ctx, project, repo, name, issue); err != nil {
			failed = errors.Join(failed, fmt.Errorf("issue %d: %w", issue.Number, err))
			continue
		}
		i.done[name] = issue.Key
	}
	return failed
}

func (i *Intake) take(ctx context.Context, project, repo, name string, issue Issue) error {
	if !strings.EqualFold(issue.By, i.Engine.Owner) {
		i.logger().Warn("a label of somebody else starts nothing", "issue", name, "by", issue.By)
		return nil
	}
	approved, err := i.Engine.Store.Approved(ctx, issue.Key)
	if err != nil || approved {
		return err
	}
	// What the owner read is not what is there now.
	if issue.ChangedBy != "" {
		i.logger().Warn("an issue changed after its approval, so nothing starts", "issue", name, "by", issue.ChangedBy)
		return i.Issues.Refuse(ctx, repo, issue.Number, i.Label,
			fmt.Sprintf("Constellation did not start: %s changed this issue after it got the label `%s`. Read it again, and set the label again if you still approve it.", issue.ChangedBy, i.Label))
	}
	_, _, err = i.Engine.Admit(ctx, store.Approval{Key: issue.Key, By: issue.By, Project: project, Repo: repo, Issue: issue.Number, Title: issue.Title, Body: unmarked(issue.Body), Level: issue.Level})
	return err
}
