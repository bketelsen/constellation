package github

import (
	"context"
	"errors"
	"fmt"

	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// What a runner needs. Without workflows, GitHub refuses a push that changes a workflow.
var (
	readPermissions = map[string]string{"contents": "read"}
	pushPermissions = map[string]string{"contents": "write", "workflows": "write"}
)

// What the chief gets (ADR-0035): the rights of the Hub itself. They merge nothing: that takes the right to write contents, as a push
// does. So the Hub keeps chiefPush for itself and pushes for the chief. It cannot change a workflow, which could do with the
// repository what its own token may.
var (
	chiefPermissions = hubPermissions
	chiefPush        = map[string]string{"contents": "write"}
)

var errNoAccount = errors.New("GitHub does not name the App's account")

// self is the App's own account, which the commits of agents are by.
type self struct {
	name, email string
}

// Access gives a runner access to one repository, to read it or also to push to it
// (ADR-0020). Each call makes a new token. Nothing keeps it.
func (a *App) Access(ctx context.Context, repo string, push bool) (runner.GitAccess, error) {
	if push {
		return a.access(ctx, repo, pushPermissions)
	}
	return a.access(ctx, repo, readPermissions)
}

// ChiefAccess is for the chief, as Access is for a runner. The one with push is only for the Hub.
func (a *App) ChiefAccess(ctx context.Context, repo string, push bool) (runner.GitAccess, error) {
	if push {
		return a.access(ctx, repo, chiefPush)
	}
	return a.access(ctx, repo, chiefPermissions)
}

func (a *App) access(ctx context.Context, repo string, permissions map[string]string) (runner.GitAccess, error) {
	_, name, err := split(repo)
	if err != nil {
		return runner.GitAccess{}, err
	}
	proof, err := a.proof()
	if err != nil {
		return runner.GitAccess{}, err
	}
	t, err := a.mint(ctx, proof, repo, name, permissions)
	if err != nil {
		return runner.GitAccess{}, err
	}
	who, err := a.whoami(ctx, proof, t.value, repo)
	if err != nil {
		return runner.GitAccess{}, err
	}
	return runner.GitAccess{Url: "https://github.com/" + repo + ".git", Token: t.value, AuthorName: who.name, AuthorEmail: who.email}, nil
}

// whoami returns the App's account. GitHub links a commit to it by the address.
func (a *App) whoami(ctx context.Context, proof, secret, repo string) (self, error) {
	a.mu.Lock()
	known := a.self
	a.mu.Unlock()
	if known != nil {
		return *known, nil
	}
	var app struct {
		Slug string `json:"slug"`
	}
	if err := a.send(ctx, proof, repo, "GET", "/app", nil, &app); err != nil {
		return self{}, err
	}
	if app.Slug == "" {
		return self{}, errNoAccount
	}
	var user struct {
		ID int64 `json:"id"`
	}
	who := self{name: app.Slug + "[bot]"}
	if err := a.send(ctx, secret, repo, "GET", "/users/"+app.Slug+"%5Bbot%5D", nil, &user); err != nil {
		return self{}, err
	}
	if user.ID <= 0 {
		return self{}, errNoAccount
	}
	who.email = fmt.Sprintf("%d+%s@users.noreply.github.com", user.ID, who.name)
	a.mu.Lock()
	a.self = &who
	a.mu.Unlock()
	return who, nil
}
