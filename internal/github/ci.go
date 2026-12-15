package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// settle is how old the first check of a commit must be before CI can be over. GitHub
// starts the workflows and the apps one after the other, so a fast one can end before
// another one is there.
const settle = time.Minute

// triage is the job that sorts pull requests and watches the label ready-for-human
// (frostyard/core ADR-0077). It judges CI and is no part of it. triageFiles has the
// workflows that can have it.
const triage = "pr-triage"

var triageFiles = []string{"risk-paths.yml", "risk-paths-caller.yml"}

type run struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	WorkflowID int64     `json:"workflow_id"`
	URL        string    `json:"html_url"`
	Branch     string    `json:"head_branch"`
	CreatedAt  time.Time `json:"created_at"`
}

// triages says whether a run can be one of core's triage. It comes from the base branch,
// so it says nothing about the commit.
func (r run) triages() bool {
	// The path can end with @ and a branch.
	file, _, _ := strings.Cut(path.Base(r.Path), "@")
	return r.Event == "pull_request_target" && slices.Contains(triageFiles, file)
}

type check struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Conclusion string     `json:"conclusion"`
	URL        string     `json:"html_url"`
	StartedAt  *time.Time `json:"started_at"`
	App        struct {
		Slug string `json:"slug"`
	} `json:"app"`
	Output struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

type job struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"html_url"`
}

// good says whether a conclusion is as good as a success.
func good(conclusion string) bool {
	return slices.Contains([]string{"success", "neutral", "skipped"}, conclusion)
}

type status struct {
	Context     string    `json:"context"`
	State       string    `json:"state"`
	Description string    `json:"description"`
	URL         string    `json:"target_url"`
	CreatedAt   time.Time `json:"created_at"`
}

// subject is what GitHub tests: a commit, and what its merge would give.
type subject struct {
	Head      string    `json:"headRefOid"`
	Base      string    `json:"baseRefName"`
	Branch    string    `json:"headRefName"`
	Mergeable string    `json:"mergeable"`
	CreatedAt time.Time `json:"createdAt"`
	Merge     *struct {
		OID string `json:"oid"`
	} `json:"potentialMergeCommit"`
	Ended struct {
		Nodes []struct {
			CreatedAt time.Time `json:"createdAt"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

var pending = delivery.CI{Pending: true}

// CI returns what the workflows, the checks of other apps and the commit statuses say
// about a commit of a pull request. A workflow that could not start has no check, so the
// workflow runs are read and not only the checks.
func (a *App) CI(ctx context.Context, repo string, number int, commit string) (ci delivery.CI, err error) {
	p, err := a.subject(ctx, repo, number)
	if err != nil {
		return ci, err
	}
	switch {
	case p.Head != commit || p.Mergeable == "UNKNOWN":
		return pending, nil
	case p.Mergeable == "CONFLICTING":
		// GitHub starts no workflow for such a pull request.
		return delivery.CI{Failed: runner.Findings{{Title: "The change conflicts with " + p.Base,
			Detail: fmt.Sprintf("GitHub cannot merge it, so CI does not run. Merge origin/%s into the branch and settle the conflicts.", p.Base)}}}, nil
	}
	// Some workflows start only when the draft ends.
	since := p.CreatedAt
	for _, e := range p.Ended.Nodes {
		since = e.CreatedAt
	}
	if a.clock.Now().Before(since.Add(settle)) {
		return pending, nil
	}

	all, err := pages(ctx, a, repo, "/actions/runs?head_sha="+url.QueryEscape(commit), func(p *struct {
		Total int   `json:"total_count"`
		Runs  []run `json:"workflow_runs"`
	}) ([]run, int) {
		return p.Runs, p.Total
	})
	if err != nil {
		return ci, err
	}
	var first time.Time
	began := func(t time.Time) {
		if first.IsZero() || t.Before(first) {
			first = t
		}
	}
	runs := newest(all, p.Branch)
	for _, r := range runs {
		if r.triages() {
			continue
		}
		if began(r.CreatedAt); r.Status != "completed" {
			return pending, nil
		}
	}
	var failed []job
	for _, r := range runs {
		if good(r.Conclusion) && !r.triages() {
			continue
		}
		jobs, err := a.jobs(ctx, repo, r)
		if err != nil {
			return ci, err
		}
		for _, j := range jobs {
			if j.Status != "completed" {
				return pending, nil
			}
			if !good(j.Conclusion) {
				failed = append(failed, j)
			}
		}
	}

	commits := []string{commit}
	if p.Merge != nil {
		commits = append(commits, p.Merge.OID) // some apps test what the merge would give
	}
	passed := map[string]bool{}
	for _, c := range commits {
		checks, statuses, err := a.checks(ctx, repo, c)
		if err != nil {
			return ci, err
		}
		for _, c := range checks {
			passed[c.Name] = passed[c.Name] || good(c.Conclusion)
			if c.App.Slug == "github-actions" {
				continue // they belong to the runs
			}
			if c.StartedAt != nil {
				began(*c.StartedAt)
			}
			if c.Status != "completed" {
				return pending, nil
			}
			if !good(c.Conclusion) {
				ci.Failed = append(ci.Failed, failure(c.Name, c.Conclusion, c.URL, strings.TrimSpace(c.Output.Title+"\n"+c.Output.Summary)))
			}
		}
		for _, s := range statuses {
			began(s.CreatedAt)
			passed[s.Context] = passed[s.Context] || s.State == "success"
			switch s.State {
			case "pending":
				return pending, nil
			case "success":
			default:
				ci.Failed = append(ci.Failed, failure(s.Context, s.State, s.URL, s.Description))
			}
		}
	}
	if first.IsZero() || a.clock.Now().Before(first.Add(settle)) {
		return pending, nil
	}
	for _, j := range failed {
		log, err := a.log(ctx, repo, j.ID)
		if err != nil { // logs expire, and a job that never began has none
			log = ""
		}
		ci.Failed = append(ci.Failed, failure(j.Name, j.Conclusion, j.URL, excerpt(log)))
	}
	if len(ci.Failed) > 0 {
		return ci, nil
	}
	required, err := a.required(ctx, repo, p.Base)
	if err != nil {
		return ci, err
	}
	for _, name := range required {
		if !passed[name] {
			return pending, nil // it did not even start
		}
	}
	return ci, nil
}

