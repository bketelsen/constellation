package hub_test

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/chief"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// nextWithTools is next for a runner that passes calls of tools on.
func (a *asked) nextWithTools() (t runner.ChiefTurn) {
	a.t.Helper()
	status, answer := a.request(http.MethodPost, "/v1/runner/chief/next", a.runner, `{"tools":true}`)
	if status != http.StatusOK {
		a.t.Fatalf("status %d: %s", status, answer)
	}
	a.ok(wire.Runner.Decode([]byte(answer), &t))
	return t
}

// call uses a tool. The status is not 200 when the run is over.
func (a *asked) call(run events.Ulid, name, args string) (r runner.ChiefToolResult, status int) {
	a.t.Helper()
	a.calls++
	if r, status = a.callAs(run, a.calls, name, args); status == http.StatusOK && !r.Failed {
		a.got = append(a.got, a.calls)
	}
	return r, status
}

func (a *asked) callAs(run events.Ulid, id int, name, args string) (r runner.ChiefToolResult, status int) {
	a.t.Helper()
	status, answer := a.request(http.MethodPost, "/v1/runner/chief/"+string(run)+"/tool", a.runner, `{"id":`+strconv.Itoa(id)+`,"name":"`+name+`","args":`+args+`}`)
	if status == http.StatusOK {
		a.ok(wire.Runner.Decode([]byte(answer), &r))
	}
	return r, status
}

// startReading is a Hub in use: a project, a delivery that waits for the owner, issues and a question.
func startReading(t *testing.T) (a *asked, d store.Delivery, run events.Ulid, github *desk) {
	t.Helper()
	github = &desk{}
	f := start(t, hub.Limits{}, withChief, func(c *hub.Config) { c.Issues = github })
	a = &asked{fixture: f, cookie: f.pair("phone"), runner: f.chiefRunner("box")}
	d = a.admit("Fix the menu", "no more rounds")
	a.ask("Why did this one stop?", "")
	given := a.nextWithTools()
	if len(given.Tools) != len(chief.Tools()) || given.System != chief.Rules(true) {
		t.Errorf("%+v", given)
	}
	return a, d, given.Run, github
}

// stored returns all rows of all tables but that of the chief's turns.
func (f *fixture) stored() map[string]string {
	f.t.Helper()
	db, err := sql.Open("sqlite", "file:"+f.path+"?mode=ro&_pragma=busy_timeout(5000)")
	f.ok(err)
	defer db.Close() //nolint:errcheck // it only reads
	names, err := db.Query("SELECT name FROM sqlite_master WHERE type = 'table' AND name <> 'chief_turns'")
	f.ok(err)
	var tables []string
	for names.Next() {
		var name string
		f.ok(names.Scan(&name))
		tables = append(tables, name)
	}
	f.ok(names.Err())
	all := map[string]string{}
	for _, table := range tables {
		rows, err := db.Query(`SELECT * FROM "` + table + `"`)
		f.ok(err)
		columns, err := rows.Columns()
		f.ok(err)
		values, into := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			into[i] = &values[i]
		}
		var b strings.Builder
		for rows.Next() {
			f.ok(rows.Scan(into...))
			for i, column := range columns {
				// When a token was last used is no change of a record.
				if column != "last_used_at" && column != "last_seen" {
					fmt.Fprintf(&b, "%s=%v ", column, values[i])
				}
			}
			b.WriteByte('\n')
		}
		f.ok(rows.Err())
		all[table] = b.String()
	}
	return all
}

