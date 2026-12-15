package github_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/github"
	"github.com/bketelsen/constellation/internal/hub/delivery"
)

const repo = "acme/web"

func TestTokens(t *testing.T) {
	s, app := newServer(t)
	s.graph = func(string, obj) any { return repository(obj{"ref": nil}) }
	head := func() error {
		_, err := app.Head(ctx, repo, "b")
		return err
	}
	for range 3 {
		if err := head(); err != nil {
			t.Fatal(err)
		}
	}
	if s.tokens != 1 {
		t.Errorf("%d tokens for three questions", s.tokens)
	}
	s.clock.Advance(56 * time.Minute)
	if err := head(); err != nil || s.tokens != 2 {
		t.Errorf("%d tokens shortly before the first one ends: %v", s.tokens, err)
	}
	s.dead = "token-2"
	if err := head(); err != nil || s.tokens != 3 {
		t.Errorf("%d tokens after one was revoked: %v", s.tokens, err)
	}
	s.graph = func(string, obj) any { return answer{401, nil, obj{"message": "Bad credentials"}} }
	if err := head(); err == nil || s.tokens != 4 {
		t.Errorf("%d tokens when GitHub takes none: %v", s.tokens, err)
	}
	if _, err := app.Head(ctx, "acme/other", "b"); err == nil || !strings.Contains(err.Error(), "not installed on acme/other") {
		t.Errorf("without an installation: %v", err)
	}
	for _, bad := range []string{"", "acme", "acme/web/x", "acme/..", "acme/web?x", "../web", "acme/we b"} {
		if _, err := app.Head(ctx, bad, "b"); err == nil {
			t.Errorf("%q is taken as a repository", bad)
		}
	}
}

// Nothing that goes wrong shows a secret.
func TestErrorsShowNoSecret(t *testing.T) {
	s, app := newServer(t)
	s.answers["GET /repos/acme/web/compare/main...b"] = answer{500, nil, "<html>"}
	_, err := app.Diff(ctx, repo, "main", "b")
	if err == nil || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "token") {
		t.Errorf("error %v", err)
	}
	_, err = github.New(7, []byte("-----BEGIN RSA PRIVATE KEY-----\nc2VjcmV0\n-----END RSA PRIVATE KEY-----\n"), "", clock.Real{})
	if err == nil || strings.Contains(err.Error(), "c2Vj") {
		t.Errorf("error %v", err)
	}
}

func TestReadKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, keyPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := github.ReadKey(path); err != nil || string(got) != string(keyPEM()) {
		t.Errorf("cannot read it: %v", err)
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o644} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := github.ReadKey(path); err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("mode %o: %v", mode, err)
		}
	}
}