// subject reads what is tested. It fails when another open pull request has the same
// branch, because their workflow runs cannot be told apart.
func (a *App) subject(ctx context.Context, repo string, number int) (*subject, error) {
	vars, err := variables(repo, map[string]any{"number": number})
	if err != nil {
		return nil, err
	}
	var data struct {
		Repository *struct {
			PullRequest *subject `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := a.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name,followRenames:false){pullRequest(number:$number){
		headRefOid baseRefName headRefName mergeable createdAt potentialMergeCommit{oid}
		timelineItems(itemTypes:[READY_FOR_REVIEW_EVENT],last:1){nodes{...on ReadyForReviewEvent{createdAt}}}}}}`, vars, &data); err != nil {
		return nil, err
	}
	if data.Repository == nil || data.Repository.PullRequest == nil {
		return nil, fmt.Errorf("GitHub shows no pull request %d of %s", number, repo)
	}
	p := data.Repository.PullRequest
	same, err := a.pulls(ctx, repo, p.Branch)
	if err != nil {
		return nil, err
	}
	for _, other := range same {
		if other.State == "OPEN" && other.Number != number {
			return nil, fmt.Errorf("pull request %d has the same branch, so nobody can tell whose CI it is: close one of them", other.Number)
		}
	}
	return p, nil
}

// checks returns the checks and the statuses of a commit.
func (a *App) checks(ctx context.Context, repo, commit string) ([]check, []status, error) {
	path := "/commits/" + url.PathEscape(commit)
	checks, err := pages(ctx, a, repo, path+"/check-runs?filter=latest", func(p *struct {
		Total  int     `json:"total_count"`
		Checks []check `json:"check_runs"`
	}) ([]check, int) {
		return p.Checks, p.Total
	})
	if err != nil {
		return nil, nil, err
	}
	statuses, err := pages(ctx, a, repo, path+"/status?", func(p *struct {
		Total    int      `json:"total_count"`
		Statuses []status `json:"statuses"`
	}) ([]status, int) {
		return p.Statuses, p.Total
	})
	return checks, statuses, err
}

// required returns the names of the checks that the rules of a branch ask for. What an
// old branch protection asks for is not readable for the App.
func (a *App) required(ctx context.Context, repo, branch string) (names []string, err error) {
	for page := 1; ; page++ {
		var rules []struct {
			Parameters struct {
				Checks []struct {
					Context string `json:"context"`
				} `json:"required_status_checks"`
			} `json:"parameters"`
		}
		err := a.call(ctx, repo, "GET", fmt.Sprintf("/repos/%s/rules/branches/%s?per_page=100&page=%d", repo, url.PathEscape(branch), page), nil, &rules)
		if isStatus(err, http.StatusForbidden) && strings.Contains(err.Error(), "Upgrade to") {
			return nil, nil // a private repository of a plan without rules
		}
		if err != nil {
			return nil, err
		}
		for _, r := range rules {
			for _, c := range r.Parameters.Checks {
				names = append(names, c.Context)
			}
		}
		if len(rules) < 100 {
			return names, nil
		}
	}
}

// newest leaves the newest run of each workflow for each kind of event on a branch.
func newest(runs []run, branch string) (out []run) {
	type key struct {
		workflow int64
		event    string
	}
	last := map[key]int{}
	for _, r := range runs {
		if r.Branch != branch {
			continue // the same commit on another branch
		}
		k := key{r.WorkflowID, r.Event}
		if i, ok := last[k]; !ok {
			last[k] = len(out)
			out = append(out, r)
		} else if r.ID > out[i].ID {
			out[i] = r
		}
	}
	return out
}

// jobs returns the jobs of a run that are part of CI. A run that ended without a job is
// one itself, unless it is one of core's triage.
func (a *App) jobs(ctx context.Context, repo string, r run) ([]job, error) {
	jobs, err := pages(ctx, a, repo, fmt.Sprintf("/actions/runs/%d/jobs?filter=latest", r.ID), func(p *struct {
		Total int   `json:"total_count"`
		Jobs  []job `json:"jobs"`
	}) ([]job, int) {
		return p.Jobs, p.Total
	})
	if err != nil {
		return nil, err
	}
	if r.triages() {
		return slices.DeleteFunc(jobs, func(j job) bool { return j.Name == triage || strings.HasPrefix(j.Name, triage+" / ") }), nil
	}
	for i := range jobs {
		jobs[i].Name = r.Name + " / " + jobs[i].Name
	}
	if !slices.ContainsFunc(jobs, func(j job) bool { return !good(j.Conclusion) }) {
		jobs = append(jobs, job{Name: r.Name, Status: "completed", Conclusion: r.Conclusion, URL: r.URL})
	}
	return jobs, nil
}

func failure(name, conclusion, url, detail string) runner.Finding {
	text := fmt.Sprintf("CI ended with %s", strings.ReplaceAll(conclusion, "_", " "))
	if url != "" {
		text += ": " + url
	}
	if detail != "" {
		text += "\n\n" + clip(detail)
	}
	return runner.Finding{Title: "CI: " + name, Detail: text}
}

const maxDetail = 6000

// clip leaves the end of a long text.
func clip(s string) string {
	if len(s) > maxDetail {
		s = "…" + strings.ToValidUTF8(s[len(s)-maxDetail:], "")
	}
	return s
}

// log returns the log of a job. GitHub sends its address, which needs no token.
func (a *App) log(ctx context.Context, repo string, job int64) (string, error) {
	if job == 0 {
		return "", nil
	}
	if err := a.paused(repo); err != nil {
		return "", err
	}
	t, err := a.token(ctx, repo)
	if err != nil {
		return "", err
	}
	get := func(address, secret string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
		if err != nil {
			return nil, err
		}
		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		return a.http.Do(req)
	}
	resp, err := get(fmt.Sprintf("%s/repos/%s/actions/jobs/%d/logs", a.url, repo, job), t)
	if err != nil {
		return "", err
	}
	resp.Body.Close() //nolint:errcheck // only its header counts
	a.slowDown(repo, resp, "")
	if resp.StatusCode != http.StatusFound {
		return "", &Error{resp.StatusCode, "no log"}
	}
	if resp, err = get(resp.Header.Get("Location"), ""); err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck // it was only read
	if resp.StatusCode != http.StatusOK {
		return "", &Error{resp.StatusCode, "no log"}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	return string(raw), err
}

// stamp is the time before each line of a log.
var stamp = regexp.MustCompile(`(?m)^\x{feff}?\d{4}-\d\d-\d\dT[\d:.]+Z `)

// colour is what a terminal shows as a colour.
var colour = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// excerpt returns the part of a log that is about the step with the last error. What is
// before are other steps, and what follows is the cleanup.
func excerpt(log string) string {
	log = colour.ReplaceAllString(stamp.ReplaceAllString(strings.ReplaceAll(log, "\r\n", "\n"), ""), "")
	if i := strings.LastIndex(log, "##[error]"); i >= 0 {
		end := strings.IndexByte(log[i:], '\n')
		if end < 0 {
			end = len(log) - i
		}
		log = log[:i+end]
	}
	if i := strings.LastIndex(log, "\n##[group]Run "); i >= 0 {
		log = log[i:]
	}
	return strings.TrimSpace(clip(log))
}

// pages reads all pages of a list. The path has a question mark.
func pages[P, T any](ctx context.Context, a *App, repo, path string, items func(*P) ([]T, int)) (all []T, err error) {
	for page := 1; ; page++ {
		var p P
		if err := a.call(ctx, repo, "GET", fmt.Sprintf("/repos/%s%s&per_page=100&page=%d", repo, path, page), nil, &p); err != nil {
			return nil, err
		}
		list, total := items(&p)
		if all = append(all, list...); len(all) >= total {
			return all, nil
		}
		if len(list) == 0 {
			return nil, fmt.Errorf("GitHub lists %d of %d items of %s", len(all), total, path)
		}
	}
}
