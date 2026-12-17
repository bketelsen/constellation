package github_test

import (
	"cmp"
	"errors"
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
	s.answers["PATCH /repos/acme/web/pulls/4"] = answer{500, nil, "<html>"}
	err := app.DescribePull(ctx, repo, 4, "t", "b")
	if err == nil || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "token") {
		t.Errorf("error %v", err)
	}
	_, err = github.New(7, []byte("-----BEGIN RSA PRIVATE KEY-----\nc2VjcmV0\n-----END RSA PRIVATE KEY-----\n"), github.Owner{Login: "ann", ID: 1}, "", clock.Real{})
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
		"asked to wait":        {403, map[string]string{"Retry-After": "120"}, obj{"message": "You have exceeded a secondary rate limit"}},
		"used up":              {200, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": fmt.Sprint(time.Date(2026, 12, 15, 12, 2, 0, 0, time.UTC).Unix())}, obj{}},
		"asked without a time": {403, nil, obj{"message": "You have exceeded a secondary rate limit."}},
		"no time":              {429, nil, obj{"message": "Too many"}},
	} {
		s, app := newServer(t)
		const path = "PATCH /repos/acme/web/pulls/4"
		s.answers[path] = a
		app.DescribePull(ctx, repo, 4, "t", "b") //nolint:errcheck // the next one counts
		if err := app.DescribePull(ctx, repo, 4, "t", "b"); err == nil || !strings.Contains(err.Error(), "no more requests") || s.count(path) != 1 {
			t.Errorf("%s: asked %d times, then %v", name, s.count(path), err)
		}
		s.clock.Advance(2 * time.Minute)
		s.answers[path] = obj{}
		if err := app.DescribePull(ctx, repo, 4, "t", "b"); err != nil {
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

func TestPrivate(t *testing.T) {
	s, app := newServer(t)
	for _, want := range []bool{true, false} {
		s.graph = func(string, obj) any { return repository(obj{"isPrivate": want}) }
		if got, err := app.Private(ctx, repo); err != nil || got != want {
			t.Errorf("private %t, %v", got, err)
		}
	}
	// One out of reach is not public.
	s.graph = func(string, obj) any { return obj{"data": obj{"repository": nil}} }
	if _, err := app.Private(ctx, repo); err == nil {
		t.Error("a repository that GitHub does not show counts as public")
	}
}

func names(list ...string) obj {
	nodes := []obj{}
	for _, n := range list {
		nodes = append(nodes, obj{"name": n})
	}
	return obj{"nodes": nodes}
}

// person has the id 1 only as ann, who is the owner. Renamed, the owner keeps it.
func person(login string) obj {
	id := 2
	if strings.EqualFold(login, "ann") || login == "ann-new" {
		id = 1
	}
	return obj{"__typename": "User", "login": login, "databaseId": id}
}
func robot(login string) obj { return obj{"__typename": "Bot", "login": login} }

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
	// So many labels went since then that nobody can say who it was.
	many := obj{"nodes": slices.Repeat([]obj{{"label": obj{"name": "other"}, "actor": person("bob")}}, 100)}
	s.graph = func(string, obj) any { return list(obj{"number": 4, "state": "OPEN", "timelineItems": many}) }
	if got, err = app.Pull(ctx, repo, "b", 0); err != nil || got.HiddenBy != "somebody" {
		t.Errorf("got %+v, %v", got, err)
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
	if err != nil || *got != (delivery.Pull{Number: 4, State: delivery.PullOpen, Head: sha, Base: "main", Title: "t", Body: "x", Draft: true}) {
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
		head, labels := sha, names("x")
		if pushed == "before" {
			head = strings.Repeat("a", 40)
		}
		s.graph = func(string, obj) any {
			return repository(obj{"pullRequest": obj{"id": "P", "number": 4, "state": "OPEN", "headRefOid": head, "labels": labels}})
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
		if want := pushed == "never"; (err == nil) != want || shown != want {
			t.Errorf("pushed %s: label %t, error %v", pushed, shown, err)
		}
	}
}

func TestEndDraft(t *testing.T) {
	s, app := newServer(t)
	draft, ended := true, 0
	s.graph = func(query string, vars obj) any {
		if strings.Contains(query, "markPullRequestReadyForReview") && vars["id"] == "P" {
			draft = false
			ended++
			return obj{"data": obj{}}
		}
		return repository(obj{"pullRequest": obj{"id": "P", "number": 4, "isDraft": draft}})
	}
	for range 2 {
		if err := app.EndDraft(ctx, repo, 4); err != nil || ended != 1 {
			t.Errorf("ended %d times, %v", ended, err)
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
	base := strings.Repeat("b", 40)
	s.graph = func(_ string, vars obj) any {
		if vars["ref"] != "refs/heads/release/1" {
			return repository(obj{"ref": nil})
		}
		return repository(obj{"ref": obj{"target": obj{"oid": base}}})
	}
	files, total, last := []obj{{"filename": "new.go", "previous_filename": "old.go", "additions": 2, "deletions": 1}}, 101, sha
	s.answers["GET /repos/acme/web/compare/"+base+"..."+sha] = func(url map[string][]string, _ map[string]any) answer {
		n, commits, listed := 100, []obj{}, files
		if url["page"][0] == "2" {
			n, listed = total-100, []obj{{"filename": "again.go"}}
		}
		for i := range n {
			commits = append(commits, obj{"sha": fmt.Sprint(url["page"][0], "-", i), "commit": obj{"message": "fix: x"}})
		}
		if url["page"][0] == "2" && n > 0 {
			commits[n-1]["sha"] = last
		}
		return answer{200, nil, obj{"total_commits": total, "commits": commits, "files": listed}}
	}
	list := "GET /repos/acme/web/contents/.github/risk-paths.json"
	d, err := app.Diff(ctx, repo, "release/1", sha)
	if err != nil || d.RiskPaths != nil || len(d.Commits) != 101 || d.Commits[100].SHA != sha || !slices.Equal(d.Files, []delivery.File{{Path: "new.go", Additions: 2, Removed: 1}, {Path: "old.go"}}) {
		t.Errorf("%d commits, files %v, %v", len(d.Commits), d.Files, err)
	}
	for name, tc := range map[string]struct {
		file obj
		want string
	}{
		"a file":     {obj{"type": "file", "encoding": "base64", "content": "eyJh\nIjox\nfQ==\n"}, `{"a":1}`},
		"empty":      {obj{"type": "file", "encoding": "base64", "content": ""}, ""},
		"a link":     {obj{"type": "symlink", "target": "x"}, "error"},
		"over 1 MB":  {obj{"type": "file", "encoding": "none", "content": ""}, "error"},
		"not base64": {obj{"type": "file", "encoding": "base64", "content": "?"}, "error"},
	} {
		s.answers[list] = func(url map[string][]string, _ map[string]any) answer {
			if url["ref"][0] != base { // the list of the change itself would make it less strict
				return answer{500, nil, nil}
			}
			return answer{200, nil, tc.file}
		}
		d, err := app.Diff(ctx, repo, "release/1", sha)
		if tc.want == "error" {
			if err == nil {
				t.Errorf("%s passes as the list %q", name, d.RiskPaths)
			}
		} else if err != nil || d.RiskPaths == nil || string(d.RiskPaths) != tc.want {
			t.Errorf("%s: %q, %v", name, d.RiskPaths, err)
		}
	}
	s.answers[list] = answer{500, nil, nil}
	if _, err := app.Diff(ctx, repo, "release/1", sha); err == nil {
		t.Error("a list that cannot be read passes as none")
	}
	delete(s.answers, list)
	last = "another"
	if _, err := app.Diff(ctx, repo, "release/1", sha); err == nil {
		t.Error("a list without the commit itself passes as the whole change")
	}
	last, files = sha, slices.Repeat([]obj{{"filename": "f"}}, 300)
	if _, err := app.Diff(ctx, repo, "release/1", sha); err == nil {
		t.Error("a list that GitHub cut off passes as the whole change")
	}
	if _, err := app.Diff(ctx, repo, "gone", sha); err == nil || !strings.Contains(err.Error(), "no branch gone") {
		t.Errorf("without a base: %v", err)
	}
}

func TestLabelled(t *testing.T) {
	s, app := newServer(t)
	at := func(minute int) time.Time { return time.Date(2026, 12, 15, 11, minute, 0, 0, time.UTC) }
	set := func(id string, minute int, who obj) obj {
		return obj{"__typename": "LabeledEvent", "id": id, "createdAt": at(minute), "label": obj{"name": "Ready-For-Agent"}, "actor": who}
	}
	other := obj{"__typename": "LabeledEvent", "id": "x", "createdAt": at(50), "label": obj{"name": "bug"}, "actor": person("bob")}
	event := func(kind string, minute int, who obj) obj {
		return obj{"__typename": kind, "createdAt": at(minute), "actor": who}
	}
	renamed := func(minute int, who obj) obj { return event("RenamedTitleEvent", minute, who) }
	thief := obj{"__typename": "User", "login": "ann", "databaseId": 3}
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
		issue(10, nil, nil, set("j", 10, thief)),
		issue(11, nil, nil, set("k", 10, person("ann-new"))),
		issue(12, nil, nil, set("l", 10, person("ann")), event("TransferredEvent", 10, person("ann"))),
		issue(13, nil, nil, set("m", 10, person("ann")), event("ReopenedEvent", 11, person("bob"))),
		issue(14, nil, nil, set("n", 10, person("ann")), event("ReopenedEvent", 11, person("ann"))),
		issue(15, nil, nil, event("TransferredEvent", 9, person("bob")), event("ReopenedEvent", 9, person("bob")), set("o", 10, person("ann"))),
	}
	for n, labels := range map[int]obj{1: names("bug", "Level:L2", "level:l1", "level:L4"), 2: names("risk:high", "level:L3"), 3: names("level:L4"), 4: names("level:L5", "L1")} {
		all[n-1]["labels"] = labels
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
		{Number: 1, Key: "github:b", By: "ann", Level: "L1"},
		{Number: 2, Key: "github:c", By: "ann", Level: "L2"},
		{Number: 3, Key: "github:d", By: "ann", ChangedBy: "bob", Level: "L4"},
		{Number: 4, Key: "github:e", By: "ann", ChangedBy: "ann"}, // it can hide an edit by somebody else
		{Number: 5, Key: "github:f", By: "ann", ChangedBy: "ann"},
		{Number: 6, Key: "github:g", By: "ann[bot]"},
		{Number: 7, Key: "github:h", By: "ann", ChangedBy: "a deleted account"},
		{Number: 9, Key: "github:i", By: "ann", ChangedBy: "ann[bot]"},
		{Number: 10, Key: "github:j", By: "ann (another account, 3)"},
		{Number: 11, Key: "github:k", By: "ann"},
		{Number: 12, Key: "github:l", By: "ann", ChangedBy: "ann"},
		{Number: 13, Key: "github:m", By: "ann", ChangedBy: "bob"},
		{Number: 14, Key: "github:n", By: "ann"},
		{Number: 15, Key: "github:o", By: "ann"},
	}
	for i := range want {
		want[i].Title, want[i].Body = "t", "b"
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestOpenIssues(t *testing.T) {
	s, app := newServer(t)
	at := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
	seven := obj{"number": 7, "title": "t", "body": "b", "state": "OPEN", "createdAt": at, "author": person("bob"), "editor": person("eve"), "labels": names("level:L3", "risk:high")}
	s.graph = func(_ string, vars obj) any {
		switch vars["number"] {
		case nil:
			return repository(obj{"issues": obj{"pageInfo": obj{"hasNextPage": true}, "nodes": []obj{{"number": 7, "title": "t", "createdAt": at}}}})
		case 7.0:
			return repository(obj{"issue": seven})
		case 8.0:
			return repository(obj{"issue": obj{"number": 8, "state": "CLOSED"}})
		case 9.0:
			return obj{"errors": []obj{{"type": "NOT_FOUND", "message": "Could not resolve to an Issue with the number of 9."}}}
		}
		return obj{"errors": []obj{{"type": "FORBIDDEN", "message": "no"}}}
	}
	issues, more, err := app.OpenIssues(ctx, repo)
	if err != nil || !more || len(issues) != 1 || issues[0].Number != 7 || issues[0].Title != "t" || !issues[0].CreatedAt.Equal(at) {
		t.Errorf("%+v, %v, %v", issues, more, err)
	}
	got, err := app.OpenIssue(ctx, repo, 7)
	if want := (delivery.OpenIssue{Number: 7, Title: "t", Body: "b", By: "bob", EditedBy: "eve", CreatedAt: at, Level: "L2"}); err != nil || got != want {
		t.Errorf("%+v, %v", got, err)
	}
	for _, n := range []int{8, 9} {
		if _, err := app.OpenIssue(ctx, repo, n); !errors.Is(err, delivery.ErrNoIssue) {
			t.Errorf("issue %d: %v", n, err)
		}
	}
	if _, err := app.OpenIssue(ctx, repo, 10); err == nil || errors.Is(err, delivery.ErrNoIssue) {
		t.Errorf("an error of GitHub: %v", err)
	}
}

// A look gets the texts, with who wrote and changed them, and what fails on the base branch.
func TestWhatALookReads(t *testing.T) {
	s, app := newServer(t)
	var ref any
	s.graph = func(_ string, vars obj) any {
		if vars["ref"] == nil {
			return repository(obj{"issues": obj{"pageInfo": obj{"hasNextPage": false}, "nodes": []obj{{"number": 7, "title": "t", "body": "b", "author": person("bob"), "viewerDidAuthor": true, "editor": person("eve")}}}})
		}
		if vars["ref"] != "refs/heads/main" {
			t.Errorf("it asks for %v", vars["ref"])
		}
		return repository(obj{"ref": ref})
	}
	issues, more, err := app.IssuesToRead(ctx, repo)
	if want := (delivery.OpenIssue{Number: 7, Title: "t", Body: "b", By: "bob", EditedBy: "eve", Ours: true}); err != nil || more || len(issues) != 1 || issues[0] != want {
		t.Errorf("%+v, %v, %v", issues, more, err)
	}
	if _, err := app.BaseChecks(ctx, repo, "main"); err == nil {
		t.Error("a branch that is not there has no error")
	}
	ref = obj{"target": obj{"statusCheckRollup": nil}}
	if got, err := app.BaseChecks(ctx, repo, "main"); err != nil || got.Checks != "" || got.Failed != nil {
		t.Errorf("without checks: %+v, %v", got, err)
	}
	ref = obj{"target": obj{"statusCheckRollup": obj{"state": "FAILURE", "contexts": obj{"nodes": []obj{{"name": "a", "conclusion": "SUCCESS"}, {"name": "b", "conclusion": "TIMED_OUT"}, {"name": "c", "conclusion": nil},
		{"context": "d", "state": "ERROR"}, {"context": "e", "state": "SUCCESS"}}}}}}
	if got, err := app.BaseChecks(ctx, repo, "main"); err != nil || got.Checks != delivery.ChecksFailed || !slices.Equal(got.Failed, []string{"b", "d"}) {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestOpenPulls(t *testing.T) {
	s, app := newServer(t)
	at := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
	node := func(number int, more obj) obj {
		n := obj{"number": number, "title": "t", "createdAt": at, "author": person("bob"), "reviewDecision": nil,
			"latestOpinionatedReviews": obj{"nodes": []obj{}}, "commits": obj{"nodes": []obj{{"commit": obj{"statusCheckRollup": nil}}}}}
		for k, v := range more {
			n[k] = v
		}
		return n
	}
	said := func(states ...string) (o obj) {
		nodes := []obj{}
		for _, s := range states {
			nodes = append(nodes, obj{"state": s})
		}
		return obj{"nodes": nodes}
	}
	checks := func(state string) obj {
		return obj{"nodes": []obj{{"commit": obj{"statusCheckRollup": obj{"state": state}}}}}
	}
	s.graph = func(string, obj) any {
		return repository(obj{"pullRequests": obj{"pageInfo": obj{"hasNextPage": true}, "nodes": []obj{
			node(1, obj{"isDraft": true, "author": nil, "headRefName": "fix", "isCrossRepository": true}),
			node(2, obj{"latestOpinionatedReviews": said("APPROVED"), "commits": checks("SUCCESS")}),
			node(3, obj{"latestOpinionatedReviews": said("APPROVED", "CHANGES_REQUESTED"), "commits": checks("ERROR")}),
			node(4, obj{"latestOpinionatedReviews": said("APPROVED"), "reviewDecision": "REVIEW_REQUIRED", "commits": checks("PENDING")}),
			node(5, obj{"headRefName": "fix", "reviewDecision": "CHANGES_REQUESTED", "commits": checks("FAILURE")}),
		}}})
	}
	got, more, err := app.OpenPulls(ctx, repo)
	want := []delivery.OpenPull{
		{Number: 1, Draft: true, By: "a deleted account", Review: delivery.ReviewNeeded},
		{Number: 2, Review: delivery.ReviewApproved, Checks: delivery.ChecksPassed},
		{Number: 3, Review: delivery.ReviewChanges, Checks: delivery.ChecksFailed},
		{Number: 4, Review: delivery.ReviewNeeded, Checks: delivery.ChecksRunning},
		{Number: 5, Branch: "fix", Review: delivery.ReviewChanges, Checks: delivery.ChecksFailed},
	}
	for i := range want {
		want[i].Title, want[i].CreatedAt, want[i].By = "t", at, cmp.Or(want[i].By, "bob")
	}
	if err != nil || !more || !slices.Equal(got, want) {
		t.Errorf("%v, %v\ngot  %+v\nwant %+v", more, err, got, want)
	}
	s.graph = func(string, obj) any { return obj{"data": obj{"repository": nil}} }
	if _, _, err := app.OpenPulls(ctx, repo); err == nil {
		t.Error("a repository that GitHub does not show has no error")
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

var (
	old    = time.Date(2026, 12, 15, 11, 50, 0, 0, time.UTC)
	recent = time.Date(2026, 12, 15, 11, 59, 30, 0, time.UTC)
)

const merge = "1111111111111111111111111111111111111111"

type ciWorld struct {
	runs, checks, statuses []obj
	merged                 []obj // the checks of what the merge would give
	required               []obj
	rule                   string // a rule of another type
	// pull changes what GitHub says about the pull request 4, and others are more open
	// ones of its branch.
	pull   obj
	others []obj
}

func (c ciWorld) on(s *server) {
	list := func(name string, items []obj) obj {
		return obj{"total_count": len(items), name: append([]obj{}, items...)}
	}
	s.answers["GET /repos/acme/web/actions/runs"] = list("workflow_runs", c.runs)
	s.answers["GET /repos/acme/web/commits/"+sha+"/check-runs"] = list("check_runs", c.checks)
	s.answers["GET /repos/acme/web/commits/"+sha+"/status"] = list("statuses", c.statuses)
	s.answers["GET /repos/acme/web/commits/"+merge+"/check-runs"] = list("check_runs", c.merged)
	s.answers["GET /repos/acme/web/commits/"+merge+"/status"] = list("statuses", nil)
	rules := []obj{{"type": "deletion"}, {"type": c.rule}, {"type": "required_status_checks", "parameters": obj{"required_status_checks": c.required}}}
	s.answers["GET /repos/acme/web/rules/branches/main"] = rules
	pull := obj{"number": 4, "state": "OPEN", "headRefOid": sha, "baseRefName": "main", "headRefName": "b", "mergeable": "MERGEABLE", "createdAt": old, "potentialMergeCommit": obj{"oid": merge}}
	for k, v := range c.pull {
		pull[k] = v
	}
	s.graph = func(query string, _ obj) any {
		if strings.Contains(query, "headRefName:$branch") {
			return repository(obj{"pullRequests": obj{"nodes": append([]obj{pull}, c.others...)}})
		}
		return repository(obj{"pullRequest": pull})
	}
}

func aRun(id, workflow int, status, conclusion string, more ...string) obj {
	r := obj{"id": id, "check_suite_id": 100 + id, "workflow_id": workflow, "name": "Tests", "path": ".github/workflows/ci.yml", "event": "pull_request", "head_branch": "b", "status": status, "conclusion": conclusion, "created_at": old, "html_url": "https://run"}
	for i := 0; i < len(more); i += 2 {
		r[more[i]] = more[i+1]
	}
	return r
}

func TestCI(t *testing.T) {
	const actions, other = 15368, 20
	// of returns a check of a run, and check one of another app.
	of := func(id, run int, name, status, conclusion string) obj {
		return obj{"id": id, "name": name, "app": obj{"id": actions, "slug": "github-actions"}, "check_suite": obj{"id": 100 + run}, "status": status, "conclusion": conclusion, "started_at": old, "html_url": "https://job"}
	}
	check := func(status, conclusion string) obj {
		return obj{"name": "lint", "app": obj{"id": other}, "check_suite": obj{"id": 7}, "status": status, "conclusion": conclusion, "started_at": old, "output": obj{"title": "two errors", "summary": "here"}}
	}
	// made is one that a step of a workflow made for another commit.
	made := of(50, 900, "coverage", "completed", "failure")
	summed, lost := of(9, 3, "unit", "completed", "failure"), of(10, 3, "unit", "completed", "failure")
	summed["output"], lost["output"] = obj{"title": "summed up"}, obj{"title": "summed up"}
	need := func(name string, app int) []obj { return []obj{{"context": name, "integration_id": app}} }
	state := func(s string) obj {
		return obj{"context": "deploy", "state": s, "description": "no space", "created_at": old}
	}
	triage := func(id int, status, conclusion string) obj {
		return aRun(id, 9, status, conclusion, "event", "pull_request_target", "path", ".github/workflows/risk-paths.yml@main", "name", "PR triage")
	}
	passed := aRun(1, 1, "completed", "success")
	for name, c := range map[string]struct {
		ciWorld
		pending bool
		tested  bool   // a check that ran by itself ended in success
		failed  string // the title, and after | the begin of the detail, of the only finding
		err     string
	}{
		"nothing":                             {pending: true},
		"all passed":                          {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{check("completed", "neutral")}, statuses: []obj{state("success")}}, tested: true},
		"one that has only begun":             {ciWorld: ciWorld{runs: []obj{aRun(1, 1, "completed", "success", "created_at", recent.Format(time.RFC3339))}}, pending: true},
		"one runs":                            {ciWorld: ciWorld{runs: []obj{passed, aRun(2, 2, "queued", "")}}, pending: true},
		"one needs an approval":               {ciWorld: ciWorld{runs: []obj{passed, aRun(2, 2, "waiting", "")}}, pending: true},
		"another app runs":                    {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{check("in_progress", "")}}, pending: true},
		"a status is pending":                 {ciWorld: ciWorld{runs: []obj{passed}, statuses: []obj{state("pending")}}, pending: true},
		"one failed and one still runs":       {ciWorld: ciWorld{runs: []obj{aRun(1, 1, "completed", "failure"), aRun(2, 2, "queued", "")}}, pending: true},
		"a job failed":                        {ciWorld: ciWorld{runs: []obj{aRun(3, 1, "completed", "failure")}, checks: []obj{of(8, 3, "build", "completed", "success"), of(9, 3, "unit", "completed", "failure")}}, failed: "CI: Tests / unit|CI ended with failure: https://job\n\n##[group]Run tests\nrunning\nwant 1, got 2\n##[error]exit 1"},
		"a workflow that did not start":       {ciWorld: ciWorld{runs: []obj{passed, aRun(2, 2, "completed", "startup_failure")}}, failed: "CI: Tests|CI ended with startup failure"},
		"cancelled":                           {ciWorld: ciWorld{runs: []obj{aRun(2, 2, "completed", "cancelled")}}, failed: "CI: Tests|CI ended with cancelled"},
		"cancelled for a newer one":           {ciWorld: ciWorld{runs: []obj{aRun(5, 1, "completed", "success"), aRun(2, 1, "completed", "cancelled")}, checks: []obj{of(8, 2, "unit", "completed", "cancelled")}}},
		"a step's check is with an older run": {ciWorld: ciWorld{runs: []obj{aRun(5, 1, "completed", "success"), aRun(2, 1, "completed", "success")}, checks: []obj{of(8, 2, "unit", "completed", "success"), of(50, 2, "coverage", "completed", "failure")}}, failed: "CI: coverage|CI ended with failure"},
		"a required one is with an older run": {ciWorld: ciWorld{runs: []obj{aRun(5, 1, "completed", "success"), aRun(2, 1, "completed", "success")}, checks: []obj{of(50, 2, "coverage", "completed", "success")}, required: need("coverage", actions)}, err: "required check coverage has not passed"},
		"a job with a summary":                {ciWorld: ciWorld{runs: []obj{aRun(3, 1, "completed", "failure")}, checks: []obj{summed}}, failed: "CI: Tests / unit|CI ended with failure: https://job\n\n##[group]Run tests"},
		"a job with a summary and no log":     {ciWorld: ciWorld{runs: []obj{aRun(3, 1, "completed", "failure")}, checks: []obj{lost}}, failed: "CI: Tests / unit|CI ended with failure: https://job\n\nsummed up"},
		"another event failed":                {ciWorld: ciWorld{runs: []obj{aRun(5, 1, "completed", "success"), aRun(2, 1, "completed", "cancelled", "event", "push")}}, failed: "CI: Tests|CI ended with cancelled"},
		"another branch passed":               {ciWorld: ciWorld{runs: []obj{aRun(5, 1, "completed", "success", "head_branch", "c"), aRun(2, 1, "completed", "failure")}}, failed: "CI: Tests|CI ended with failure"},
		"triage does not count":               {ciWorld: ciWorld{runs: []obj{passed, triage(2, "completed", "startup_failure")}}},
		"only triage":                         {ciWorld: ciWorld{runs: []obj{triage(6, "completed", "success")}, checks: []obj{of(8, 6, "pr-triage / pr-triage", "completed", "success")}}, pending: true},
		"triage failed":                       {ciWorld: ciWorld{runs: []obj{passed, triage(6, "completed", "failure")}, checks: []obj{of(8, 6, "pr-triage / pr-triage", "completed", "failure")}}},
		"only a job beside triage":            {ciWorld: ciWorld{runs: []obj{triage(6, "completed", "success")}, checks: []obj{of(8, 6, "own check", "completed", "success")}}},
		"a job beside triage failed":          {ciWorld: ciWorld{runs: []obj{triage(6, "completed", "failure")}, checks: []obj{of(8, 6, "own check", "completed", "failure")}}, failed: "CI: PR triage / own check|CI ended with failure"},
		"a job beside triage runs":            {ciWorld: ciWorld{runs: []obj{passed, triage(7, "in_progress", "")}, checks: []obj{of(8, 7, "own check", "queued", "")}}, pending: true},
		"a file with the name of triage":      {ciWorld: ciWorld{runs: []obj{passed, aRun(2, 2, "completed", "startup_failure", "path", ".github/workflows/risk-paths.yml")}}, failed: "CI: Tests|CI ended with startup failure"},
		"another app failed":                  {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{check("completed", "timed_out")}}, failed: "CI: lint|CI ended with timed out\n\ntwo errors\nhere"},
		"the merge failed":                    {ciWorld: ciWorld{runs: []obj{passed}, merged: []obj{check("completed", "failure")}}, failed: "CI: lint|CI ended with failure"},
		"a step made a failed check":          {ciWorld: ciWorld{runs: []obj{passed}, merged: []obj{made}}, failed: "CI: coverage|CI ended with failure"},
		"a step made one in its own run":      {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{of(8, 1, "report", "completed", "failure")}}, failed: "CI: Tests / report|CI ended with failure"},
		"a status failed":                     {ciWorld: ciWorld{statuses: []obj{state("error")}}, failed: "CI: deploy|CI ended with error\n\nno space"},
		"what is required passed":             {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{of(8, 1, "unit", "completed", "success")}, required: need("unit", actions)}, tested: true},
		"any app may give it":                 {ciWorld: ciWorld{checks: []obj{check("completed", "success")}, required: need("lint", 0)}, tested: true},
		"a status gives it":                   {ciWorld: ciWorld{statuses: []obj{state("success")}, required: need("deploy", 0)}, tested: true},
		"what is required did not start":      {ciWorld: ciWorld{runs: []obj{passed}, required: need("lint", 0)}, err: "required check lint has not passed"},
		"another app gives it":                {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{check("completed", "success")}, required: need("lint", actions)}, err: "required check lint has not passed"},
		"somebody started it by hand":         {ciWorld: ciWorld{runs: []obj{passed, aRun(2, 2, "completed", "success", "event", "workflow_dispatch")}, checks: []obj{of(8, 2, "unit", "completed", "success")}, required: need("unit", actions)}, err: "required check unit has not passed"},
		"only somebody by hand":               {ciWorld: ciWorld{runs: []obj{aRun(2, 2, "completed", "success", "event", "workflow_dispatch")}, checks: []obj{of(8, 2, "unit", "completed", "success")}}},
		"every job was skipped":               {ciWorld: ciWorld{runs: []obj{aRun(1, 1, "completed", "skipped")}, checks: []obj{of(8, 1, "unit", "completed", "skipped")}}},
		"every job was neutral":               {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{of(8, 1, "unit", "completed", "neutral"), check("completed", "neutral")}}},
		"skipped, and by hand":                {ciWorld: ciWorld{runs: []obj{aRun(1, 1, "completed", "skipped"), aRun(2, 2, "completed", "success", "event", "workflow_dispatch")}, checks: []obj{of(8, 2, "unit", "completed", "success")}}},
		"skipped, and labels set":             {ciWorld: ciWorld{runs: []obj{aRun(1, 1, "completed", "skipped"), aRun(2, 2, "completed", "success", "event", "pull_request_target")}, checks: []obj{of(8, 2, "label", "completed", "success")}}},
		"one was skipped and one passed":      {ciWorld: ciWorld{runs: []obj{passed}, checks: []obj{of(8, 1, "unit", "completed", "success"), of(9, 1, "deploy", "completed", "skipped")}}, tested: true},
		"skipped, after it had passed":        {ciWorld: ciWorld{runs: []obj{aRun(5, 1, "completed", "skipped"), aRun(2, 1, "completed", "success")}, checks: []obj{of(50, 2, "unit", "completed", "success")}}},
		"a workflow is required":              {ciWorld: ciWorld{runs: []obj{passed}, rule: "workflows"}, err: "requires a workflow"},
		"a newer commit":                      {ciWorld: ciWorld{runs: []obj{passed}, pull: obj{"headRefOid": merge}}, pending: true},
		"GitHub still tries the merge":        {ciWorld: ciWorld{runs: []obj{passed}, pull: obj{"mergeable": "UNKNOWN"}}, pending: true},
		"a conflict":                          {ciWorld: ciWorld{runs: []obj{passed}, pull: obj{"mergeable": "CONFLICTING", "potentialMergeCommit": nil}}, failed: "The change conflicts with main|GitHub cannot merge it"},
		"opened a moment ago":                 {ciWorld: ciWorld{runs: []obj{passed}, pull: obj{"createdAt": recent}}, pending: true},
		"the draft ended a moment ago":        {ciWorld: ciWorld{runs: []obj{passed}, pull: obj{"timelineItems": obj{"nodes": []obj{{"createdAt": recent}}}}}, pending: true},
		"another one has the same branch":     {ciWorld: ciWorld{runs: []obj{passed}, others: []obj{{"number": 5, "state": "OPEN"}}}, err: "pull request 5 has the same branch"},
		"a closed one had this commit":        {ciWorld: ciWorld{runs: []obj{passed}, others: []obj{{"number": 5, "state": "CLOSED", "headRefOid": sha}}}, err: "pull request 5 had the same commit"},
		"an older one and one of a fork":      {ciWorld: ciWorld{runs: []obj{passed}, others: []obj{{"number": 5, "state": "CLOSED", "headRefOid": merge}, {"number": 6, "state": "OPEN", "isCrossRepository": true}}}},
	} {
		t.Run(name, func(t *testing.T) {
			s, app := newServer(t)
			c.on(s)
			s.answers["GET /repos/acme/web/actions/runs/2/jobs"] = obj{"total_count": 1, "jobs": []obj{{"id": 8}}}
			s.answers["GET /repos/acme/web/actions/jobs/9/logs"] = answer{302, map[string]string{"Location": s.url + "/storage/log"}, ""}
			s.answers["GET /storage/log"] = answer{200, nil, "\ufeff2026-12-15T11:50:00.1234567Z ##[group]Run setup\r\n2026-12-15T11:50:00.2Z ##[group]Run tests\r\n2026-12-15T11:50:00.3Z \x1b[36;1mrunning\x1b[0m\r\n2026-12-15T11:50:01.1Z want 1, got 2\r\n2026-12-15T11:50:01.2Z ##[error]exit 1\r\n2026-12-15T11:50:02.1Z cleaning up\r\n"}
			got, err := app.CI(ctx, repo, 4, sha)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Errorf("error %v, want %s", err, c.err)
				}
				return
			}
			if err != nil || got.Pending != c.pending || !c.pending && c.failed == "" && got.Tested != c.tested {
				t.Fatalf("pending %t, tested %t, %v", got.Pending, got.Tested, err)
			}
			title, detail, _ := strings.Cut(c.failed, "|")
			switch {
			case c.failed == "" && len(got.Failed) > 0, c.failed != "" && len(got.Failed) != 1:
				t.Errorf("findings %+v", got.Failed)
			case c.failed != "" && (got.Failed[0].Title != title || !strings.HasPrefix(got.Failed[0].Detail, detail)):
				t.Errorf("finding %+v", got.Failed[0])
			}
		})
	}
}

// What cannot be read is no result.
func TestCIOutOfReach(t *testing.T) {
	passed := ciWorld{runs: []obj{aRun(1, 1, "completed", "success")}}
	for _, missing := range []string{"actions/runs", "commits/" + sha + "/check-runs", "commits/" + sha + "/status", "commits/" + merge + "/check-runs", "rules/branches/main"} {
		s, app := newServer(t)
		passed.on(s)
		s.answers["GET /repos/acme/web/"+missing] = answer{http.StatusForbidden, nil, obj{"message": "Resource not accessible by integration"}}
		if got, err := app.CI(ctx, repo, 4, sha); err == nil {
			t.Errorf("without %s: %+v", missing, got)
		}
	}
	// Nobody can tell whether the check of an older run was one of its jobs.
	s, app := newServer(t)
	twice := ciWorld{runs: []obj{aRun(5, 1, "completed", "success"), aRun(2, 1, "completed", "cancelled")}, checks: []obj{{"id": 8, "name": "x", "check_suite": obj{"id": 102}, "status": "completed", "conclusion": "failure"}}}
	twice.on(s)
	if got, err := app.CI(ctx, repo, 4, sha); err == nil {
		t.Errorf("without the jobs of an older run: %+v", got)
	}
	// GitHub says that there are more than it lists.
	s, app = newServer(t)
	passed.on(s)
	s.answers["GET /repos/acme/web/actions/runs"] = obj{"total_count": 3}
	if got, err := app.CI(ctx, repo, 4, sha); err == nil {
		t.Errorf("with a cut list: %+v", got)
	}
	// This plan has no rules, so nothing is required.
	s.answers["GET /repos/acme/web/rules/branches/main"] = answer{http.StatusForbidden, nil, obj{"message": "Upgrade to GitHub Pro or make this repository public to enable this feature."}}
	s.answers["GET /repos/acme/web/actions/runs"] = obj{"total_count": 1, "workflow_runs": passed.runs}
	if got, err := app.CI(ctx, repo, 4, sha); err != nil || got.Pending || len(got.Failed) > 0 {
		t.Errorf("without rules: %+v, %v", got, err)
	}
}

func TestALongLogIsCut(t *testing.T) {
	s, app := newServer(t)
	ciWorld{runs: []obj{aRun(3, 1, "completed", "failure")}, checks: []obj{failedJob(9), failedJob(10)}}.on(s)
	s.answers["GET /repos/acme/web/actions/jobs/9/logs"] = answer{302, map[string]string{"Location": s.url + "/storage/log"}, ""}
	s.answers["GET /storage/log"] = answer{200, nil, strings.Repeat("é line\n", 5000) + "##[error]the end"}
	got, err := app.CI(ctx, repo, 4, sha)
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

// A limit that GitHub sets while a log is read holds for everything else too.
func TestALogCanReachTheLimit(t *testing.T) {
	for _, a := range []answer{{403, map[string]string{"Retry-After": "60"}, ""}, {403, nil, obj{"message": "You have exceeded a secondary rate limit."}}} {
		s, app := newServer(t)
		ciWorld{runs: []obj{aRun(3, 1, "completed", "failure")}, checks: []obj{failedJob(9), failedJob(10)}}.on(s)
		s.answers["GET /repos/acme/web/actions/jobs/9/logs"] = a
		if got, err := app.CI(ctx, repo, 4, sha); err != nil || len(got.Failed) != 2 || s.count("GET /repos/acme/web/actions/jobs/10/logs") != 0 {
			t.Fatalf("%+v, %v", got, err)
		}
		if err := app.DescribePull(ctx, repo, 4, "t", "b"); err == nil || !strings.Contains(err.Error(), "no more requests") {
			t.Errorf("error %v", err)
		}
	}
}

func failedJob(id int) obj {
	return obj{"id": id, "name": "job", "check_suite": obj{"id": 103}, "status": "completed", "conclusion": "failure", "started_at": old}
}

// GitHub opens an issue for each request, so there is one, and only what GitHub itself refuses counts as not done.
func TestNewIssue(t *testing.T) {
	s, app := newServer(t)
	const path = "POST /repos/acme/web/issues"
	var got obj
	s.answers[path] = func(_ map[string][]string, in map[string]any) answer {
		got = in
		return answer{201, nil, obj{"number": 12}}
	}
	asked := 0
	note := func() error { asked++; return nil }
	number, err := app.NewIssue(ctx, repo, "t", "b", note)
	if err != nil || number != 12 || asked != 1 || fmt.Sprint(got) != "map[body:b title:t]" {
		t.Errorf("%d, %v, asked %d times with %v", number, err, asked, got)
	}
	// A token that does not count any more is no answer about the issue.
	s.dead = s.valid
	if number, err := app.NewIssue(ctx, repo, "t", "b", note); err != nil || number != 12 || asked != 2 {
		t.Errorf("after a revoked token: %d, %v, %d", number, err, asked)
	}
	before := s.count(path)
	if _, err := app.NewIssue(ctx, repo, "t", "b", func() error { return errors.New("no") }); err == nil || s.count(path) != before {
		t.Errorf("it was sent all the same: %v", err)
	}
	for _, c := range []struct {
		answer  answer
		refused bool
	}{
		{answer{410, nil, obj{"message": "Issues are disabled for this repo"}}, true}, {answer{422, nil, obj{"message": "Validation Failed"}}, true},
		{answer{408, nil, obj{}}, false}, {answer{500, nil, "<html>"}, false}, {answer{502, nil, "<html>"}, false}, {answer{201, nil, "<html>"}, false}, {answer{201, nil, obj{}}, false},
	} {
		s.answers[path] = c.answer
		before := s.count(path)
		_, err := app.NewIssue(ctx, repo, "t", "b", note)
		if h := new(*delivery.Hindrance); err == nil || errors.As(err, h) != c.refused || s.count(path) != before+1 {
			t.Errorf("%v: %v, sent %d times", c.answer, err, s.count(path)-before)
		}
	}
	s.answers[path] = answer{403, map[string]string{"Retry-After": "60"}, obj{"message": "You have exceeded a secondary rate limit"}}
	if _, err := app.NewIssue(ctx, repo, "t", "b", note); !errors.As(err, new(*delivery.Hindrance)) {
		t.Errorf("a limit of GitHub: %v", err)
	}
	was := asked
	if _, err := app.NewIssue(ctx, repo, "t", "b", note); err == nil || errors.As(err, new(*delivery.Hindrance)) || asked != was {
		t.Errorf("during a pause nothing is noted: %v", err)
	}
	if _, err := app.NewIssue(ctx, "acme/other", "t", "b", note); err == nil || asked != was {
		t.Errorf("without the App nothing is noted: %v", err)
	}
}

// The mark of an issue is at its end. A copy of it in a later issue, or in the middle of a text, is none.
func TestMarkedIssue(t *testing.T) {
	s, app := newServer(t)
	s.graph = func(query string, _ obj) any {
		if strings.Contains(query, "states:") {
			t.Error("it does not look at closed issues")
		}
		if !strings.Contains(query, "viewerDidAuthor") {
			t.Error("it does not ask whose issues these are")
		}
		return repository(obj{"issues": obj{"nodes": []obj{
			{"number": 9, "body": "copied\n\n<!-- x -->", "viewerDidAuthor": false},
			{"number": 8, "body": "b\r\n\r\n<!-- x -->\n", "viewerDidAuthor": true},
			{"number": 7, "body": "<!-- x --> in the middle", "viewerDidAuthor": true},
			// Older than the issue of the App, and changed after that was there.
			{"number": 6, "body": "copied\n\n<!-- x -->", "viewerDidAuthor": false}}}})
	}
	for mark, want := range map[string]int{"<!-- x -->": 8, "<!-- y -->": 0} {
		if got, err := app.MarkedIssue(ctx, repo, mark); err != nil || got != want {
			t.Errorf("%s: %d, %v", mark, got, err)
		}
	}
	s.graph = func(string, obj) any { return obj{"errors": []obj{{"type": "FORBIDDEN", "message": "no"}}} }
	if _, err := app.MarkedIssue(ctx, repo, "<!-- x -->"); err == nil {
		t.Error("an error of GitHub looks like no issue")
	}
}

func TestEditIssue(t *testing.T) {
	s, app := newServer(t)
	const path = "PATCH /repos/acme/web/issues/7"
	var got obj
	s.answers[path] = func(_ map[string][]string, in map[string]any) answer {
		got = in
		return answer{200, nil, obj{"number": 7}}
	}
	if err := app.EditIssue(ctx, repo, 7, "t", "b"); err != nil || fmt.Sprint(got) != "map[body:b title:t]" {
		t.Errorf("%v with %v", err, got)
	}
	for status, refused := range map[int]bool{403: true, 410: true, 422: true, 408: false, 500: false, 502: false} {
		s.answers[path] = answer{status, nil, obj{"message": "no"}}
		err := app.EditIssue(ctx, repo, 7, "t", "b")
		if h := new(*delivery.Hindrance); err == nil || errors.As(err, h) != refused {
			t.Errorf("%d: %v", status, err)
		}
	}
}

func TestReopenPull(t *testing.T) {
	for state, want := range map[string]struct {
		patched int
		fails   bool
	}{"CLOSED": {1, false}, "OPEN": {0, false}, "MERGED": {0, true}} {
		s, app := newServer(t)
		patched := 0
		s.graph = func(string, obj) any {
			return repository(obj{"pullRequest": obj{"id": "P", "number": 4, "state": state}})
		}
		s.answers["PATCH /repos/acme/web/pulls/4"] = func(_ map[string][]string, in map[string]any) answer {
			if in["state"] == "open" {
				patched++
			}
			return answer{200, nil, obj{}}
		}
		if err := app.ReopenPull(ctx, repo, 4); (err != nil) != want.fails || patched != want.patched {
			t.Errorf("%s: patched %d times, %v", state, patched, err)
		}
	}
	// GitHub's own reason comes back.
	s, app := newServer(t)
	s.graph = func(string, obj) any {
		return repository(obj{"pullRequest": obj{"id": "P", "number": 4, "state": "CLOSED"}})
	}
	s.answers["PATCH /repos/acme/web/pulls/4"] = answer{422, nil, obj{"message": "Validation Failed: head branch was deleted"}}
	if err := app.ReopenPull(ctx, repo, 4); err == nil || !strings.Contains(err.Error(), "head branch was deleted") {
		t.Errorf("error %v does not say why", err)
	}
}
