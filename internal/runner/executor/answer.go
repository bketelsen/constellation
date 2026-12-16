package executor

import (
	"errors"
	"fmt"
	"strings"

	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// answerFormat tells an agent how its last message must look for a step, for a runtime
// that cannot force it.
func answerFormat(kind runner.StepKind) string {
	const findings = `{"verdict": "changes", "findings": [{"title": "…", "detail": "…", "path": "…", "line": 1}]}

or, when nothing must change,

{"verdict": "pass", "findings": []}

A pass can have findings too, in the same form. They are only notes.`
	example := map[runner.StepKind]string{
		runner.StepKindPlan:   `{"plan": "…"}`,
		runner.StepKindCode:   `{"title": "fix(api): …", "body": "…"}`,
		runner.StepKindReview: findings,
		runner.StepKindAccept: findings,
	}[kind]
	return fmt.Sprintf("\n# Your last message\n\nEnd with a message that is only this JSON object:\n\n%s\n\nor, when only the owner can decide how to go on,\n\n{\"blocked\": \"…\"}\n", example)
}

// answerSchema is the JSON Schema of the answer for a step, for a runtime that can force
// it. Every field is required, because Codex takes no other schema: null stands for none.
func answerSchema(kind runner.StepKind) string {
	const (
		findings = `"verdict": {"type": ["string", "null"], "enum": ["pass", "changes", null], "description": "changes when something must change, and null only with blocked."},
			"findings": {"type": "array", "description": "What must change, at least one for the verdict changes. With pass they are only notes.", "items": {"type": "object", "additionalProperties": false,
				"required": ["title", "detail", "path", "line"], "properties": {"title": {"type": "string"}, "detail": {"type": "string"},
				"path": {"type": ["string", "null"], "description": "The file, from the top of the repository."}, "line": {"type": ["integer", "null"]}}}}`
		schema = `{"type": "object", "additionalProperties": false, "required": ["blocked", %s], "properties": {
			"blocked": {"type": ["string", "null"], "description": "Only when you cannot go on without a decision of the owner: what they must decide. Otherwise null."}, %s}}`
	)
	switch kind {
	case runner.StepKindPlan:
		return fmt.Sprintf(schema, `"plan"`, `"plan": {"type": ["string", "null"], "description": "The plan. null only with blocked."}`)
	case runner.StepKindCode:
		return fmt.Sprintf(schema, `"title", "body"`, `"title": {"type": ["string", "null"], "description": "The title of the pull request, as a Conventional Commit such as fix(api): keep the order of the results. null only with blocked."},
			"body": {"type": ["string", "null"], "description": "The text of the pull request. null only with blocked."}`)
	}
	return fmt.Sprintf(schema, `"verdict", "findings"`, findings)
}

// parseAnswer reads the last message of an agent as the result of a step.
func parseAnswer(kind runner.StepKind, text string) (*runner.StepResult, error) {
	bad := func(why error) (*runner.StepResult, error) {
		return nil, fmt.Errorf("the agent's last message is no result of a %s step: %w\nit says: %s", kind, why, clip(text))
	}
	raw, err := object(text, string(kind))
	if err != nil {
		return bad(err)
	}
	var r runner.StepResult
	if err := wire.Runner.Decode(raw, &r); err != nil {
		return bad(err)
	}
	missing := ""
	switch {
	case r.Blocked != nil:
		return &runner.StepResult{Kind: kind, Blocked: r.Blocked}, nil
	case kind == runner.StepKindPlan && r.Plan == nil:
		missing = "plan"
	case kind == runner.StepKindCode && r.Title == nil:
		missing = "title"
	case kind == runner.StepKindCode && r.Body == nil:
		missing = "body"
	case (kind == runner.StepKindReview || kind == runner.StepKindAccept) && r.Verdict == nil:
		missing = "verdict"
	case r.Verdict != nil && *r.Verdict == runner.StepResultVerdictChanges && len(r.Findings) == 0:
		missing = "findings"
	}
	if missing != "" {
		return bad(errors.New("it has no " + missing))
	}
	return &r, nil
}

// clip shortens a text for an error message.
func clip(s string) string {
	const most = 2000
	if len(s) > most {
		s = strings.ToValidUTF8(s[:most], "") + "…"
	}
	return s
}