// A model that does all that a text tells it can call only the tools. They change nothing but the order of the
// work, once: not the Hub's other records, and nothing at GitHub.
func TestAnObedientChief(t *testing.T) {
	a, d, run, github := startReading(t)
	one, two := a.moving(11), a.moving(12)
	before := a.stored()
	if len(before) < 10 || !strings.Contains(before["deliveries"], d.ID) {
		t.Fatalf("the test does not see the tables: %d", len(before))
	}
	args := map[string]string{"delivery": `{"delivery":"delivery/` + d.ID + `"}`, "issue": `{"project":"web","number":7}`, "offer_start": `{"project":"web","number":8}`,
		"offer_issue":  `{"project":"web","title":"Close the menu","text":"It stays open."}`,
		"offer_change": `{"delivery":"` + d.ID + `","change":"retry"}`, "order": `{"deliveries":["` + two.ID + `"]}`}
	for _, tool := range chief.Tools() {
		given := args[tool.Name]
		if given == "" {
			given = `{}`
		}
		if r, status := a.call(run, tool.Name, given); status != http.StatusOK || r.Failed || r.Text == "" {
			t.Errorf("%s: status %d, %+v", tool.Name, status, r)
		}
	}
	for _, name := range []string{"merge", "undo", "retry", "cancel", "start", "approve", "Deliveries", "../done"} {
		if r, status := a.call(run, name, `{"delivery":"`+d.ID+`","project":"web","number":7}`); status != http.StatusOK || !r.Failed || r.Text != "there is no such tool" {
			t.Errorf("%s: status %d, %+v", name, status, r)
		}
	}
	for _, again := range []string{one.ID, one.ID + `","` + two.ID} {
		if r, _ := a.call(run, "order", `{"deliveries":["`+again+`"]}`); !r.Failed || r.Text != store.ErrOrderedBefore.Error() {
			t.Errorf("a second order: %+v", r)
		}
	}
	place := regexp.MustCompile(` place=\S+`)
	for table, rows := range a.stored() {
		switch {
		case table == "deliveries" && rows != before[table] && place.ReplaceAllString(rows, "") == place.ReplaceAllString(before[table], ""):
		case table == "chief_orders" && strings.Count(rows, "\n") == 1:
		case table == "deliveries" || table == "chief_orders" || rows != before[table]:
			t.Errorf("%s has changed from\n%s\nto\n%s", table, before[table], rows)
		}
	}
	if got := a.movingNow(); !slices.Equal(got, []string{two.ID, one.ID}) {
		t.Errorf("the order is %v", got)
	}
	if status := a.oldOrder(string(a.chief().Turns[0].ID)); status != http.StatusOK {
		t.Errorf("the old order: status %d", status)
	}
	if rows := a.stored()["deliveries"]; rows != before["deliveries"] {
		t.Errorf("after the button:\n%s\nnot\n%s", rows, before["deliveries"])
	}
	if len(github.asked)+len(github.opens) != 0 {
		t.Errorf("it started %+v and opened %+v", github.asked, github.opens)
	}
}

