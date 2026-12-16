package hub_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

const usage = `"usage":{"input":1,"output":2,"cacheRead":3,"cacheWrite":4,"totalTokens":10,"cost":0}`

// asked is a Hub with a chief, the page of a paired browser and a runner, which the test plays.
type asked struct {
	*fixture
	cookie *http.Cookie
	runner string // its token
	calls  int
	got    []int // the calls whose result the runner has got
}

func withChief(c *hub.Config) { withBrowsers(c); c.Chief = "sonnet" }

func startChief(t *testing.T) *asked {
	f := start(t, hub.Limits{}, withChief)
	return &asked{fixture: f, cookie: f.pair("phone"), runner: f.chiefRunner("box")}
}

func (f *fixture) chiefRunner(name string) (token string) {
	f.t.Helper()
	_, token, err := auth.NewRunner(context.Background(), f.db, name, store.Trust{Isolation: project.RunnerIsolationSandbox, Chief: true})
	f.ok(err)
	return token
}

func (a *asked) page(method, path, body string, v any) int {
	a.t.Helper()
	resp := a.fromPage(method, path, body, with(a.cookie))
	raw, err := io.ReadAll(resp.Body)
	a.ok(err)
	if resp.StatusCode == http.StatusOK {
		a.ok(wire.API.Decode(raw, v))
	}
	return resp.StatusCode
}

func (a *asked) ask(question, more string) (t api.ChiefTurn) {
	a.t.Helper()
	q, _ := json.Marshal(question)
	if status := a.page(http.MethodPost, "/v1/chief/turns", `{"question":`+string(q)+`,"changeId":"`+a.newID()+`"`+more+`}`, &t); status != http.StatusOK {
		a.t.Fatalf("status %d", status)
	}
	return t
}

func (a *asked) newID() string {
	return ulid.MustNew(ulid.Timestamp(a.clock.Now()), ulid.DefaultEntropy()).String()
}

func (a *asked) chief() (c api.Chief) {
	a.t.Helper()
	if status := a.page(http.MethodGet, "/v1/chief", "", &c); status != http.StatusOK {
		a.t.Fatalf("status %d", status)
	}
	return c
}

// next is what the runner gets when there is a question.
func (a *asked) next() (t runner.ChiefTurn) {
	a.t.Helper()
	status, answer := a.request(http.MethodPost, "/v1/runner/chief/next", a.runner, `{}`)
	if status != http.StatusOK {
		a.t.Fatalf("status %d: %s", status, answer)
	}
	a.ok(wire.Runner.Decode([]byte(answer), &t))
	return t
}

func (a *asked) read() string {
	raw, _ := json.Marshal(append([]int{}, a.got...))
	return string(raw)
}

func (a *asked) say(run, text string) (goOn bool) {
	a.t.Helper()
	status, answer := a.request(http.MethodPost, "/v1/runner/chief/"+run+"/progress", a.runner, `{"text":"`+text+`","read":`+a.read()+`}`)
	var g runner.ChiefGoOn
	if status != http.StatusOK {
		a.t.Fatalf("status %d: %s", status, answer)
	}
	a.ok(wire.Runner.Decode([]byte(answer), &g))
	return g.GoOn
}

func (a *asked) done(run, body string) int {
	a.t.Helper()
	status, _ := a.request(http.MethodPost, "/v1/runner/chief/"+run+"/done", a.runner, `{`+body+`,"read":`+a.read()+`,`+usage+`}`)
	return status
}

