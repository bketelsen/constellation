package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const goodSettings = `{"owner": {"login": "ann", "id": 1}, "app": {"id": 7, "key": "app.pem"}, "models": {
	"plan": [{"vendor": "one", "provider": "a", "id": "m"}], "code": [{"vendor": "one", "provider": "a", "id": "m"}],
	"review": [{"vendor": "two", "provider": "b", "id": "n"}], "accept": [{"vendor": "one", "provider": "a", "id": "m"}]}}`

// programs has the models of the two vendors' own programs.
const programs = `{"owner": {"login": "ann", "id": 1}, "app": {"id": 7, "key": "app.pem"}, "models": {
	"plan": [{"runtime": "claude", "id": "opus"}], "code": [{"runtime": "claude", "id": "opus"}],
	"review": [{"runtime": "claude", "id": "opus"}, {"runtime": "codex", "id": "gpt"}], "accept": [{"runtime": "claude", "id": "opus"}]}}`

func writeSettings(t *testing.T, settings string, mode os.FileMode) string {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "deliveries.json")
	for file, raw := range map[string][]byte{path: []byte(settings),
		filepath.Join(dir, "app.pem"): pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})} {
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, "app.pem"), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// A Hub with wrong settings does not start, and says what is wrong.
func TestDeliverySettings(t *testing.T) {
	for name, c := range map[string]struct {
		settings string
		mode     os.FileMode
		want     string
	}{
		"a misspelled name":                    {strings.Replace(goodSettings, `"owner"`, `"owners"`, 1), 0o600, "owners"},
		"no owner":                             {strings.Replace(goodSettings, `"ann"`, `""`, 1), 0o600, "required"},
		"an owner without an id":               {strings.Replace(goodSettings, `, "id": 1`, ``, 1), 0o600, "required"},
		"no models":                            {`{"owner": {"login": "ann", "id": 1}, "app": {"id": 7, "key": "app.pem"}}`, 0o600, "no model for plan"},
		"an unknown step":                      {strings.Replace(goodSettings, `"accept"`, `"merge"`, 1), 0o600, `no step "merge"`},
		"a reviewer that coded":                {strings.Replace(goodSettings, `"two"`, `"one"`, 1), 0o600, "another vendor"},
		"a model without an id":                {strings.Replace(goodSettings, `"n"`, `""`, 1), 0o600, "a model needs an id"},
		"a model without a vendor":             {strings.Replace(goodSettings, `"vendor": "two", `, ``, 1), 0o600, "needs a vendor and a provider"},
		"an unknown runtime":                   {strings.Replace(goodSettings, `"vendor": "two"`, `"runtime": "gemini"`, 1), 0o600, `no runtime "gemini"`},
		"a program with a vendor":              {strings.Replace(goodSettings, `"vendor": "two"`, `"runtime": "codex"`, 1), 0o600, "has no vendor and no provider here"},
		"the same vendor, in pi":               {strings.Replace(programs, `"runtime": "codex"`, `"vendor": "Anthropic", "provider": "openrouter"`, 1), 0o600, "another vendor"},
		"a model twice":                        {strings.Replace(programs, `{"runtime": "claude", "id": "opus"}, {"runtime": "codex"`, `{"runtime": "codex", "id": "gpt"}, {"runtime": "codex"`, 1), 0o600, "twice"},
		"no default for the step":              {defaults(`{"claude": {"review": "opus"}}`, `{"runtime": "claude"}`, `{"runtime": "codex"}`), 0o600, `provider "claude" has no default model for code`},
		"a provider not listed":                {defaults(`{"claude": {"code": "s", "review": "o"}}`, `{"runtime": "claude"}`, `{"runtime": "codex"}`), 0o600, `provider "codex" has no default`},
		"no id and no provider":                {defaults(`{}`, `{}`, `{}`), 0o600, "a model needs an id, or a provider"},
		"pi provider no vendor":                {defaults(`{"x": {"code": "a", "review": "b"}}`, `{"provider": "x"}`, `{"provider": "x"}`), 0o600, "needs a vendor"},
		"a program with a vendor in providers": {defaults(`{"claude": {"vendor": "v", "code": "a", "review": "b"}}`, `{"runtime": "claude"}`, `{"runtime": "claude"}`), 0o600, "always the same"},
		"an unknown runtime without an id":     {defaults(`{"openai": {"vendor": "v", "code": "a", "review": "b"}}`, `{"runtime": "openai"}`, `{"runtime": "openai"}`), 0o600, `no runtime "openai"`},
		"pi with a program's name":             {defaults(`{"claude": {"code": "a", "review": "b"}}`, `{"runtime": "pi", "provider": "claude"}`, `{"runtime": "pi", "provider": "claude"}`), 0o600, "pi has no provider"},
		"a key for everybody":                  {goodSettings, 0o644, "chmod 600"},
	} {
		path := writeSettings(t, c.settings, c.mode)
		err := run(context.Background(), []string{"serve", "-db", filepath.Join(t.TempDir(), "hub.db"), "-listen", "127.0.0.1:0", "-deliveries", path}, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", name, err, c.want)
		}
	}
}

