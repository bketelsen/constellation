package session

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// A form as the runner gives it: every field is required, and null stands for none.
const planSchema = `{"type": "object", "additionalProperties": false, "required": ["plan", "steps"], "properties": {
	"plan": {"type": ["string", "null"]}, "steps": {"type": "integer"}}}`

func submit(args string) map[string]any { return map[string]any{"name": ResultTool, "argsText": args} }

// A session that needs a result ends only with a valid call of the tool. Each case has one
// step for each request that it may make: with one more, the scripted model fails.
func TestResult(t *testing.T) {
	const good, want = `{"plan": "do it", "steps": 2}`, `{"plan":"do it","steps":2}`
	wrong := calls(submit(`{"plan": "do it", "steps": "two"}`))
	for name, c := range map[string]struct {
		steps  []step
		want   string   // the result, or the reason when err
		err    bool     // whether the prompt fails
		status []string // how each call ends
	}{
		"a valid call":                    {[]step{calls(submit(good))}, want, false, []string{"ok"}},
		"null for none":                   {[]step{calls(submit(`{"plan": null, "steps": 0}`))}, `{"plan":null,"steps":0}`, false, []string{"ok"}},
		"after other work":                {[]step{calls(bash("true")), calls(submit(good))}, want, false, []string{"ok", "ok"}},
		"a wrong shape is corrected":      {[]step{wrong, calls(submit(good))}, want, false, []string{"error", "ok"}},
		"a field too many is corrected":   {[]step{calls(submit(`{"plan": "x", "steps": 1, "more": 1}`)), calls(submit(good))}, want, false, []string{"error", "ok"}},
		"no field at all is corrected":    {[]step{calls(submit(`{}`)), calls(submit(good))}, want, false, []string{"error", "ok"}},
		"no text is converted":            {[]step{calls(submit(`{"plan": false, "steps": 1}`)), calls(submit(`{"plan": 5, "steps": 1}`)), calls(submit(good))}, want, false, []string{"error", "error", "ok"}},
		"a text is no number":             {[]step{calls(submit(`{"plan": "x", "steps": "5"}`)), calls(submit(good))}, want, false, []string{"error", "ok"}},
		"a text that looks like another":  {[]step{calls(submit(`{"plan": "null", "steps": 1}`))}, `{"plan":"null","steps":1}`, false, []string{"ok"}},
		"refused and valid in one":        {[]step{calls(submit(`{}`), submit(good)), text("done")}, want, false, []string{"error", "ok"}},
		"one reminder for each message":   {append(slices.Repeat([]step{calls(submit(`{}`), submit(`{}`), submit(`{}`))}, 5), calls(submit(good))), want, false, append(slices.Repeat([]string{"error"}, 15), "ok")},
		"what the wire refuses":           {[]step{calls(submit(`{"plan": "x", "steps": 1e300}`)), calls(submit(good))}, want, false, []string{"error", "ok"}},
		"a text is sent back":             {[]step{text(good), calls(submit(good))}, want, false, []string{"ok"}},
		"the limit has room for five":     {append(slices.Repeat([]step{text(good)}, 5), calls(submit(good))), want, false, []string{"ok"}},
		"a call beside another":           {[]step{calls(submit(good), bash("true")), text("done")}, want, false, []string{"ok", "ok"}},
		"the last call counts":            {[]step{calls(submit(`{"plan": "old", "steps": 1}`), bash("true")), calls(submit(good))}, want, false, []string{"ok", "ok", "ok"}},
		"a refused correction counts too": {[]step{calls(submit(`{"plan": "old", "steps": 1}`), bash("true")), wrong, text("done"), calls(submit(good))}, want, false, []string{"ok", "ok", "error", "ok"}},
		"only texts":                      {slices.Repeat([]step{text(good)}, 6), "the model gave no valid result, after 5 reminders: it ended its turn without a call of submit_result", true, nil},
		"only wrong calls":                {slices.Repeat([]step{wrong}, 6), "after 5 reminders: it called submit_result wrongly: These arguments do not have the form that is asked for: the result/steps must be integer", true, slices.Repeat([]string{"error"}, 6)},
		"both":                            {[]step{wrong, text("a"), wrong, text("b"), wrong, text("c")}, "after 5 reminders: it ended its turn", true, slices.Repeat([]string{"error"}, 3)},
		// It is not asked again: the next step would be a valid call.
		"the model fails": {nil, "the model failed", true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s, got := start(t, Config{Dir: checkout(t), Model: scripted(c.steps...), ResultSchema: planSchema})
			result, err := s.Prompt("go")
			if c.err {
				if err == nil || !strings.Contains(err.Error(), c.want) || result != "" {
					t.Errorf("%q, %v; want %q", result, err, c.want)
				}
			} else if err != nil || result != c.want {
				t.Errorf("%q, %v; want %q", result, err, c.want)
			}
			var status []string
			for _, e := range got.events {
				if e.Type == events.EventTypeToolFinished {
					status = append(status, string(data[events.ToolFinished](t, e).Status))
				}
			}
			if !slices.Equal(status, c.status) {
				t.Errorf("the calls end with %v, want %v", status, c.status)
			}
			if end := got.events[len(got.events)-1]; end.Type != events.EventTypeTurnFinished {
				t.Errorf("the turn ends with %s", end.Type)
			}
			if err := s.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
		})
	}
}

