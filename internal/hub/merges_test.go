package hub_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

func TestABrowserSetsMergeRules(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	phone, laptop := with(f.pair("phone")), with(f.pair("laptop"))
	if got := f.fromPage("GET", "/v1/merge-rules", "", phone).StatusCode; got != 404 {
		t.Errorf("a Hub without deliveries: %d", got)
	}
	f.hub.Merges = &delivery.Engine{Config: delivery.Config{Store: f.db, Logger: slog.New(slog.DiscardHandler)}}
	d := f.admit("Title", "why") // in the project web
	read := func(resp *http.Response) string {
		t.Helper()
		var rules api.MergeRules
		if resp.StatusCode != http.StatusOK {
			return fmt.Sprint(resp.StatusCode)
		}
		f.ok(json.NewDecoder(resp.Body).Decode(&rules))
		var out []string
		for _, b := range rules.Branches {
			line := fmt.Sprintf("%s %s %v", b.Repo, b.Base, b.Projects)
			if b.Rule != nil {
				line += fmt.Sprintf(" %s by %s", b.Rule.UpTo, b.Rule.Browser)
			}
			out = append(out, line)
		}
		return strings.Join(out, "; ")
	}
	now := func() string { t.Helper(); return read(f.fromPage("GET", "/v1/merge-rules", "", laptop)) }
	id := func() string {
		return `"changeId":"` + ulid.MustNew(ulid.Timestamp(f.clock.Now()), rand.Reader).String() + `"`
	}
	const none = "acme/web main [web]"
	if got := now(); got != none {
		t.Errorf("at first: %s", got)
	}

	// Only a paired browser, from the Hub's own page. Not a client token, which an agent can have.
	const l3 = `{"repo":"acme/web","base":"main","upTo":"L3","seen":0,`
	client := f.client("cli")
	asToken := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+client); r.Header.Del("Origin") }
	for name, c := range map[string]struct {
		body   string
		edit   func(*http.Request)
		status int
	}{
		"a client token":   {l3 + id() + "}", asToken, 403},
		"no session":       {l3 + id() + "}", func(*http.Request) {}, 401},
		"another page":     {l3 + id() + "}", func(r *http.Request) { phone(r); r.Header.Set("Origin", "http://localhost:1") }, 403},
		"no id":            {`{"repo":"acme/web","base":"main","upTo":"L3","seen":0}`, phone, 400},
		"an old page":      {`{"repo":"acme/web","base":"main","upTo":"L3","seen":1,` + id() + "}", phone, 409},
		"a blind request":  {`{"repo":"acme/web","base":"main","upTo":"L3",` + id() + "}", phone, 400},
		"risky changes":    {`{"repo":"acme/web","base":"main","upTo":"L2","seen":0,` + id() + "}", phone, 400},
		"a branch of none": {`{"repo":"acme/web","base":"next","upTo":"L3","seen":0,` + id() + "}", phone, 409},
		"an old id":        {l3 + `"changeId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3W"}`, phone, 409},
	} {
		if got := f.fromPage("POST", "/v1/merge-rules", c.body, c.edit).StatusCode; got != c.status {
			t.Errorf("%s: status %d, want %d", name, got, c.status)
		}
	}
	if got := f.fromPage("GET", "/v1/merge-rules", "", asToken).StatusCode; got != 403 {
		t.Errorf("read with a client token: %d", got)
	}
	if got := now(); got != none {
		t.Errorf("after refusals: %s", got)
	}

	on := l3 + id() + "}"
	if got := read(f.fromPage("POST", "/v1/merge-rules", on, phone)); got != none+" L3 by phone" {
		t.Errorf("on: %s", got)
	}
	// Neither an edit of the project nor any other session changes it without a word.
	if got := read(f.fromPage("POST", "/v1/merge-rules", `{"repo":"acme/web","base":"main",`+id()+"}", laptop)); got != none {
		t.Errorf("off: %s", got)
	}
	if got := read(f.fromPage("POST", "/v1/merge-rules", on, phone)); got != none {
		t.Errorf("the same request again turns it on again: %s", got)
	}

	// The page of a delivery says what a rule did.
	f.ok(f.db.SetMergeRule(context.Background(), store.MergeRule{Repo: "acme/web", Base: "main", UpTo: "L4", Browser: "phone"}, store.Change{}))
	rule, err := f.db.MergeRule(context.Background(), "acme/web", "main")
	f.ok(err)
	whole := func() (got api.Delivery) {
		t.Helper()
		f.ok(json.NewDecoder(f.fromPage("GET", "/v1/deliveries/"+d.ID, "", phone).Body).Decode(&got))
		return got
	}
	if got := whole(); got.Merges != nil {
		t.Errorf("before any: %+v", got.Merges)
	}
	_, err = f.db.SaveDelivery(context.Background(), store.DeliveryChange{Delivery: d, Try: &store.MergeTry{Head: d.Head, Rule: *rule}})
	f.ok(err)
	if m := whole().Merges; len(m) != 1 || string(m[0].Head) != d.Head || m[0].Rule.UpTo != "L4" || m[0].AskedAt != nil || m[0].Refused != nil {
		t.Errorf("taken up: %+v", m)
	}
	f.clock.Advance(time.Minute)
	f.ok(f.db.AskMerge(context.Background(), d.ID, d.Head))
	if m := whole().Merges; len(m) != 1 || m[0].AskedAt == nil || !m[0].AskedAt.Equal(f.clock.Now()) {
		t.Errorf("asked: %+v", m)
	}
}