// defaults has a plan of providers, with these entries for code and for review.
func defaults(providers, code, review string) string {
	return `{"owner": {"login": "ann", "id": 1}, "app": {"id": 7, "key": "app.pem"}, "providers": ` + providers + `, "models": {
	"plan": [` + code + `], "code": [` + code + `], "review": [` + review + `], "accept": [` + review + `]}}`
}

// The default of a provider names the model for a kind of step; an entry can name another.
func TestProviderDefaults(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "hub.db"), clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	settings := defaults(`{"claude": {"code": "sonnet", "review": "opus"}, "codex": {"code": "gc", "review": "gr"}, "ds": {"vendor": "deepseek", "code": "dc", "review": "dr"}}`,
		`{"runtime": "claude"}, {"runtime": "pi", "provider": "ds", "vendor": "deepseek"}, {"runtime": "claude", "id": "haiku"}`, `{"runtime": "codex"}, {"provider": "ds"}, {"runtime": "claude"}`)
	d, err := newDeliveries(db, writeSettings(t, settings, 0o600), "", nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ids := func(kind runner.StepKind) (got []string) {
		for _, m := range d.engine.Models[kind] {
			got = append(got, m.Vendor+":"+*m.ID)
		}
		return got
	}
	for kind, want := range map[runner.StepKind][]string{
		runner.StepKindPlan:   {"anthropic:sonnet", "deepseek:dc", "anthropic:haiku"},
		runner.StepKindCode:   {"anthropic:sonnet", "deepseek:dc", "anthropic:haiku"},
		runner.StepKindReview: {"openai:gr", "deepseek:dr", "anthropic:opus"},
		runner.StepKindAccept: {"openai:gr", "deepseek:dr", "anthropic:opus"},
	} {
		if got := ids(kind); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", kind, got, want)
		}
	}
}

// The vendor of a program is known, so its models can review each other's code.
func TestModelsOfPrograms(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "hub.db"), clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	d, err := newDeliveries(db, writeSettings(t, programs, 0o600), "", nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	got := d.engine.Models[runner.StepKindReview]
	if len(got) != 2 || got[0].Vendor != "anthropic" || got[0].Kind != sidecar.ModelKindClaude || got[1].Vendor != "openai" || got[1].Kind != sidecar.ModelKindCodex || *got[1].ID != "gpt" || got[1].Provider != nil {
		t.Errorf("%+v", got)
	}
}

// The settings switch the chief on, with one model of Claude Code and no other.
func TestModelOfTheChief(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "hub.db"), clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	for chief, want := range map[string]string{
		"": "", // off
		`[{"runtime": "claude", "id": "sonnet"}]`: "sonnet",
		`[]`:                                  "exactly one model",
		`[{"runtime": "claude"}]`:             "exactly one model",
		`[{"runtime": "codex", "id": "gpt"}]`: "exactly one model",
		`[{"vendor": "v", "provider": "p", "id": "m"}]`:                                       "exactly one model",
		`[{"runtime": "claude", "id": "sonnet"}, {"runtime": "claude", "id": "opus"}]`:        "exactly one model",
		`[{"runtime": "claude", "id": "sonnet", "vendor": "anthropic", "provider": "other"}]`: "exactly one model",
	} {
		settings := programs
		if chief != "" {
			settings = strings.Replace(programs, `"models": {`, `"models": {"chief": `+chief+`,`, 1)
		}
		d, err := newDeliveries(db, writeSettings(t, settings, 0o600), "", nil, slog.New(slog.DiscardHandler))
		if err != nil {
			if want != "exactly one model" || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v", chief, err)
			}
		} else if d.chief != want {
			t.Errorf("%s: the model %q, want %q", chief, d.chief, want)
		}
	}
}

// The owner's label at GitHub becomes a task for the coder.
func TestFromLabelToTask(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/web/installation":
			io.WriteString(w, `{"id": 1}`) //nolint:errcheck // the client sees it
		case "/app/installations/1/access_tokens":
			io.WriteString(w, `{"token": "t", "expires_at": "2999-01-01T00:00:00Z"}`) //nolint:errcheck // the client sees it
		case "/graphql":
			//nolint:errcheck // the client sees it
			io.WriteString(w, `{"data": {"repository": {"issues": {"pageInfo": {}, "nodes": [{"number": 5, "title": "Fix it", "body": "Please.", "timelineItems": {"nodes": [
				{"__typename": "LabeledEvent", "id": "e", "createdAt": "2026-12-15T12:00:00Z", "label": {"name": "ready-for-agent"}, "actor": {"__typename": "User", "login": "ann", "databaseId": 1}}]}}]}}}}`)
		default:
			t.Errorf("asked for %s", r.URL.Path)
		}
	}))
	defer api.Close()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"), clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	if _, _, err := db.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git", Branch: "main"}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	queued := make(chan bool, 10)
	d, err := newDeliveries(db, writeSettings(t, goodSettings, 0o600), api.URL, func() { queued <- true }, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	d.run(ctx, &wg)
	<-queued
	tasks, err := db.OpenTasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].Spec.Step == nil || !strings.Contains(tasks[0].Spec.Prompt, "Please.") {
		t.Errorf("tasks %+v, %v", tasks, err)
	}
	stop()
	wg.Wait()
	if strings.Contains(log.String(), "PRIVATE") {
		t.Error("the log has the key")
	}
}