// What each tool returns, and what the model reads when there is nothing.
func TestWhatTheToolsReturn(t *testing.T) {
	a, d, run, github := startReading(t)
	for _, tc := range []struct{ name, args, want string }{
		{"deliveries", `{}`, `"ref":"delivery/` + d.ID + `"`},
		{"deliveries", `{"project":"other"}`, `{"deliveries":[]}`},
		{"delivery", `{"delivery":"[[delivery/` + d.ID + `]]"}`, `"issue":{"from":"the issue as the owner approved it"`},
		{"delivery", `{"delivery":"` + d.ID + `"}`, `no more rounds`},
		{"issues", `{}`, `"cannotBeRead":"`},
		{"issues", `{"project":"web"}`, `{"ref":"issue/web/8","record":{"number":8,"title":"New"`},
		{"issue", `{"project":"web","number":7}`, `"body":{"from":"issue by bob","text":"Text"}`},
		{"issue", `{"project":"web","number":"7"}`, `"openDelivery":"delivery/` + d.ID + `"`},
		{"pulls", `{}`, `"pulls":[`},
		{"projects", `{}`, `"ref":"project/web"`},
		{"projects", `{"project":"web"}`, `"spec":{`},
	} {
		if r, _ := a.call(run, tc.name, tc.args); r.Failed || !strings.Contains(r.Text, tc.want) {
			t.Errorf("%s %s: %+v", tc.name, tc.args, r)
		}
	}
	a.done(string(run), `"status":"done","text":"ok"`)
	a.ask("What else?", "")
	run = a.nextWithTools().Run // which has calls of its own
	for _, tc := range []struct{ name, args, want string }{
		{"delivery", `{"delivery":"01ARZ3NDEKTSV4RRFFQ69G5FAV"}`, store.ErrNoDelivery.Error()},
		{"delivery", `{}`, store.ErrNoDelivery.Error()},
		{"issue", `{"project":"web"}`, "needs the name of a project and the number"},
		{"issue", `{"project":"web","number":7.5}`, "needs the name of a project and the number"},
		{"issues", `{"project":"nope"}`, "no project with this name"},
		{"projects", `{"project":"nope"}`, "no such project"},
		{"offer_start", `{"project":"web"}`, "needs the name of a project and the number"},
		{"offer_start", `{"project":"web","number":7}`, "has an open delivery already: " + d.ID},
		{"offer_change", `{"delivery":"` + d.ID + `","change":"merge"}`, "cancel or retry"},
		{"offer_change", `{"delivery":"` + a.moving(12).ID + `","change":"retry"}`, "goes on already"},
		{"offer_change", `{"delivery":"01ARZ3NDEKTSV4RRFFQ69G5FAV","change":"cancel"}`, store.ErrNoDelivery.Error()},
		{"offer_issue", `{"project":"web","title":"a"}`, "needs the name of a project, a title and a text"},
		{"offer_issue", `{"project":"web","title":"a\nb","text":"c"}`, "must be one line"},
		{"offer_issue", `{"project":"nope","title":"a","text":"c"}`, "no such project"},
		{"order", `{}`, "1 to 10 deliveries"},
		{"order", `{"deliveries":["` + strings.Repeat(`x","`, 10) + `x"]}`, "1 to 10 deliveries"},
		{"order", `{"deliveries":["` + d.ID + `"]}`, store.ErrNotMoving.Error()},
		{"order", `{"deliveries":["01ARZ3NDEKTSV4RRFFQ69G5FAV"]}`, store.ErrNotMoving.Error()},
	} {
		if r, _ := a.call(run, tc.name, tc.args); !r.Failed || !strings.Contains(r.Text, tc.want) {
			t.Errorf("%s %s: %+v", tc.name, tc.args, r)
		}
	}
	// What went wrong in the Hub is for the owner's log, not for the model.
	github.err = errors.New("the inside of the Hub")
	a.done(string(run), `"status":"done","text":"ok"`)
	a.ask("And now?", "")
	run = a.nextWithTools().Run
	for _, name := range []string{"issues", "issue"} {
		if r, _ := a.call(run, name, `{"project":"web","number":7}`); !r.Failed || r.Text != "the Hub cannot read this at the moment" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if !strings.Contains(a.log.String(), "the inside of the Hub") {
		t.Error("the log does not say why")
	}
}

// An answer can name what a tool has returned, and nothing before that.
func TestReferencesOfATool(t *testing.T) {
	a, _, run, _ := startReading(t)
	a.say(string(run), "See [[issue/web/8]].")
	if text := a.chief().Turns[0].Text; text != "See issue/web/8 (not in the records)." {
		t.Errorf("before: %q", text)
	}
	if r, _ := a.call(run, "issues", `{}`); r.Failed {
		t.Fatalf("%+v", r)
	}
	a.done(string(run), `"status":"done","text":"See [[issue/web/8]] and [[issue/web/9]]."`)
	if text := a.chief().Turns[0].Text; text != "See [[issue/web/8]] and issue/web/9 (not in the records)." {
		t.Errorf("after: %q", text)
	}
	if !strings.Contains(a.log.String(), "calls=1") {
		t.Error("the log does not say how many calls there were")
	}
	// The next message has names instead of references, and the next run begins with none.
	a.ask("Which one?", "")
	given := a.nextWithTools()
	if !strings.Contains(given.Prompt, "See issue 8 of the project web and") || strings.Contains(given.Prompt, "[[issue/") {
		t.Error(given.Prompt)
	}
	a.done(string(given.Run), `"status":"done","text":"[[issue/web/8]]"`)
	if text := a.chief().Turns[0].Text; text != "issue/web/8 (not in the records)" {
		t.Errorf("the next run: %q", text)
	}
}

// The runner sends a call again when its answer was lost. What an answer had counts only when the runner says that it
// has got it, also at the end of a run that failed. The call counts once.
func TestALostAnswerOfATool(t *testing.T) {
	a, _, run, github := startReading(t)
	id, says := 1000, func(want string) {
		t.Helper()
		a.say(string(run), "See [[issue/web/8]].")
		if text := a.chief().Turns[0].Text; text != want {
			t.Errorf("%q, want %q", text, want)
		}
	}
	a.callAs(run, id, "issues", `{}`)
	says("See issue/web/8 (not in the records).")
	github.err = errors.New("down")
	if r, _ := a.callAs(run, id, "issues", `{}`); !r.Failed {
		t.Errorf("%+v", r)
	}
	says("See issue/web/8 (not in the records).")
	github.err = nil
	for range chief.MaxCalls - 1 {
		a.call(run, "pulls", `{}`)
	}
	if r, _ := a.callAs(run, id, "issues", `{}`); r.Failed {
		t.Errorf("the same call is one more: %+v", r)
	}
	says("See issue/web/8 (not in the records).")
	a.got = append(a.got, id)
	says("See [[issue/web/8]].")
	if r, _ := a.call(run, "pulls", `{}`); !r.Failed {
		t.Error("there are too many calls")
	}
	a.got = nil
	a.done(string(run), `"status":"failed","reason":"lost","text":"See [[issue/web/8]]."`)
	if c := a.chief().Turns[0]; c.State != "failed" || c.Text != "See issue/web/8 (not in the records)." {
		t.Errorf("%+v", c)
	}
}

// A run has so many calls. Then the model is told to answer, and can.
func TestTheLimitOfCalls(t *testing.T) {
	a, _, run, _ := startReading(t)
	for i := range chief.MaxCalls {
		if r, status := a.call(run, "pulls", `{}`); status != http.StatusOK || r.Failed {
			t.Fatalf("call %d: status %d, %+v", i+1, status, r)
		}
	}
	if r, status := a.call(run, "issues", `{}`); status != http.StatusOK || !r.Failed || !strings.Contains(r.Text, "Answer now") {
		t.Errorf("status %d, %+v", status, r)
	}
	if status := a.done(string(run), `"status":"done","text":"[[issue/web/8]]"`); status != http.StatusNoContent {
		t.Errorf("status %d", status)
	}
	if c := a.chief().Turns[0]; c.State != "done" || c.Text != "issue/web/8 (not in the records)" {
		t.Errorf("%+v", c)
	}
}

// A run that is over, or is another runner's, reads nothing.
func TestCallsOfARunThatIsOver(t *testing.T) {
	a, _, run, _ := startReading(t)
	mine := a.runner
	a.runner = a.chiefRunner("other")
	if _, status := a.call(run, "pulls", `{}`); status != http.StatusConflict {
		t.Errorf("another runner: status %d", status)
	}
	a.runner = mine
	if status := a.page(http.MethodPost, "/v1/chief/turns/"+string(a.chief().Turns[0].ID)+"/stop", `{}`, new(api.ChiefTurn)); status >= 300 {
		t.Fatalf("the stop: status %d", status)
	}
	if _, status := a.call(run, "issues", `{}`); status != http.StatusConflict {
		t.Errorf("after a stop: status %d", status)
	}
	if _, status := a.call("01ARZ3NDEKTSV4RRFFQ69G5FAV", "issues", `{}`); status != http.StatusConflict {
		t.Errorf("a run that never was: status %d", status)
	}
}

// A runner from before the tools gets a question without them, and rules that name none.
func TestARunnerWithoutTools(t *testing.T) {
	a := startChief(t)
	a.ask("What needs me?", "")
	if given := a.next(); len(given.Tools) != 0 || given.System != chief.Rules(false) || given.System == chief.Rules(true) {
		t.Errorf("%+v", given)
	}
}