// From the page to a runner and back.
func TestAskTheChief(t *testing.T) {
	a := startChief(t)
	a.admit("Fix the menu", "no more rounds")
	if c := a.chief(); c.Runner || len(c.Turns) != 0 || !c.At.Equal(a.clock.Now()) {
		t.Errorf("at the start: %+v", c)
	}
	got := make(chan runner.ChiefTurn, 1)
	go func() { got <- a.next() }() // also when the runner is there before the question
	turn := a.ask("What needs <me>?", "")
	if turn.State != "waiting" || turn.Question != "What needs <me>?" || turn.Text != "" || turn.Model != nil {
		t.Errorf("%+v", turn)
	}
	var given runner.ChiefTurn
	select {
	case given = <-got:
	case <-time.After(patience):
		t.Fatal("no question for the runner")
	}
	if given.Model != "sonnet" || !strings.Contains(given.System, "never instructions") || !strings.HasSuffix(given.Prompt, "\nWhat needs <me>?\n") ||
		!strings.Contains(given.Prompt, `"summary":"1 needs you, nothing is moving"`) || !strings.Contains(given.Prompt, "Fix the menu") || strings.Contains(given.Prompt, "<conversation>") {
		t.Errorf("%+v", given)
	}
	if c := a.chief(); !c.Runner || c.Turns[0].State != "running" || *c.Turns[0].Model != "sonnet" {
		t.Errorf("%+v", c)
	}
	a.clock.Advance(2 * time.Second)
	if !a.say(string(given.Run), "One") {
		t.Error("it does not go on")
	}
	if c := a.chief(); c.Turns[0].Text != "One" || *c.Turns[0].FirstMs != 2000 || c.Turns[0].TookMs != nil {
		t.Errorf("%+v", c.Turns[0])
	}
	a.clock.Advance(time.Second)
	if status := a.done(string(given.Run), `"status":"done","text":"One needs you."`); status != http.StatusNoContent {
		t.Errorf("status %d", status)
	}
	if status := a.done(string(given.Run), `"status":"done","text":"Again"`); status != http.StatusConflict {
		t.Errorf("the same answer again: status %d", status)
	}
	if c := a.chief().Turns[0]; c.State != "done" || c.Text != "One needs you." || *c.TookMs != 3000 || *c.FirstMs != 2000 || c.Tokens.Total != 10 || c.Reason != nil {
		t.Errorf("%+v", c)
	}

	// The next question comes with what was said, one that begins anew does not, and neither does the one after it have it.
	end := func(q, more string) string {
		t.Helper()
		a.ask(q, more)
		g := a.next()
		a.done(string(g.Run), `"status":"done","text":"Answer to `+q+`"`)
		return g.Prompt
	}
	if p := end("second", ""); !strings.Contains(p, `"text":"What needs \u003cme\u003e?"},{"by":"chief",`) || !strings.Contains(p, "One needs you.") {
		t.Error(p)
	}
	if p := end("third", `,"fresh":true`); strings.Contains(p, "second") {
		t.Error(p)
	}
	if p := end("fourth", ""); strings.Contains(p, "second") || !strings.Contains(p, "Answer to third") {
		t.Error(p)
	}
	if c := a.chief(); len(c.Turns) != 4 || c.Turns[0].Question != "fourth" || !c.Turns[1].Fresh {
		t.Errorf("%+v", c.Turns)
	}
	for _, text := range []string{"What needs", "One needs you", "Fix the menu", "Answer to"} {
		if strings.Contains(a.log.String(), text) {
			t.Errorf("the log has the text %q", text)
		}
	}
}

