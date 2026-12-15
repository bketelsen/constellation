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

// triage has the workflows that sort pull requests and watch the label ready-for-human
// (frostyard/core ADR-0077 and ADR-0087). They judge CI and are no part of it.
var triage = []string{"risk-paths.yml", "risk-paths-caller.yml", "pr-triage.yml", "pr-triage-dispatch.yml"}

type run struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	WorkflowID int64     `json:"workflow_id"`
	URL        string    `json:"html_url"`
	CreatedAt  time.Time `json:"created_at"`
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
	Conclusion string `json:"conclusion"`
	URL        string `json:"html_url"`
}

// good says whether a conclusion is as good as a success.
func good(conclusion string) bool {
	return slices.Contains([]string{"success", "neutral", "skipped"}, conclusion)
}

// CI returns what the workflows, the checks of other apps and the commit statuses say
// about a commit. A workflow that could not start has no check, so the workflow runs are
// read and not only the checks.
func (a *App) CI(ctx context.Context, repo, commit string) (ci delivery.CI, err error) {
	commit = url.PathEscape(commit)
	runs, err := pages(ctx, a, repo, "/actions/runs?head_sha="+commit, func(p *struct {
		Total int   `json:"total_count"`
		Runs  []run `json:"workflow_runs"`
	}) ([]run, int) {
		return p.Runs, p.Total
	})
	if err != nil {
		return ci, err
	}
	checks, err := pages(ctx, a, repo, "/commits/"+commit+"/check-runs?filter=latest", func(p *struct {
		Total  int     `json:"total_count"`
		Checks []check `json:"check_runs"`
	}) ([]check, int) {
		return p.Checks, p.Total
	})
	if err != nil {
		return ci, err
	}
	type status struct {
		Context     string    `json:"context"`
		State       string    `json:"state"`
		Description string    `json:"description"`
		URL         string    `json:"target_url"`
		CreatedAt   time.Time `json:"created_at"`
	}
	statuses, err := pages(ctx, a, repo, "/commits/"+commit+"/status?", func(p *struct {
		Total    int      `json:"total_count"`
		Statuses []status `json:"statuses"`
	}) ([]status, int) {
		return p.Statuses, p.Total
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
	var failed []run
	for _, r := range newest(runs) {
		began(r.CreatedAt)
		if r.Status != "completed" {
			ci.Pending = true
		} else if !good(r.Conclusion) {
			failed = append(failed, r)
		}
	}
	for _, c := range checks {
		if c.App.Slug == "github-actions" {
			continue // they belong to the runs
		}
		if c.StartedAt != nil {
			began(*c.StartedAt)
		}
		if c.Status != "completed" {
			ci.Pending = true
		} else if !good(c.Conclusion) {
			ci.Failed = append(ci.Failed, failure(c.Name, c.Conclusion, c.URL, strings.TrimSpace(c.Output.Title+"\n"+c.Output.Summary)))
		}
	}
	for _, s := range statuses {
		began(s.CreatedAt)
		switch s.State {
		case "pending":
			ci.Pending = true
		case "success":
		default:
			ci.Failed = append(ci.Failed, failure(s.Context, s.State, s.URL, s.Description))
		}
	}
	if first.IsZero() || a.clock.Now().Before(first.Add(settle)) {
		ci.Pending = true
	}
	if ci.Pending {
		// Nobody needs the logs before all have ended.
		return delivery.CI{Pending: true}, nil
	}
	for _, r := range failed {
		found, err := a.explain(ctx, repo, r)
		if err != nil {
			return delivery.CI{}, err
		}
		ci.Failed = append(ci.Failed, found...)
	}
	return ci, nil
}

// newest leaves the newest run of each workflow for each kind of event, without triage.
func newest(runs []run) (out []run) {
	type key struct {
		workflow int64
		event    string
	}
	last := map[key]int{}
	for _, r := range runs {
		// The path can end with @ and a branch.
		file, _, _ := strings.Cut(path.Base(r.Path), "@")
		if slices.Contains(triage, file) {
			continue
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

// explain returns a finding for each failed job of a run, with the end of its log.
func (a *App) explain(ctx context.Context, repo string, r run) (out runner.Findings, err error) {
	jobs, err := pages(ctx, a, repo, fmt.Sprintf("/actions/runs/%d/jobs?filter=latest", r.ID), func(p *struct {
		Total int   `json:"total_count"`
		Jobs  []job `json:"jobs"`
	}) ([]job, int) {
		return p.Jobs, p.Total
	})
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if good(j.Conclusion) {
			continue
		}
		log, err := a.log(ctx, repo, j.ID)
		if err != nil { // logs expire, and a job that never began has none
			log = ""
		}
		out = append(out, failure(r.Name+" / "+j.Name, j.Conclusion, j.URL, excerpt(log)))
	}
	if len(out) == 0 {
		out = runner.Findings{failure(r.Name, r.Conclusion, r.URL, "No job of "+r.Path+" ran.")}
	}
	return out, nil
}

// log returns the log of a job. GitHub sends its address, which needs no token.
func (a *App) log(ctx context.Context, repo string, job int64) (string, error) {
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
