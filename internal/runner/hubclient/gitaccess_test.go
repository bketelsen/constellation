package hubclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// A commit that was pushed reaches the Hub however the task ended, so that the delivery
// goes on from there.
func TestPushedCommitIsReported(t *testing.T) {
	head := runner.Commit(strings.Repeat("a", 40))
	title := "T"
	for name, tc := range map[string]struct {
		result hubclient.Result
		err    error
		cancel bool
		status runner.TaskDoneStatus
		title  bool
	}{
		"done":                            {hubclient.Result{Status: "done", Step: &runner.StepResult{Kind: "code", Head: &head, Title: &title}}, nil, false, "done", true},
		"failed":                          {hubclient.Result{Step: &runner.StepResult{Kind: "code", Head: &head}}, errors.New("no"), false, "failed", false},
		"done, but cancelled just before": {hubclient.Result{Status: "done", Step: &runner.StepResult{Kind: "code", Head: &head, Title: new("t"), Body: new("b")}}, nil, true, "cancelled", true},
		"cancelled":                       {hubclient.Result{Step: &runner.StepResult{Kind: "code", Head: &head}}, hubclient.ErrCancelled, true, "cancelled", false},
		"not sendable":                    {hubclient.Result{Status: "done", Step: &runner.StepResult{Kind: "code", Head: &head, Title: new(strings.Repeat("x", 300))}}, nil, false, "failed", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFence(t)
			run := f.take(time.Hour)
			lease := expect[runner.LeaseAccept](f.p).LeaseID
			if tc.cancel {
				f.p.send(runner.TaskCancel{LeaseID: lease})
				get(t, run.ctx.Done(), "end of the task")
			}
			run.end(tc.result, tc.err)
			done := expect[runner.TaskDone](f.p)
			if done.Status != tc.status || done.Result == nil || done.Result.Head == nil || *done.Result.Head != head || (done.Result.Title != nil) != tc.title {
				t.Errorf("%+v with %+v", done, done.Result)
			}
		})
	}
}

// The Hub learns of a limit only beside a failure: what is done or cancelled needs no
// other model.
func TestALimitIsReported(t *testing.T) {
	for name, tc := range map[string]struct {
		result hubclient.Result
		err    error
		cancel bool
		ms     int
	}{
		"failed":    {hubclient.Result{LimitedUntil: epoch.Add(time.Hour)}, errors.New("used up"), false, 3600_000},
		"over":      {hubclient.Result{LimitedUntil: epoch.Add(-time.Hour)}, errors.New("used up"), false, 1},
		"no limit":  {hubclient.Result{}, errors.New("no"), false, 0},
		"done":      {hubclient.Result{Status: "done", LimitedUntil: epoch.Add(time.Hour)}, nil, false, 0},
		"cancelled": {hubclient.Result{LimitedUntil: epoch.Add(time.Hour)}, hubclient.ErrCancelled, true, 0},
	} {
		f := newFence(t)
		run := f.take(time.Hour)
		lease := expect[runner.LeaseAccept](f.p).LeaseID
		if tc.cancel {
			f.p.send(runner.TaskCancel{LeaseID: lease})
			get(t, run.ctx.Done(), "end of the task")
		}
		run.end(tc.result, tc.err)
		if done := expect[runner.TaskDone](f.p); (done.LimitedForMs != nil) != (tc.ms > 0) || tc.ms > 0 && *done.LimitedForMs != tc.ms {
			t.Errorf("%s: %+v", name, done)
		}
	}
}

// The runner asks again only when that can help, and shows its token to the Hub alone.
func TestGitAccess(t *testing.T) {
	const good = `{"url":"https://github.com/acme/web.git","token":"ghs_x","authorName":"a","authorEmail":"a@b"}`
	lease := string(newID())
	for name, tc := range map[string]struct {
		answers []int
		body    string
		asked   int
		want    string
	}{
		"at once":       {[]int{200}, good, 1, ""},
		"after trouble": {[]int{502, 503, 200}, good, 3, ""},
		"refused":       {[]int{409}, "does not hold", 1, "409: does not hold"},
		"never":         {[]int{502}, "GitHub is down", 8, "502: GitHub is down"},
		"no access":     {[]int{200}, `{"url":""}`, 1, "wire"},
		"a redirect":    {[]int{307}, "", 1, "307"},
	} {
		t.Run(name, func(t *testing.T) {
			asked := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				if r.Method != http.MethodPost || r.URL.Path != "/hub"+runnerproto.GitAccessPath || r.Header.Get("Authorization") != "Bearer secret" || string(raw) != `{"leaseId":"`+lease+`","push":true}` {
					t.Errorf("%s %s %s", r.Method, r.URL, raw)
				}
				status := tc.answers[min(asked, len(tc.answers)-1)]
				asked++
				w.Header().Set("Location", "/else")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			fake := clock.NewFake(epoch)
			defer move(fake, time.Minute)()
			access, err := hubclient.GitAccess(srv.URL+"/hub", "secret", nil, fake)
			if err != nil {
				t.Fatal(err)
			}
			got, err := access(t.Context(), lease, true)
			if final := tc.asked == 1 && tc.want != ""; errors.Is(err, hubclient.ErrNoAccess) != final {
				t.Errorf("%v: final %t", err, !final)
			}
			if asked != tc.asked || tc.want == "" && (err != nil || got.Token != "ghs_x") || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret")) {
				t.Errorf("%+v, %v after %d requests", got, err, asked)
			}
		})
	}
	if _, err := hubclient.GitAccess("http://hub.example", "secret", nil, clock.Real{}); err == nil {
		t.Error("the token may go over plaintext")
	}
}

// The end of the task ends the waiting.
func TestGitAccessEndsWithTheTask(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer srv.Close()
	ctx, cancel := context.WithCancelCause(t.Context())
	access, err := hubclient.GitAccess(srv.URL, "secret", nil, ending{clock.NewFake(epoch), func() { cancel(hubclient.ErrLeaseLost) }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := access(ctx, string(newID()), false); !errors.Is(err, hubclient.ErrLeaseLost) {
		t.Errorf("%v", err)
	}
}

// ending is a clock on which a wait never ends by itself.
type ending struct {
	*clock.Fake
	wait func()
}

func (e ending) At(time.Time) <-chan time.Time {
	e.wait()
	return nil
}
