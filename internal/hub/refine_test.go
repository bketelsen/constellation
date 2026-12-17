package hub_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// refined is a refinement of the issue web#7, whose first task is queued.
func (f *fixture) refined() store.Refinement {
	f.t.Helper()
	ctx := context.Background()
	id, err := f.db.BeginRefinement(ctx, store.Refinement{Project: "web", Repo: "acme/web", Base: "main", Issue: 7, Title: "Menu", Body: "It\u200b is open.", By: "bob", Digest: "d", Keeps: "\n\n> It is open.", Browser: "phone"}, round, store.Change{})
	f.ok(err)
	r, err := f.db.Refinement(ctx, id)
	f.ok(err)
	return r
}

var round = store.DeliveryTask{Task: api.NewTask{Project: "web", AgentID: "refiner", Prompt: "Read.", Model: sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}}},
	Step: runner.Step{Base: "main", Branch: "constellation/refine"}}

// The page gets each state of a refinement, and the other pages say that there is one.
func TestThePageOfARefinement(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers, func(c *hub.Config) { c.Issues, c.Deliveries = &desk{}, &engine{} })
	f.admit("Title", "why") // which makes the project
	phone := with(f.pair("phone"))
	get := func(path string, v any) int {
		t.Helper()
		resp := f.fromPage("GET", path, "", phone)
		if resp.StatusCode == http.StatusOK {
			f.ok(json.NewDecoder(resp.Body).Decode(v))
		}
		return resp.StatusCode
	}
	r := f.refined()
	page := func() (out api.Refinement) {
		t.Helper()
		if got := get("/v1/refinements/"+r.ID, &out); got != 200 {
			t.Fatalf("status %d", got)
		}
		var home api.Home
		if got := get("/v1/home", &home); got != 200 || len(home.Refinements) != 1 || home.Refinements[0].State != out.State || string(home.Refinements[0].ID) != r.ID {
			t.Errorf("the home page has %+v, and its own page %s", home.Refinements, out.State)
		}
		return out
	}
	if got := page(); got.State != api.RefinementStateWorking || got.Repo != "acme/web" || got.Number != 7 || got.Body != "It\u200b is open." || *got.Keeps != "\n\n> It is open." || len(got.Rounds) != 1 || got.Rounds[0].Note != nil {
		t.Errorf("%+v", got)
	}
	ctx := context.Background()
	token, _, err := auth.NewRunner(ctx, f.db, "box", store.Trust{Isolation: "sandbox"})
	f.ok(err)
	ends := func(result *runner.StepResult, summary string) api.Refinement {
		t.Helper()
		now, err := f.db.Refinement(ctx, r.ID)
		f.ok(err)
		task := now.Rounds[len(now.Rounds)-1].Task
		until := f.clock.Now().Add(time.Minute)
		offer, err := f.db.Lease(ctx, task.ID, task.Spec.ProjectVersion, token, until)
		f.ok(err)
		_, err = f.db.Accept(ctx, token, string(offer.LeaseID), until)
		f.ok(err)
		done := &runner.TaskDone{LeaseID: offer.LeaseID, Status: runner.TaskDoneStatusDone, Artifacts: []string{}, Summary: summary, Result: result}
		if result == nil {
			done.Status = runner.TaskDoneStatusFailed
		}
		f.ok(f.db.Finish(ctx, token, done))
		return page()
	}
	again := func(n int, note string) {
		t.Helper()
		f.ok(f.db.AnswerRefinement(ctx, r.ID, n, note, round, store.Change{}))
	}
	if got := ends(&runner.StepResult{Kind: runner.StepKindRefine, Blocked: new("Why\u202e?")}, ""); got.State != api.RefinementStateAsks || *got.Rounds[0].Questions != `Why\u202e?` {
		t.Errorf("%+v", got)
	}
	again(1, "Because.")
	if got := ends(&runner.StepResult{Kind: runner.StepKindRefine, Title: new("Close\nit"), Body: new("a\u200bb")}, ""); got.State != api.RefinementStateDraft || *got.Rounds[1].Note != "Because." || *got.Rounds[1].Title != "Close it" || *got.Rounds[1].Text != `a\u200bb` {
		t.Errorf("%+v", got)
	}
	again(2, "Shorter.")
	if got := ends(nil, "the model is away"); got.State != api.RefinementStateFailed || *got.Rounds[2].Failed != "the model is away" {
		t.Errorf("%+v", got)
	}
	again(3, "")
	if got := ends(&runner.StepResult{Kind: runner.StepKindPlan, Plan: new("x")}, ""); got.State != api.RefinementStateFailed || !strings.Contains(*got.Rounds[3].Failed, "neither questions nor a draft") {
		t.Errorf("%+v", got)
	}
	f.ok(f.db.EndRefinement(ctx, r.ID, true, "Close it", "New.", store.Change{}))
	var out api.Refinement
	if got := get("/v1/refinements/"+r.ID, &out); got != 200 || out.State != api.RefinementStateUpdated || len(out.Rounds) != 4 {
		t.Errorf("status %d, %+v", got, out)
	}
	var home api.Home
	if get("/v1/home", &home); len(home.Refinements) != 0 {
		t.Errorf("%+v", home.Refinements)
	}
	if got := get("/v1/refinements/none", &out); got != 404 {
		t.Errorf("status %d", got)
	}
}

