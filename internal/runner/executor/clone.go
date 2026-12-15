package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/bketelsen/constellation/internal/runner/session"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// cloneEnv lets git use only the transports that checkRepo allows, also after a
// redirect, and fail rather than ask for a password at the runner's terminal.
var cloneEnv = []string{"GIT_ALLOW_PROTOCOL=https:ssh:file", "GIT_TERMINAL_PROMPT=0"}

// scpLike is git's short form of an ssh URL, such as git@host:path. Nothing in
// it can look like an option or like the helper syntax <transport>::<address>.
var scpLike = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*@[A-Za-z0-9][A-Za-z0-9.-]*:[A-Za-z0-9_./~][^\x00-\x20\x7f]*$`)

// clone makes the checkout of the project's branch. It runs as a session does,
// so none of git's processes outlives the lease. git uses the sign-in of the
// runner's user, such as a credential helper or an ssh key.
func clone(ctx context.Context, spec project.ProjectSpec, dir, checkout string, env []string) error {
	if err := checkRepo(spec.Repo); err != nil {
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

// checkRepo allows only clone URLs that cannot run a command on the runner or
// leave a credential in the checkout, where the agent's commands can read it.
// Its errors do not repeat the URL, because that can hold a credential.
func checkRepo(repo string) error {
	if scpLike.MatchString(repo) {
		return nil
	}
	u, err := url.Parse(repo)
	if err != nil {
		return errors.New("the project's repo is not a URL")
	}
	if _, password := u.User.Password(); password || u.Scheme == "https" && u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("the project's repo must have no credential, query or fragment")
	}
	option := strings.HasPrefix(u.Host, "-") || strings.HasPrefix(u.User.Username(), "-")
	switch u.Scheme {
	case "https", "ssh":
		if u.Hostname() != "" && !option {
			return nil
		}
	case "file":
		if u.Host == "" && u.User == nil && strings.HasPrefix(u.Path, "/") {
			return nil
		}
	}
	return errors.New("the project's repo must be like https://host/path, ssh://user@host/path, user@host:path or file:///path")
}

// tail keeps the end of what is written to it, for an error message.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	const most = 2000
	*t = append(*t, p...)
	*t = (*t)[max(0, len(*t)-most):]
	return len(p), nil
}
