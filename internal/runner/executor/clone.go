package executor

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// cloneEnv lets git use only the transports that repourl.Check allows, also after a
// redirect, and fail rather than ask for a password at the runner's terminal.
var cloneEnv = []string{"GIT_ALLOW_PROTOCOL=https:ssh:file", "GIT_TERMINAL_PROMPT=0"}

// clone makes the checkout of the project's branch. It runs as a session does,
// so none of git's processes outlives the lease. git uses the sign-in of the
// runner's user, such as a credential helper or an ssh key.
func clone(ctx context.Context, spec project.ProjectSpec, dir, checkout string, env []string) error {
	if err := repourl.Check(spec.Repo); err != nil {
		return fmt.Errorf("clone: %w", err)
	}
	branch := spec.Branch
	if branch == "" {
		branch = "main" // the schema's default
	}
	var output tail
	err := session.Run(ctx, dir, append(env, cloneEnv...), &output, "git", "clone", "--quiet", "--branch="+branch, "--", spec.Repo, checkout)
	if err != nil {
		return fmt.Errorf("clone: %w\n%s", err, strings.ToValidUTF8(string(bytes.TrimSpace(output)), "?"))
	}
	return nil
}

// tail keeps the end of what is written to it, for an error message.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	const most = 2000
	*t = append(*t, p...)
	*t = (*t)[max(0, len(*t)-most):]
	return len(p), nil
}