// Only a paired browser changes a refinement. With 409 and 502 its page stops, with 500 it asks again.
func TestWhoRefines(t *testing.T) {
	e := &desk{}
	f := start(t, hub.Limits{}, withBrowsers, func(c *hub.Config) { c.Issues, c.Deliveries = e, &engine{} })
	f.admit("Title", "why")
	e.refined = f.refined().ID
	phone, client, id, digest := with(f.pair("phone")), f.client("cli"), string(newID()), strings.Repeat("a", 64)
	token := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+client); r.Header.Del("Origin") }
	change := `,"changeId":"` + id + `"}`
	base := "/v1/refinements/" + e.refined
	for _, c := range []struct {
		path, body, want string
		bad              []string
	}{
		{"/v1/issues/web/7/refine", `{"digest":"` + digest + `"` + change, fmt.Sprintf("refine %+v", delivery.Start{Project: "web", Number: 7, Digest: digest, Browser: "phone", ChangeID: id}), []string{`{"digest":"a"` + change}},
		{base + "/answer", `{"round":2,"note":"a"` + change, "answer " + e.refined + ` 2 "a" ` + id, []string{`{"note":"a"` + change, `{"round":1,"note":"` + strings.Repeat("a", 10_001) + `"` + change}},
		{base + "/answer", `{"round":2` + change, "answer " + e.refined + ` 2 "" ` + id, nil},
		{base + "/update", `{"title":"t","text":" a\n","start":true` + change, fmt.Sprintf("update %+v", delivery.Update{ID: e.refined, Title: "t", Text: " a\n", Start: true, Browser: "phone", ChangeID: id}),
			[]string{`{"title":"t","text":"a"` + change, `{"title":"a\nb","text":"a","start":true` + change, `{"title":" ","text":"a","start":true` + change}},
		{base + "/end", `{"changeId":"` + id + `"}`, "end " + e.refined + " " + id, []string{`{}`}},
	} {
		e.changes, e.err = nil, nil
		for _, bad := range c.bad {
			if got := f.fromPage("POST", c.path, bad, phone).StatusCode; got != 400 {
				t.Errorf("%s %s: status %d", c.path, bad, got)
			}
		}
		if got := f.fromPage("POST", c.path, c.body, token).StatusCode; got != 403 {
			t.Errorf("%s with a client token: status %d", c.path, got)
		}
		if len(e.changes) != 0 {
			t.Errorf("%s: %q", c.path, e.changes)
		}
		if got := f.fromPage("POST", c.path, c.body, phone).StatusCode; got != 200 || !slices.Equal(e.changes, []string{c.want}) {
			t.Errorf("%s: status %d, %q, want %q", c.path, got, e.changes, c.want)
		}
		for err, want := range map[error]int{delivery.ErrIssueChanged: 409, delivery.ErrIssueMoved: 409, delivery.ErrNoIssue: 409, delivery.ErrNoAnswer: 409, delivery.ErrTooLong: 409, delivery.ErrOnlyUpdated: 409, delivery.ErrUpdateLost: 409, delivery.ErrDelivered: 409,
			store.ErrRefinementMoved: 409, store.ErrNoRefinement: 409, store.ErrOtherChange: 409, fmt.Errorf("%w: %w", delivery.ErrUnsure, delivery.ErrNoIssue): 500, errors.New("GitHub is down"): 502} {
			if e.err = err; f.fromPage("POST", c.path, c.body, phone).StatusCode != want {
				t.Errorf("%s: %v is not %d", c.path, err, want)
			}
		}
	}
	if got := f.fromPage("GET", base, "", token).StatusCode; got != 403 {
		t.Errorf("a client token reads it: status %d", got)
	}
}

// The runner of a refinement can read the repository of its issue, and never push.
func TestTheAccessOfARefinement(t *testing.T) {
	var asked []string
	f := start(t, hub.Limits{Global: 1, Owner: 1, Project: 1}, withBrowsers, func(c *hub.Config) {
		c.Issues, c.Deliveries = &desk{}, &engine{}
		c.GitAccess = func(_ context.Context, repo string, push bool) (runner.GitAccess, error) {
			asked = append(asked, fmt.Sprint(repo, push))
			return runner.GitAccess{Url: "https://github.com/acme/web.git", Token: "t", AuthorName: "a", AuthorEmail: "e"}, nil
		}
	})
	f.admit("Title", "why")
	m := f.connected("box", 1)
	task := f.refined().Rounds[0].Task
	f.hub.Wake()
	lease := m.accept(task.ID).LeaseID
	for push, want := range map[bool]int{false: 200, true: 403} {
		if got, body := f.access(m.token, lease, push); got != want {
			t.Errorf("push %t: %d %s", push, got, body)
		}
	}
	if !slices.Equal(asked, []string{"acme/webfalse"}) {
		t.Errorf("%q", asked)
	}
	// No delivery would start it again, so the task can be cancelled as any other.
	if _, step, err := f.db.TaskSummary(context.Background(), task.ID); err != nil || step {
		t.Errorf("a step of a delivery: %t, %v", step, err)
	}
}
