package hub_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi" //nolint:gosec // only git's own program runs, for a test
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// forge is GitHub as git sees it: git's own server, which wants a password.
type forge struct {
	url, dir string
	users    []string
}

func newForge(t *testing.T) *forge {
	t.Helper()
	path, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	f := &forge{dir: filepath.Join(t.TempDir(), "acme", "web.git")}
	git(t, "", "init", "--quiet", "--bare", "--initial-branch", "trunk", f.dir)
	git(t, f.dir, "config", "http.receivepack", "true")
	backend := &cgi.Handler{Path: filepath.Join(strings.TrimSpace(string(path)), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(filepath.Dir(f.dir)), "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		f.users = append(f.users, user+" "+password)
		if password != "push" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if r.ContentLength < 0 { // which a CGI program cannot take
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.url = server.URL + "/acme/web.git"
	return f
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := tryGit(t, dir, args...)
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return out
}

func tryGit(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C",
		"GIT_AUTHOR_NAME=c", "GIT_AUTHOR_EMAIL=c@example.com", "GIT_COMMITTER_NAME=c", "GIT_COMMITTER_EMAIL=c@example.com")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The chief pushes branches of its own through the Hub, with git as it is, and nothing else.
func TestTheChiefPushes(t *testing.T) {
	there := newForge(t)
	access := func(_ context.Context, repo string, push bool) (runner.GitAccess, error) {
		if repo != "acme/web" {
			return runner.GitAccess{}, errors.New("another repository")
		}
		return runner.GitAccess{Url: there.url, Token: map[bool]string{true: "push", false: "read"}[push], AuthorName: "a", AuthorEmail: "e"}, nil
	}
	f := start(t, hub.Limits{}, func(c *hub.Config) { c.Deliveries, c.ChiefAccess = &engine{}, access })
	f.admit("Title", "why")
	token, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	remote := func(password, repo string) string {
		return strings.Replace(f.url, "://", "://chief:"+password+"@", 1) + "/v1/git/" + repo
	}
	work := t.TempDir()
	git(t, work, "init", "--quiet", "--initial-branch", "trunk")
	// More than git sends in one piece.
	big := make([]byte, 3<<20)
	for i, n := 0, uint32(1); i < len(big); i++ {
		n = n*1664525 + 1013904223
		big[i] = byte(n >> 24)
	}
	f.ok(os.WriteFile(filepath.Join(work, "big"), big, 0o600))
	git(t, work, "add", ".")
	git(t, work, "commit", "--quiet", "--message", "one")
	git(t, work, "tag", "v1")
	good := remote(token, "acme/web.git")
	git(t, work, "push", good, "HEAD:refs/heads/chief/first")
	git(t, work, "commit", "--quiet", "--allow-empty", "--message", "two")
	git(t, work, "push", remote(token, "ACME/web"), "HEAD:refs/heads/chief/first", "HEAD:refs/heads/chief/a.b/c")
	if got := git(t, there.dir, "rev-parse", "chief/first"); got != git(t, work, "rev-parse", "HEAD") {
		t.Errorf("it is at %s", got)
	}

	for name, args := range map[string][]string{
		"the base":              {good, "HEAD:refs/heads/trunk"},
		"a delivery":            {good, "HEAD:refs/heads/constellation/7-x"},
		"a tag":                 {good, "v1"},
		"one good, one bad":     {good, "HEAD:refs/heads/chief/second", "HEAD:refs/heads/trunk"},
		"one bad, one good":     {good, "HEAD:refs/heads/trunk", "HEAD:refs/heads/chief/second"},
		"a name that looks so":  {good, "HEAD:refs/heads/x/chief/y"},
		"a pull request":        {good, "HEAD:refs/pull/1/head"},
		"another repository":    {remote(token, "acme/other.git"), "HEAD:refs/heads/chief/first"},
		"another kind of token": {remote(f.client("cli"), "acme/web.git"), "HEAD:refs/heads/chief/first"},
		"no token":              {remote("x", "acme/web.git"), "HEAD:refs/heads/chief/first"},
	} {
		if out, err := tryGit(t, work, append([]string{"push"}, args...)...); err == nil {
			t.Errorf("%s is pushed: %s", name, out)
		}
	}
	if out, err := tryGit(t, work, "push", good, "HEAD:refs/heads/chief/second", "HEAD:refs/heads/trunk"); err == nil || strings.Count(out, "(the Hub pushes only branches below chief/, and all or none)") != 2 {
		t.Errorf("git does not say why: %s", out)
	}
	if got, want := git(t, there.dir, "for-each-ref", "--format=%(refname)"), "refs/heads/chief/a.b/c\nrefs/heads/chief/first\n"; got != want {
		t.Errorf("there is now %q", got)
	}
	// A clone without the whole history.
	short := filepath.Join(t.TempDir(), "short")
	git(t, "", "clone", "--quiet", "--depth", "1", "--branch", "chief/first", "file://"+there.dir, short)
	git(t, short, "commit", "--quiet", "--allow-empty", "--message", "three")
	git(t, short, "push", good, "HEAD:refs/heads/chief/a.b/c")
	// Its own branches it can also put back and take away.
	git(t, work, "push", "--force", good, "HEAD~1:refs/heads/chief/first", ":refs/heads/chief/a.b/c")
	if got := git(t, there.dir, "for-each-ref", "--format=%(refname)"); got != "refs/heads/chief/first\n" {
		t.Errorf("there is now %q", got)
	}
	if out, err := tryGit(t, work, "fetch", good, "chief/first"); err == nil {
		t.Errorf("it reads through the Hub: %s", out)
	}
	if log := f.log.String(); strings.Contains(log, token) || strings.Contains(log, "push\"") || !strings.Contains(log, `msg="the chief pushes" client=chief repo=acme/web branches=[refs/heads/chief/first]`) {
		t.Errorf("the log:\n%s", log)
	}

	// A token for the shell, which cannot push.
	status, answer := f.request(http.MethodPost, "/v1/github/acme/web/access", token, "")
	if status != http.StatusOK || !strings.Contains(answer, `"token":"read"`) {
		t.Errorf("%d %s", status, answer)
	}
	if status, _ := f.request(http.MethodPost, "/v1/github/acme/other/access", token, ""); status != http.StatusNotFound {
		t.Errorf("another repository: %d", status)
	}
}

// What is no push of git is refused before GitHub gets any of it.
func TestWhatIsNoPush(t *testing.T) {
	asked := 0
	f := start(t, hub.Limits{}, func(c *hub.Config) {
		c.Deliveries = &engine{}
		c.ChiefAccess = func(context.Context, string, bool) (runner.GitAccess, error) {
			asked++
			return runner.GitAccess{}, errors.New("x")
		}
	})
	f.admit("Title", "why")
	token, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	zero, one := strings.Repeat("0", 40), strings.Repeat("1", 40)
	line := func(s string) string { return fmt.Sprintf("%04x", len(s)+4) + s }
	for _, body := range []string{"", "00", "zzzz", "0001", "0004", "0010abc", line(zero + " " + one + " refs/heads/chief/x\x00 report-status"), // it has no end
		line("push-cert\x00 report-status") + "0000",
		line(zero+" "+one+" refs/heads/chief/x") + line("shallow "+one) + "0000",
		line(zero+" "+one+" refs/heads/chief/x") + line(zero+" "+one+" refs/heads/chief/y\x00 refs/heads/trunk") + "0000"} {
		if status, answer := f.request(http.MethodPost, "/v1/git/acme/web.git/git-receive-pack", token, body); status != http.StatusForbidden {
			t.Errorf("%q: %d %s", body, status, answer)
		}
	}
	for _, ref := range []string{"refs/heads/trunk", "refs/heads/chief/../trunk", "refs/heads/chief/", "refs/heads/chief/-x", "refs/heads/chiefs/x", "refs/tags/chief/x"} {
		body := line("shallow "+one) + line(zero+" "+one+" refs/heads/chief/x\x00 report-status") + line(zero+" "+one+" "+ref) + "0000PACK"
		if status, answer := f.request(http.MethodPost, "/v1/git/acme/web.git/git-receive-pack", token, body); status != http.StatusOK || !strings.Contains(answer, "ng "+ref+" the Hub") {
			t.Errorf("%s: %d %s", ref, status, answer)
		}
	}
	if asked != 0 {
		t.Errorf("asked for access %d times", asked)
	}
	// Nothing to change is how git asks whether its password is good.
	if status, _ := f.request(http.MethodPost, "/v1/git/acme/web.git/git-receive-pack", token, "0000"); status != http.StatusBadGateway || asked != 1 {
		t.Errorf("%d, asked %d times", status, asked)
	}
}