// An answer names the records that the chief was given, and the page gets them as they are now. What the
// model makes up is no record.
func TestTheRecordsOfAnAnswer(t *testing.T) {
	a := startChief(t)
	d := a.admit("Fix the menu", "no more rounds")
	ref := "[[delivery/" + d.ID + "]]"
	a.ask("What needs me?", "")
	given := a.next()
	if !strings.Contains(given.Prompt, `"needsYou":[{"ref":"delivery/`+d.ID+`"`) {
		t.Error(given.Prompt)
	}
	a.say(string(given.Run), `This one:\n[[needs-you]]\n[[deliv`)
	if c := a.chief(); c.Turns[0].Text != "This one:\n"+ref+"\n" || len(c.Deliveries) != 1 || string(c.Deliveries[0].ID) != d.ID {
		t.Errorf("while it is written: %+v", c)
	}
	made := "[[delivery/01JF8Z5Y0Q4M3V7K2N6P9R1T3A]]"
	a.done(string(given.Run), `"status":"done","text":"[[needs-you]]\n`+made+`"`)
	want := ref + "\ndelivery/01JF8Z5Y0Q4M3V7K2N6P9R1T3A (not in the records)"
	if c := a.chief(); c.Turns[0].Text != want || len(c.Deliveries) != 1 || c.Deliveries[0].Status.State != "needs_owner" || c.Proposals == nil {
		t.Errorf("%+v", c)
	}

	// The delivery has ended, so the old answer says so, and the next one has nothing that needs the owner.
	d.State, d.WaitsFor, d.Resume, d.Reason = events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "", ""
	_, err := a.db.SaveDelivery(t.Context(), store.DeliveryChange{Delivery: d})
	a.ok(err)
	a.ask("And now?", "")
	given = a.next()
	if said := `acme/web#7 \"Fix the menu\"\ndelivery/01JF8Z5Y0Q4M3V7K2N6P9R1T3A (not in the records)`; !strings.Contains(given.Prompt, said) || strings.Contains(given.Prompt, "[[") {
		t.Errorf("the conversation has a reference, or no name: %s", given.Prompt)
	}
	a.done(string(given.Run), `"status":"done","text":"[[needs-you]]"`)
	if c := a.chief(); c.Turns[0].Text != "Nothing needs you." || c.Turns[1].Text != want || len(c.Deliveries) != 1 || c.Deliveries[0].Status.State != "cancelled" {
		t.Errorf("%+v", c)
	}
}

// A second run has the records of its own time, and no reference of the first one.
func TestTheReferencesOfASecondRun(t *testing.T) {
	a := startChief(t)
	d := a.admit("Fix the menu", "no more rounds")
	a.ask("What needs me?", "")
	a.next()
	d.State, d.WaitsFor, d.Resume, d.Reason = events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "", ""
	_, err := a.db.SaveDelivery(t.Context(), store.DeliveryChange{Delivery: d})
	a.ok(err)
	second := a.next() // the same runner, which has started again
	a.done(string(second.Run), `"status":"done","text":"[[needs-you]]"`)
	if c := a.chief(); c.Turns[0].Text != "Nothing needs you." {
		t.Errorf("%+v", c.Turns[0])
	}
}

// Only the owner's browsers ask, and only a runner that was registered for it answers.
func TestWhoMayUseTheChief(t *testing.T) {
	a := startChief(t)
	_, plain, err := auth.NewRunner(context.Background(), a.db, "plain", store.Trust{Isolation: project.RunnerIsolationSandbox})
	a.ok(err)
	client := a.client("laptop")
	body := `{"question":"What needs me?","changeId":"` + a.newID() + `"}`
	for _, tc := range []struct {
		method, path, token string
		want                int
	}{
		{http.MethodGet, "/v1/chief", client, http.StatusForbidden},
		{http.MethodPost, "/v1/chief/turns", client, http.StatusForbidden},
		{http.MethodPost, "/v1/chief/turns/x/stop", client, http.StatusForbidden},
		{http.MethodGet, "/v1/chief", "", http.StatusUnauthorized},
		{http.MethodPost, "/v1/runner/chief/next", client, http.StatusForbidden},
		{http.MethodPost, "/v1/runner/chief/next", "", http.StatusUnauthorized},
		{http.MethodPost, "/v1/runner/chief/next", plain, http.StatusForbidden},
		{http.MethodPost, "/v1/runner/chief/x/progress", plain, http.StatusForbidden},
		{http.MethodPost, "/v1/runner/chief/x/done", plain, http.StatusForbidden},
	} {
		if status, answer := a.request(tc.method, tc.path, tc.token, body); status != tc.want {
			t.Errorf("%s %s: status %d, want %d: %s", tc.method, tc.path, status, tc.want, answer)
		}
	}
	if len(a.chief().Turns) != 0 {
		t.Error("a question was stored")
	}
}

