package executor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

const toolsPrefix = "constellation-tools-"

// toolFiles are the files that say which tools and dependencies a project has.
var toolFiles = []string{"mise.toml", ".mise.toml", "mise.lock", ".tool-versions", "go.mod", "go.sum", "go.work", "go.work.sum", "package.json", "package-lock.json"}

// prepareScript fills a new tool cache. It runs in a checkout of the base branch, in a
// sandbox with network, where nothing is worth stealing. An error ends it: half a cache
// would stay until one of the files changes.
const prepareScript = checkoutScript + `
if [ -e mise.toml ] || [ -e .mise.toml ] || [ -e .tool-versions ]; then
	command -v mise >/dev/null || { echo "the project has its tools in mise, which this machine does not have in /usr"; exit 1; }
	mise install
fi
each() {
	git ls-files -z -- "$1" "*/$1" | while IFS= read -r -d "" file; do
		case "/$file" in */testdata/*|*/vendor/*|*/node_modules/*) continue ;; esac
		(cd "$(dirname "$file")" && shift && "$@" </dev/null)
	done
}
set -o pipefail
if command -v go >/dev/null; then each go.mod go mod download; fi
if command -v npm >/dev/null; then each package-lock.json npm ci --ignore-scripts --no-audit --no-fund; fi
if [ -n "$5" ]; then bash -e -c "$5"; fi`

// tools returns the directory with the project's tools and dependencies as its base
// branch names them. It makes one when there is none, and done gives it free. A task
// never changes it.
func (e *Executor) tools(ctx context.Context, p project.ProjectSpec, s source) (dir string, done func(), err error) {
	name, err := toolsName(ctx, p, s)
	if err != nil {
		return "", nil, err
	}
	// One at a time: each uses all of the machine, and two tasks can need the same one.
	select {
	case e.preparing <- struct{}{}:
		defer func() { <-e.preparing }()
	case <-ctx.Done():
		return "", nil, context.Cause(ctx)
	}
	cache := filepath.Join(e.cfg.Dir, name)
	// From here on nobody removes it. One that a newer one has replaced goes with the end
	// of its last task.
	projectName := string(p.Project)
	e.mu.Lock()
	e.used[cache]++
	e.mu.Unlock()
	release := func() {
		e.mu.Lock()
		if e.used[cache]--; e.used[cache] == 0 {
			delete(e.used, cache)
		}
		e.mu.Unlock()
		e.trim(projectName)
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	if _, err := os.Stat(cache); errors.Is(err, os.ErrNotExist) {
		if err := e.prepare(ctx, p, s, cache); err != nil {
			return "", nil, fmt.Errorf("install the project's tools: %w", err)
		}
	} else if err != nil {
		return "", nil, err
	}
	e.mu.Lock()
	e.newest[projectName] = cache
	e.mu.Unlock()
	e.trim(projectName)
	return cache, release, nil
}

// toolsName is another one for each content of the files that name tools.
func toolsName(ctx context.Context, p project.ProjectSpec, s source) (string, error) {
	out, err := git(ctx, s.dir, cleanEnv, "ls-tree", "-r", "-z", "refs/heads/"+s.base)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	_, _ = fmt.Fprintf(sum, "%s\x00%s\x00", prepareScript, prepareOf(p))
	for entry := range strings.SplitSeq(out, "\x00") {
		if _, file, ok := strings.Cut(entry, "\t"); ok && slices.Contains(toolFiles, path.Base(file)) {
			_, _ = fmt.Fprintf(sum, "%s\x00", entry)
		}
	}
	return fmt.Sprintf("%s%s-%x", toolsPrefix, p.Project, sum.Sum(nil)[:12]), nil
}

func prepareOf(p project.ProjectSpec) string {
	if p.Sandbox == nil || p.Sandbox.Prepare == nil {
		return ""
	}
	return *p.Sandbox.Prepare
}

// prepare makes a tool cache. It gets its name only when all of it worked.
func (e *Executor) prepare(ctx context.Context, p project.ProjectSpec, s source, dir string) error {
	e.cfg.Logger.Info("install the project's tools", "project", p.Project)
	tmp, box, err := e.newSandbox(s)
	if err != nil {
		return err
	}
	defer e.remove(tmp)
	box.Cache = filepath.Join(tmp, "cache")
	if err := os.Mkdir(box.Cache, 0o700); err != nil {
		return err
	}
	proxy, err := sandbox.Listen(filepath.Join(tmp, "net"), []string{sandbox.AnyHost}, e.cfg.Logger)
	if err != nil {
		return err
	}
	defer proxy.Close()
	box.Proxy = filepath.Join(tmp, "net")
	s.branch = s.base
	if _, err := inside(ctx, box, tmp, prepareScript, s.branch, s.url, s.name, s.email, prepareOf(p)); err != nil {
		return err
	}
	return os.Rename(box.Cache, dir)
}

// trim removes the older tool caches of a project, but none that a task uses.
func (e *Executor) trim(projectName string) {
	entries, err := os.ReadDir(e.cfg.Dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		dir := filepath.Join(e.cfg.Dir, entry.Name())
		// The name ends with "-" and the 24 digits of the sum, and a project's name can
		// begin with another one's.
		own := strings.HasPrefix(entry.Name(), toolsPrefix+projectName+"-") && len(entry.Name()) == len(toolsPrefix+projectName)+25
		if !own {
			continue
		}
		// First it loses its name: half a cache would look like a whole one if the runner
		// died here. New removes what begins with taskPrefix.
		old := filepath.Join(e.cfg.Dir, taskPrefix+"old-"+entry.Name())
		e.mu.Lock()
		newest := e.newest[projectName]
		unused := newest != "" && dir != newest && e.used[dir] == 0 && os.Rename(dir, old) == nil
		e.mu.Unlock()
		if unused {
			e.remove(old)
		}
	}
}
