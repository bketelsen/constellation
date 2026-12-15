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

{"verdict": "pass", "findings": []}`
	example := map[runner.StepKind]string{
		runner.StepKindPlan:   `{"plan": "…"}`,
		runner.StepKindCode:   `{"title": "…", "body": "…"}`,
		runner.StepKindReview: findings,
		runner.StepKindAccept: findings,
	}[kind]
	return fmt.Sprintf("\n# Your last message\n\nEnd with a message that is only this JSON object:\n\n%s\n\nor, when only the owner can decide how to go on,\n\n{\"blocked\": \"…\"}\n", example)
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