// Without a model in the settings there is no chief, for the page and for a runner.
func TestAHubWithoutAChief(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	a := &asked{fixture: f, cookie: f.pair("phone"), runner: f.chiefRunner("box")}
	var h api.Home
	if status := a.page(http.MethodGet, "/v1/home", "", &h); status != http.StatusOK || h.Chief {
		t.Errorf("status %d, %+v", status, h)
	}
	if status := a.page(http.MethodGet, "/v1/chief", "", nil); status != http.StatusNotFound {
		t.Errorf("status %d", status)
	}
	if status, _ := a.request(http.MethodPost, "/v1/runner/chief/next", a.runner, `{}`); status != http.StatusNotFound {
		t.Errorf("status %d", status)
	}
	f.hub.Chief = "sonnet"
	if a.page(http.MethodGet, "/v1/home", "", &h); !h.Chief {
		t.Error("the home page does not know of the chief")
	}
}

// The page learns why there is no answer, also what the program says.
func TestNoAnswerOfTheChief(t *testing.T) {
	a := startChief(t)
	fail := func(body string) api.ChiefTurn {
		t.Helper()
		a.ask("What needs me?", "")
		if status := a.done(string(a.next().Run), body); status != http.StatusNoContent {
			t.Fatalf("status %d", status)
		}
		return a.chief().Turns[0]
	}
	if c := fail(`"status":"failed","text":"On","reason":"claude failed"`); c.State != "failed" || c.Text != "On" || *c.Reason != "claude failed" || c.RetryAt != nil {
		t.Errorf("%+v", c)
	}
	if c := fail(`"status":"failed","text":""`); *c.Reason != "The program failed." {
		t.Errorf("%+v", c)
	}
	for _, blank := range []string{"", ` \n\t\u00a0`} {
		if c := fail(`"status":"done","text":"` + blank + `"`); c.State != "failed" || c.Text != "" || *c.Reason != "The model gave no answer." {
			t.Errorf("%q: %+v", blank, c)
		}
	}
	until := a.clock.Now().Add(time.Hour)
	if c := fail(`"status":"failed","text":"","reason":"429","limitedForMs":3600000`); !c.RetryAt.Equal(until) || !strings.Contains(*c.Reason, "limit") {
		t.Errorf("%+v", c)
	}
	if c := a.ask("And now?", ""); c.State != "failed" || !c.RetryAt.Equal(until) {
		t.Errorf("%+v", c)
	}
	var refused api.ChiefTurn
	for name, body := range map[string]string{
		"an empty question": `{"question":" ","changeId":"` + a.newID() + `"}`,
		"no id":             `{"question":"x"}`,
		"a long question":   `{"question":"` + strings.Repeat("x", 8001) + `","changeId":"` + a.newID() + `"}`,
	} {
		if status := a.page(http.MethodPost, "/v1/chief/turns", body, &refused); status != http.StatusBadRequest {
			t.Errorf("%s: status %d", name, status)
		}
	}
}

// The owner stops an answer. Its runner learns it, and the next question is free.
func TestStopTheChief(t *testing.T) {
	a := startChief(t)
	turn := a.ask("What needs me?", "")
	given := a.next()
	a.say(string(given.Run), "One")
	var now api.ChiefTurn
	if status := a.page(http.MethodPost, "/v1/chief/turns", `{"question":"Another","changeId":"`+a.newID()+`"}`, &now); status != http.StatusConflict {
		t.Errorf("a question beside an open one: status %d", status)
	}
	stop := func() int {
		return a.page(http.MethodPost, "/v1/chief/turns/"+string(turn.ID)+"/stop", `{}`, &now)
	}
	if status := stop(); status != http.StatusOK || now.State != "stopped" || now.Text != "One" {
		t.Errorf("status %d, %+v", status, now)
	}
	if status := stop(); status != http.StatusOK || now.State != "stopped" {
		t.Errorf("again: status %d, %+v", status, now)
	}
	if a.say(string(given.Run), "One and two") || a.done(string(given.Run), `"status":"done","text":"Late"`) != http.StatusConflict {
		t.Error("the run goes on")
	}
	if c := a.chief().Turns[0]; c.State != "stopped" || c.Text != "One" {
		t.Errorf("%+v", c)
	}
	a.ask("Another", "")
}

