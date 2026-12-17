package executor

import (
	"errors"
	"fmt"
	"strings"

	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// answerSchema is the JSON Schema of the answer for a step, which every runtime forces.
// Every field is required, because Codex takes no other schema: null stands for none.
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
	case runner.StepKindRefine:
		return `{"type": "object", "additionalProperties": false, "required": ["blocked", "title", "body"], "properties": {
			"blocked": {"type": ["string", "null"], "description": "Your questions, when you need an answer of the owner first. Otherwise null."},
			"title": {"type": ["string", "null"], "description": "The new title of the issue: one line. null only with questions."},
			"body": {"type": ["string", "null"], "description": "The whole new text of the issue, in Markdown. null only with questions."}}}`
	case runner.StepKindCode:
		return fmt.Sprintf(schema, `"title", "body"`, `"title": {"type": ["string", "null"], "description": "The title of the pull request, as a Conventional Commit such as fix(api): keep the order of the results. null only with blocked."},
			"body": {"type": ["string", "null"], "description": "The text of the pull request. null only with blocked."}`)
	}
	return fmt.Sprintf(schema, `"verdict", "findings"`, findings)
}

// parseAnswer reads the last message of an agent as the result of a step.
func parseAnswer(kind runner.StepKind, text string) (*runner.StepResult, error) {
	r, err := readAnswer(kind, text)
	if err != nil {
		return nil, fmt.Errorf("the agent's last message is no result of a %s step: %w\nit says: %s", kind, err, clip(text))
	}
	return r, nil
}

// readAnswer is parseAnswer with only the reason as its error.
func readAnswer(kind runner.StepKind, text string) (*runner.StepResult, error) {
	raw, err := object(text, string(kind))
	if err != nil {
		return nil, err
	}
	var r runner.StepResult
	if err := wire.Runner.Decode(raw, &r); err != nil {
		return nil, err
	}
	missing := ""
	switch {
	case r.Blocked != nil:
		return &runner.StepResult{Kind: kind, Blocked: r.Blocked}, nil
	case kind == runner.StepKindPlan && r.Plan == nil:
		missing = "plan"
	case (kind == runner.StepKindCode || kind == runner.StepKindRefine) && r.Title == nil:
		missing = "title"
	case (kind == runner.StepKindCode || kind == runner.StepKindRefine) && r.Body == nil:
		missing = "body"
	case (kind == runner.StepKindReview || kind == runner.StepKindAccept) && r.Verdict == nil:
		missing = "verdict"
	case r.Verdict != nil && *r.Verdict == runner.StepResultVerdictChanges && len(r.Findings) == 0:
		missing = "findings"
	}
	if missing != "" {
		return nil, errors.New("it has no " + missing)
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