// The gate decides about the result too, and the model sees why it is refused.
func TestGateRefusesAResult(t *testing.T) {
	gate := func(_ context.Context, call sidecar.ToolBeforeParams) (sidecar.Verdict, error) {
		if call.Name == ResultTool && call.Args["steps"] == float64(0) {
			return deny("a plan has steps"), nil
		}
		return allow(), nil
	}
	s, got := start(t, Config{Dir: checkout(t), Gate: gate, ResultSchema: planSchema,
		Model: scripted(calls(submit(`{"plan": "x", "steps": 0}`)), reflect, calls(submit(`{"plan": "x", "steps": 1}`)))})
	if result, err := s.Prompt("go"); err != nil || result != `{"plan":"x","steps":1}` {
		t.Errorf("%q, %v", result, err)
	}
	saw := slices.ContainsFunc(got.events, func(e events.Body) bool {
		return e.Type == events.EventTypeMessageCompleted && strings.Contains(data[events.MessageCompleted](t, e).Text, "submit_result ERROR: a plan has steps")
	})
	if !saw {
		t.Error("the model did not see the reason")
	}
}

// Each prompt needs a result of its own, and its own reminders.
func TestEachPromptNeedsItsResult(t *testing.T) {
	steps := append([]step{calls(submit(`{"plan": "one", "steps": 1}`))}, slices.Repeat([]step{text("two")}, 6)...)
	s, _ := start(t, Config{Dir: checkout(t), ResultSchema: planSchema, Model: scripted(append(steps, text("three"), calls(submit(`{"plan": "three", "steps": 3}`)))...)})
	if result, err := s.Prompt("one"); err != nil || result != `{"plan":"one","steps":1}` {
		t.Errorf("%q, %v", result, err)
	}
	if result, err := s.Prompt("two"); err == nil {
		t.Errorf("the second prompt has the result %q", result)
	}
	if result, err := s.Prompt("three"); err != nil || result != `{"plan":"three","steps":3}` {
		t.Errorf("%q, %v", result, err)
	}
}

// Without a schema there is no tool, and no hook: a text ends the prompt.
func TestNoToolWithoutAResult(t *testing.T) {
	s, _ := start(t, Config{Dir: checkout(t), Model: scripted(calls(submit(`{}`)), reflect)})
	if slices.Contains(s.Info().Tools, ResultTool) {
		t.Errorf("the tools are %v", s.Info().Tools)
	}
	if answer, err := s.Prompt("go"); err != nil || !strings.Contains(answer, "submit_result ERROR: Tool submit_result not found") {
		t.Errorf("%q, %v", answer, err)
	}
	with, _ := start(t, Config{Dir: checkout(t), Model: scripted(), ResultSchema: planSchema})
	if want := []string{"read", "bash", "edit", "write", ResultTool}; !slices.Equal(with.Info().Tools, want) {
		t.Errorf("the tools are %v, want %v", with.Info().Tools, want)
	}
}