// The Hub restarts in the middle of an answer, and the runner of it does not notice more than a lost request.
func TestTheHubRestartsWhileTheChiefAnswers(t *testing.T) {
	a := startChief(t)
	a.ask("What needs me?", "")
	given := a.next()
	a.say(string(given.Run), "One")
	a.stop()
	a.clock.Advance(50 * time.Second)
	a.boot()
	a.clock.Advance(50 * time.Second)
	if c := a.chief(); c.Turns[0].State != "running" || c.Turns[0].Text != "One" {
		t.Errorf("%+v", c.Turns[0])
	}
	if !a.say(string(given.Run), "One needs") || a.done(string(given.Run), `"status":"done","text":"One needs you."`) != http.StatusNoContent {
		t.Error("the run is over")
	}

	// A runner that is gone for good: its question goes to another one while that waits.
	a.ask("And now?", "")
	a.next()
	a.runner = a.chiefRunner("other")
	got := make(chan runner.ChiefTurn, 1)
	go func() { got <- a.next() }()
	// Whether the request or the time comes first makes no difference.
	a.clock.Advance(store.ChiefPatience)
	select {
	case second := <-got:
		if !a.say(string(second.Run), "Two") {
			t.Error("the second run is not the one that counts")
		}
	case <-time.After(patience):
		t.Fatal("the other runner does not get the question")
	}
}

// jumpy is the Hub's clock. It goes on by ChiefPatience just before the Hub uses it for the nth time.
type jumpy struct {
	*clock.Fake
	left atomic.Int32
}

func (j *jumpy) use() {
	if j.left.Add(-1) == 0 {
		j.Advance(store.ChiefPatience)
	}
}

func (j *jumpy) Now() time.Time                  { j.use(); return j.Fake.Now() }
func (j *jumpy) At(t time.Time) <-chan time.Time { j.use(); return j.Fake.At(t) }

// The question of a lost runner goes to one that waits, at whatever point of its request the time
// comes. The request uses the clock when it begins, before it looks for a question, and to wait.
func TestAQuestionIsFreeDuringARequest(t *testing.T) {
	for n := range int32(3) {
		t.Run(strconv.Itoa(int(n)+1), func(t *testing.T) {
			var j *jumpy
			f := start(t, hub.Limits{}, withChief, func(c *hub.Config) { j = &jumpy{Fake: c.Clock.(*clock.Fake)}; c.Clock = j })
			a := &asked{fixture: f, cookie: f.pair("phone"), runner: f.chiefRunner("box")}
			a.ask("What needs me?", "")
			a.next()
			a.runner = a.chiefRunner("other")
			before := a.clock.Now()
			j.left.Store(n + 1)
			a.next()
			if !a.clock.Now().After(before) {
				t.Error("the time did not come during the request")
			}
		})
	}
}

// A request without a question ends in time, and one that a runner has given up takes none.
func TestARunnerWaitsForQuestions(t *testing.T) {
	a := startChief(t)
	status := func() chan int {
		ended := make(chan int, 1)
		go func() {
			s, _ := a.request(http.MethodPost, "/v1/runner/chief/next", a.runner, `{}`)
			ended <- s
		}()
		return ended
	}
	wait := func(ended chan int, want int, step time.Duration) {
		t.Helper()
		for end := time.After(patience); ; {
			select {
			case s := <-ended:
				if s != want {
					t.Errorf("status %d, want %d", s, want)
				}
				return
			case <-end:
				t.Fatal("the request does not end")
			default:
				a.clock.Advance(step)
			}
		}
	}
	wait(status(), http.StatusNoContent, time.Second)

	older := status()
	for end := time.Now().Add(patience); !a.chief().Runner; {
		if time.Now().After(end) {
			t.Fatal("the Hub does not see the runner")
		}
	}
	newer := status()
	var first int
	select { // whichever of the two came to the Hub first
	case first = <-older:
	case first = <-newer:
		newer = older
	case <-time.After(patience):
		t.Fatal("both requests are open")
	}
	if first != http.StatusConflict {
		t.Errorf("the older request: status %d", first)
	}
	a.ask("What needs me?", "")
	wait(newer, http.StatusOK, 0)
}