func TestRateLimit(t *testing.T) {
	for name, a := range map[string]answer{
		"asked to wait": {403, map[string]string{"Retry-After": "120"}, obj{"message": "You have exceeded a secondary rate limit"}},
		"used up":       {200, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": fmt.Sprint(time.Date(2026, 12, 15, 12, 2, 0, 0, time.UTC).Unix())}, obj{"total_commits": 0}},
		"no time":       {429, nil, obj{"message": "Too many"}},
	} {
		s, app := newServer(t)
		const path = "GET /repos/acme/web/compare/main...b"
		s.answers[path] = a
		app.Diff(ctx, repo, "main", "b") //nolint:errcheck // the next one counts
		if _, err := app.Diff(ctx, repo, "main", "b"); err == nil || !strings.Contains(err.Error(), "no more requests") || s.count(path) != 1 {
			t.Errorf("%s: asked %d times, then %v", name, s.count(path), err)
		}
		s.clock.Advance(2 * time.Minute)
		s.answers[path] = obj{"total_commits": 0}
		if _, err := app.Diff(ctx, repo, "main", "b"); err != nil {
			t.Errorf("%s: after the wait: %v", name, err)
		}
	}
}

func TestHead(t *testing.T) {
	s, app := newServer(t)
	s.graph = func(_ string, vars obj) any {
		if vars["ref"] == "refs/heads/b" {
			return repository(obj{"ref": obj{"target": obj{"oid": sha}}})
		}
		return repository(obj{"ref": nil})
	}
	if got, err := app.Head(ctx, repo, "b"); err != nil || got != sha {
		t.Errorf("head %s, %v", got, err)
	}
	if got, err := app.Head(ctx, repo, "none"); err != nil || got != "" {
		t.Errorf("head %s, %v", got, err)
	}
	// A repository out of reach is no missing branch.
	for _, a := range []any{obj{"data": obj{"repository": nil}}, obj{"data": obj{"repository": obj{"ref": nil}}, "errors": []obj{{"message": "timeout"}}}} {
		s.graph = func(string, obj) any { return a }
		if _, err := app.Head(ctx, repo, "b"); err == nil {
			t.Errorf("%v counts as no branch", a)
		}
	}
}

func names(list ...string) obj {
	nodes := []obj{}
	for _, n := range list {
		nodes = append(nodes, obj{"name": n})
	}
	return obj{"nodes": nodes}
}

func person(login string) obj { return obj{"__typename": "User", "login": login} }
func robot(login string) obj  { return obj{"__typename": "Bot", "login": login} }

func TestPull(t *testing.T) {
	s, app := newServer(t)
	taken := obj{"nodes": []obj{{"label": obj{"name": "ready-for-human"}, "actor": person("ann")}, {"label": obj{"name": "Ready-For-Human"}, "actor": robot("github-actions")}, {"label": obj{"name": "other"}, "actor": person("bob")}}}
	open := obj{"id": "P", "number": 4, "state": "OPEN", "title": "t", "body": "b", "headRefOid": sha, "baseRefName": "main", "labels": names("x"), "timelineItems": taken}
	fork := obj{"number": 9, "state": "OPEN", "isCrossRepository": true}
	closed := obj{"number": 5, "state": "CLOSED", "labels": names("ready-for-human"), "timelineItems": taken}
	list := func(p ...obj) any { return repository(obj{"pullRequests": obj{"nodes": p}}) }

	s.graph = func(string, obj) any { return list(fork, closed, open) }
	got, err := app.Pull(ctx, repo, "b", 0)
	want := delivery.Pull{Number: 4, State: delivery.PullOpen, Head: sha, Base: "main", Title: "t", Body: "b", HiddenBy: "github-actions[bot]"}
	if err != nil || got == nil || *got != want {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
	s.graph = func(string, obj) any { return list(fork, closed) }
	if got, err = app.Pull(ctx, repo, "b", 0); err != nil || got == nil || got.Number != 5 || got.State != delivery.PullClosed || !got.Ready || got.HiddenBy != "" {
		t.Errorf("got %+v, %v, want the closed one", got, err)
	}
	s.graph = func(string, obj) any { return list(fork) }
	if got, err = app.Pull(ctx, repo, "b", 0); err != nil || got != nil {
		t.Errorf("got %+v, %v from a fork", got, err)
	}
	s.graph = func(_ string, vars obj) any {
		if vars["number"] != 4.0 {
			return repository(obj{"pullRequest": nil})
		}
		return repository(obj{"pullRequest": obj{"number": 4, "state": "MERGED"}})
	}
	if got, err = app.Pull(ctx, repo, "b", 4); err != nil || got.State != delivery.PullMerged {
		t.Errorf("got %+v, %v", got, err)
	}
	if got, err = app.Pull(ctx, repo, "b", 5); err == nil {
		t.Errorf("got %+v for a number that is not there", got)
	}
}

func TestOpenAndDescribe(t *testing.T) {
	s, app := newServer(t)
	s.answers["POST /repos/acme/web/pulls"] = func(_ map[string][]string, in map[string]any) answer {
		if in["draft"] != true || in["head"] != "b" || in["base"] != "main" {
			return answer{422, nil, obj{"message": "Validation Failed", "errors": []obj{{"message": "A pull request already exists"}}}}
		}
		return answer{201, nil, obj{"number": 4, "title": in["title"], "body": in["body"], "head": obj{"sha": sha}, "base": obj{"ref": "main"}}}
	}
	got, err := app.OpenPull(ctx, repo, delivery.NewPull{Branch: "b", Base: "main", Title: "t", Body: "x"})
	if err != nil || *got != (delivery.Pull{Number: 4, State: delivery.PullOpen, Head: sha, Base: "main", Title: "t", Body: "x"}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err = app.OpenPull(ctx, repo, delivery.NewPull{Branch: "c", Base: "main"}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("error %v does not say why", err)
	}
	changed := false
	s.answers["PATCH /repos/acme/web/pulls/4"] = func(_ map[string][]string, in map[string]any) answer {
		changed = in["title"] == "new" && in["body"] == "text"
		return answer{200, nil, obj{}}
	}
	if err := app.DescribePull(ctx, repo, 4, "new", "text"); err != nil || !changed {
		t.Errorf("changed %t, %v", changed, err)
	}
}

// The label is on a pull request only while it is at the commit that passed.
func TestShowReady(t *testing.T) {
	for _, pushed := range []string{"never", "before", "meanwhile"} {
		s, app := newServer(t)
		head, draft, labels := sha, true, names("x")
		if pushed == "before" {
			head = strings.Repeat("a", 40)
		}
		s.graph = func(query string, vars obj) any {
			if strings.Contains(query, "markPullRequestReadyForReview") && vars["id"] == "P" {
				draft = false
				return obj{"data": obj{}}
			}
			return repository(obj{"pullRequest": obj{"id": "P", "number": 4, "state": "OPEN", "isDraft": draft, "headRefOid": head, "labels": labels}})
		}
		s.answers["POST /repos/acme/web/issues/4/labels"] = func(_ map[string][]string, in map[string]any) answer {
			if fmt.Sprint(in["labels"]) == "[ready-for-human]" {
				labels = names("x", "ready-for-human")
			}
			if pushed == "meanwhile" {
				head = strings.Repeat("a", 40)
			}
			return answer{200, nil, []obj{}}
		}
		s.answers["DELETE /repos/acme/web/issues/4/labels/ready-for-human"] = func(map[string][]string, map[string]any) answer {
			labels = names("x")
			return answer{200, nil, []obj{}}
		}
		err := app.ShowReady(ctx, repo, 4, sha)
		shown := len(labels["nodes"].([]obj)) == 2
		if want := pushed == "never"; (err == nil) != want || shown != want || draft != (pushed == "before") {
			t.Errorf("pushed %s: label %t, draft %t, error %v", pushed, shown, draft, err)
		}
	}
}

func TestHideReady(t *testing.T) {
	s, app := newServer(t)
	// 404: it has no such label.
	s.answers["GET /repos/acme/web/issues/4/labels"] = []obj{{"name": "x"}}
	if err := app.HideReady(ctx, repo, 4); err != nil {
		t.Errorf("without the label: %v", err)
	}
	// 404: it is out of reach, so nobody knows.
	s.answers["GET /repos/acme/web/issues/4/labels"] = []obj{{"name": "ready-for-human"}}
	if err := app.HideReady(ctx, repo, 4); err == nil {
		t.Error("the label is still there")
	}
	delete(s.answers, "GET /repos/acme/web/issues/4/labels")
	if err := app.HideReady(ctx, repo, 4); err == nil {
		t.Error("the pull request is out of reach")
	}
}

func TestDiff(t *testing.T) {
	s, app := newServer(t)
	files := []obj{{"filename": "new.go", "previous_filename": "old.go", "additions": 2, "deletions": 1}}
	total := 101
	s.answers["GET /repos/acme/web/compare/release/1...b"] = func(url map[string][]string, _ map[string]any) answer {
		n, commits := 100, []obj{}
		if url["page"][0] == "2" {
			n, files = 1, []obj{{"filename": "again.go"}}
		}
		for i := range n {
			commits = append(commits, obj{"sha": fmt.Sprint(url["page"][0], "-", i), "commit": obj{"message": "fix: x"}})
		}
		return answer{200, nil, obj{"total_commits": total, "commits": commits, "files": files}}
	}
	d, err := app.Diff(ctx, repo, "release/1", "b")
	if err != nil || len(d.Commits) != 101 || d.Commits[100].SHA != "2-0" || !slices.Equal(d.Files, []delivery.File{{Path: "new.go", Additions: 2, Removed: 1}, {Path: "old.go"}}) {
		t.Errorf("%d commits, files %v, %v", len(d.Commits), d.Files, err)
	}
	files = slices.Repeat([]obj{{"filename": "f"}}, 300)
	if _, err := app.Diff(ctx, repo, "release/1", "b"); err == nil {
		t.Error("a list that GitHub cut off passes as the whole change")
	}
}

func TestLabelled(t *testing.T) {
	s, app := newServer(t)
	at := func(minute int) time.Time { return time.Date(2026, 12, 15, 11, minute, 0, 0, time.UTC) }
	set := func(id string, minute int, who obj) obj {
		return obj{"__typename": "LabeledEvent", "id": id, "createdAt": at(minute), "label": obj{"name": "Ready-For-Agent"}, "actor": who}
	}
	other := obj{"__typename": "LabeledEvent", "id": "x", "createdAt": at(50), "label": obj{"name": "bug"}, "actor": person("bob")}
	renamed := func(minute int, who obj) obj {
		return obj{"__typename": "RenamedTitleEvent", "createdAt": at(minute), "actor": who}
	}
	issue := func(n int, edited any, editor any, events ...obj) obj {
		return obj{"number": n, "title": "t", "body": "b", "lastEditedAt": edited, "editor": editor, "timelineItems": obj{"nodes": events}}
	}
	all := []obj{
		issue(1, nil, nil, set("a", 1, person("bob")), set("b", 10, person("Ann")), other),
		issue(2, at(9), person("bob"), renamed(9, person("bob")), set("c", 10, person("ann"))),
		issue(3, at(10), person("bob"), set("d", 10, person("ann"))), // in the same second
		issue(4, at(12), person("ann"), set("e", 10, person("ann"))),
		issue(5, nil, nil, set("f", 10, person("ann")), renamed(11, person("bob")), renamed(12, person("ann"))),
		issue(6, nil, nil, set("g", 10, robot("ann"))),
		issue(7, at(12), nil, set("h", 10, person("ann"))),
		issue(8, nil, nil, other),
		issue(9, at(12), robot("ann"), set("i", 10, person("ann"))),
	}
	s.graph = func(_ string, vars obj) any {
		page := all[:5]
		if vars["after"] != nil {
			page = all[5:]
		}
		return repository(obj{"issues": obj{"pageInfo": obj{"hasNextPage": vars["after"] == nil, "endCursor": "5"}, "nodes": page}})
	}
	got, err := app.Labelled(ctx, repo, "ready-for-agent")
	if err != nil {
		t.Fatal(err)
	}
	want := []delivery.Issue{
		{Number: 1, Key: "github:b", By: "Ann"},
		{Number: 2, Key: "github:c", By: "ann"},
		{Number: 3, Key: "github:d", By: "ann", ChangedBy: "bob"},
		{Number: 4, Key: "github:e", By: "ann"},
		{Number: 5, Key: "github:f", By: "ann", ChangedBy: "bob"},
		{Number: 6, Key: "github:g", By: "ann[bot]"},
		{Number: 7, Key: "github:h", By: "ann", ChangedBy: "a deleted account"},
		{Number: 9, Key: "github:i", By: "ann", ChangedBy: "ann[bot]"},
	}
	for i := range want {
		want[i].Title, want[i].Body = "t", "b"
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestRefuse(t *testing.T) {
	s, app := newServer(t)
	said := ""
	s.answers["POST /repos/acme/web/issues/4/comments"] = func(_ map[string][]string, in map[string]any) answer {
		said, _ = in["body"].(string)
		return answer{201, nil, obj{}}
	}
	if err := app.Refuse(ctx, repo, 4, "ready-for-agent", "why"); err == nil || said != "" {
		t.Errorf("the label stays and the comment is %q: %v", said, err)
	}
	s.answers["DELETE /repos/acme/web/issues/4/labels/ready-for-agent"] = []obj{}
	if err := app.Refuse(ctx, repo, 4, "ready-for-agent", "why"); err != nil || said != "why" {
		t.Errorf("comment %q, %v", said, err)
	}
}

type ciWorld struct {
	runs, checks, statuses []obj
}

func (c ciWorld) on(s *server) {
	s.answers["GET /repos/acme/web/actions/runs"] = obj{"total_count": len(c.runs), "workflow_runs": c.runs}
	s.answers["GET /repos/acme/web/commits/"+sha+"/check-runs"] = obj{"total_count": len(c.checks), "check_runs": c.checks}
	s.answers["GET /repos/acme/web/commits/"+sha+"/status"] = obj{"total_count": len(c.statuses), "statuses": c.statuses}
}

func TestCI(t *testing.T) {
	old, now := time.Date(2026, 12, 15, 11, 50, 0, 0, time.UTC), time.Date(2026, 12, 15, 11, 59, 30, 0, time.UTC)
	run := func(id, workflow int, status, conclusion string, more ...string) obj {
		r := obj{"id": id, "workflow_id": workflow, "name": "Tests", "path": ".github/workflows/ci.yml", "event": "pull_request", "status": status, "conclusion": conclusion, "created_at": old, "html_url": "https://run"}
		for i := 0; i < len(more); i += 2 {
			r[more[i]] = more[i+1]
		}
		return r
	}
	check := func(app, status, conclusion string) obj {
		return obj{"name": "lint", "app": obj{"slug": app}, "status": status, "conclusion": conclusion, "started_at": old, "output": obj{"title": "two errors", "summary": "here"}}
	}
	state := func(s string) obj {
		return obj{"context": "deploy", "state": s, "description": "no space", "created_at": old}
	}
	passed := run(1, 1, "completed", "success")
	for name, c := range map[string]struct {
		ciWorld
		pending bool
		failed  string // a part of the only finding
	}{
		"nothing":                        {pending: true},
		"all passed":                     {ciWorld: ciWorld{[]obj{passed}, []obj{check("other", "completed", "neutral")}, []obj{state("success")}}},
		"one that has only begun":        {ciWorld: ciWorld{runs: []obj{run(1, 1, "completed", "success", "created_at", now.Format(time.RFC3339))}}, pending: true},
		"one runs":                       {ciWorld: ciWorld{runs: []obj{passed, run(2, 2, "queued", "")}}, pending: true},
		"one needs an approval":          {ciWorld: ciWorld{runs: []obj{passed, run(2, 2, "waiting", "")}}, pending: true},
		"another app runs":               {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{check("other", "in_progress", "")}}, pending: true},
		"a status is pending":            {ciWorld: ciWorld{runs: []obj{passed}, statuses: []obj{state("pending")}}, pending: true},
		"one failed and one still runs":  {ciWorld: ciWorld{runs: []obj{run(1, 1, "completed", "failure"), run(2, 2, "queued", "")}}, pending: true},
		"a job failed":                   {ciWorld: ciWorld{runs: []obj{run(3, 1, "completed", "failure")}}, failed: "CI: Tests / unit|CI ended with failure: https://job\n\n##[group]Run tests\nrunning\nwant 1, got 2\n##[error]exit 1"},
		"a workflow that did not start":  {ciWorld: ciWorld{runs: []obj{passed, run(2, 2, "completed", "startup_failure")}}, failed: "CI: Tests|CI ended with startup failure"},
		"cancelled":                      {ciWorld: ciWorld{runs: []obj{run(2, 2, "completed", "cancelled")}}, failed: "cancelled"},
		"cancelled for a newer one":      {ciWorld: ciWorld{runs: []obj{run(5, 1, "completed", "success"), run(2, 1, "completed", "cancelled")}}},
		"another event failed":           {ciWorld: ciWorld{runs: []obj{run(5, 1, "completed", "success"), run(2, 1, "completed", "cancelled", "event", "push")}}, failed: "cancelled"},
		"triage does not count":          {ciWorld: ciWorld{runs: []obj{passed, run(2, 2, "completed", "startup_failure", "path", ".github/workflows/risk-paths.yml@main")}}},
		"only triage":                    {ciWorld: ciWorld{runs: []obj{run(2, 2, "completed", "success", "path", ".github/workflows/risk-paths.yml")}}, pending: true},
		"another app failed":             {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{check("other", "completed", "timed_out")}}, failed: "CI: lint|CI ended with timed out\n\ntwo errors\nhere"},
		"the checks of a run count once": {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{check("github-actions", "completed", "cancelled")}}},
		"a status failed":                {ciWorld: ciWorld{statuses: []obj{state("error")}}, failed: "CI: deploy|CI ended with error\n\nno space"},
	} {
		t.Run(name, func(t *testing.T) {
			s, app := newServer(t)
			c.on(s)
			s.answers["GET /repos/acme/web/actions/runs/3/jobs"] = obj{"total_count": 2, "jobs": []obj{{"id": 8, "name": "build", "conclusion": "success"}, {"id": 9, "name": "unit", "conclusion": "failure", "html_url": "https://job"}}}
			s.answers["GET /repos/acme/web/actions/runs/2/jobs"] = obj{"total_count": 0}
			s.answers["GET /repos/acme/web/actions/jobs/9/logs"] = answer{302, map[string]string{"Location": s.url + "/storage/log"}, ""}
			s.answers["GET /storage/log"] = answer{200, nil, "\ufeff2026-12-15T11:50:00.1234567Z ##[group]Run setup\r\n2026-12-15T11:50:00.2Z ##[group]Run tests\r\n2026-12-15T11:50:00.3Z \x1b[36;1mrunning\x1b[0m\r\n2026-12-15T11:50:01.1Z want 1, got 2\r\n2026-12-15T11:50:01.2Z ##[error]exit 1\r\n2026-12-15T11:50:02.1Z cleaning up\r\n"}
			got, err := app.CI(ctx, repo, sha)
			if err != nil || got.Pending != c.pending {
				t.Fatalf("pending %t, %v", got.Pending, err)
			}
			title, detail, both := strings.Cut(c.failed, "|")
			switch {
			case c.failed == "" && len(got.Failed) > 0, c.failed != "" && len(got.Failed) != 1:
				t.Errorf("findings %+v", got.Failed)
			case both && (got.Failed[0].Title != title || !strings.HasPrefix(got.Failed[0].Detail, detail)), !both && c.failed != "" && !strings.Contains(got.Failed[0].Detail, c.failed):
				t.Errorf("finding %+v", got.Failed[0])
			}
		})
	}
}

// What cannot be read is no result.
func TestCIOutOfReach(t *testing.T) {
	for _, missing := range []string{"GET /repos/acme/web/actions/runs", "GET /repos/acme/web/commits/" + sha + "/check-runs", "GET /repos/acme/web/commits/" + sha + "/status"} {
		s, app := newServer(t)
		ciWorld{runs: []obj{{"id": 1, "status": "completed", "conclusion": "success", "created_at": "2026-12-15T11:00:00Z"}}}.on(s)
		s.answers[missing] = answer{http.StatusForbidden, nil, obj{"message": "Resource not accessible by integration"}}
		if got, err := app.CI(ctx, repo, sha); err == nil {
			t.Errorf("without %s: %+v", missing, got)
		}
	}
	// GitHub says that there are more than it lists.
	s, app := newServer(t)
	ciWorld{}.on(s)
	s.answers["GET /repos/acme/web/actions/runs"] = obj{"total_count": 3}
	if got, err := app.CI(ctx, repo, sha); err == nil {
		t.Errorf("with a cut list: %+v", got)
	}
}

func TestALongLogIsCut(t *testing.T) {
	s, app := newServer(t)
	ciWorld{runs: []obj{{"id": 3, "name": "Tests", "status": "completed", "conclusion": "failure", "created_at": "2026-12-15T11:00:00Z"}}}.on(s)
	s.answers["GET /repos/acme/web/actions/runs/3/jobs"] = obj{"total_count": 2, "jobs": []obj{{"id": 9, "name": "a", "conclusion": "failure"}, {"id": 10, "name": "b", "conclusion": "failure"}}}
	s.answers["GET /repos/acme/web/actions/jobs/9/logs"] = answer{302, map[string]string{"Location": s.url + "/storage/log"}, ""}
	s.answers["GET /storage/log"] = answer{200, nil, strings.Repeat("é line\n", 5000) + "##[error]the end"}
	got, err := app.CI(ctx, repo, sha)
	if err != nil || len(got.Failed) != 2 {
		t.Fatalf("%d findings, %v", len(got.Failed), err)
	}
	if d := got.Failed[0].Detail; len(d) > 7000 || !strings.HasSuffix(d, "##[error]the end") {
		t.Errorf("%d bytes, the end is %q", len(d), d[max(0, len(d)-40):])
	}
	if d := got.Failed[1].Detail; d != "CI ended with failure" { // its log is gone
		t.Errorf("detail %q", d)
	}
}