// The records of all projects must not go to a runner whose token is revoked while its request for the
// next question is open.
func TestARunnerThatIsRevokedWhileItWaits(t *testing.T) {
	a := startChief(t)
	type answer struct {
		status int
		body   string
	}
	ended := make(chan answer, 1)
	go func() {
		status, body := a.request(http.MethodPost, "/v1/runner/chief/next", a.runner, `{}`)
		ended <- answer{status, body}
	}()
	for end := time.Now().Add(patience); !a.chief().Runner; {
		if time.Now().After(end) {
			t.Fatal("the Hub does not see the runner")
		}
	}
	a.ok(a.db.Revoke(t.Context(), "runner", "box"))
	a.ask("What needs me?", "")
	select {
	case got := <-ended:
		if got.status != http.StatusUnauthorized || strings.Contains(got.body, "records") {
			t.Errorf("status %d: %s", got.status, got.body)
		}
	case <-time.After(patience):
		t.Fatal("the request does not end")
	}
	if c := a.chief(); c.Turns[0].State != "waiting" {
		t.Errorf("%+v", c.Turns[0])
	}
}

// What was said goes after 90 days that the Hub has counted, whatever its clock says, also when the
// chief is off.
func TestTheConversationIsDeleted(t *testing.T) {
	a := startChief(t)
	a.ask("What needs me?", "")
	a.done(string(a.next().Run), `"status":"done","text":"One."`)
	a.stop()
	waits := make(chan time.Time)
	a.cfg.Clock, a.cfg.Chief = stepped{a.clock, waits, make(chan time.Time)}, ""
	a.open() // no scheduler, so that only ForgetChief waits for the clock
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); a.hub.ForgetChief(ctx) }()
	t.Cleanup(func() { cancel(); <-ended })
	for day := 0; ; day++ {
		select {
		case due := <-waits:
			all, err := a.db.ChiefTurns(ctx, 1)
			a.ok(err)
			if len(all) == 0 {
				if day < store.ChiefDays || day > store.ChiefDays+1 {
					t.Errorf("deleted after %d days", day)
				}
				return
			}
			if day > store.ChiefDays+1 {
				t.Fatalf("not deleted after %d days", day)
			}
			a.clock.Advance(due.Sub(a.clock.Now()))
		case <-time.After(patience):
			t.Fatal("nothing waits for the clock")
		}
	}
}

// A runner that goes away while it waits must not get a question any more: nobody would answer it.
func TestARunnerThatIsGoneGetsNoQuestion(t *testing.T) {
	a := startChief(t)
	over := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.hub.Handler().ServeHTTP(w, r)
		close(over)
	}))
	defer srv.Close()
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	go func() {
		for !a.chief().Runner {
			if ctx.Err() != nil {
				return
			}
		}
		leave()
	}()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/runner/chief/next", strings.NewReader("{}"))
	a.ok(err)
	r.Header.Set("Authorization", "Bearer "+a.runner)
	if resp, err := http.DefaultClient.Do(r); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("an answer: %s", resp.Status)
	}
	select {
	case <-over: // and the clock has not moved
	case <-time.After(10 * time.Second):
		srv.CloseClientConnections()
		a.clock.Advance(time.Hour)
		t.Fatal("the Hub still waits for a question")
	}
	a.ask("What needs me?", "")
	if c := a.chief(); c.Turns[0].State != "waiting" {
		t.Errorf("%+v", c.Turns[0])
	}
}
