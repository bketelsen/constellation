package executor

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const chiefStarts = `echo '{"type":"system","subtype":"init","sandbox_enabled":true,"tools":[]}'` + "\n"

// The chief's program sees its sign-in and nothing else of this machine, reaches only the two hosts of its
// vendor, and leaves nothing behind.
func TestChief(t *testing.T) {
	s := newSteps(t)
	turn := runner.ChiefTurn{Run: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Model: "sonnet", System: "Be short."}
	if _, err := s.e.Chief(t.Context(), turn, func(string) {}); err == nil || !strings.Contains(err.Error(), "has no claude") {
		t.Errorf("without the program: %v", err)
	}
	s.program(sidecar.ModelKindClaude)
	s.e.cfg.Sandbox.Hosts = []string{"packages.invalid"} // which each task can reach
	turn.Prompt = chiefStarts + `echo '{"type":"stream_event","event":{"delta":{"type":"text_delta","text":"fi"}}}'
		seen="$(cat $CLAUDE_CONFIG_DIR/.credentials.json) $PWD $(ls -A | wc -l) $(ls ` + s.work + ` 2>&1 | grep -c 'No such file') $(ls -d /cache 2>&1 | grep -c 'No such file')"
		echo '{"type":"result","subtype":"success","result":"'"$seen"'","usage":{"output_tokens":4}}'` + "\n"
	var said []string
	answer, err := s.e.Chief(t.Context(), turn, func(text string) { said = append(said, text) })
	if err != nil || answer.Text != "old /work 0 1 1" || answer.Usage.Output != 4 || !answer.LimitedUntil.IsZero() || !slices.Equal(said, []string{"fi"}) {
		t.Errorf("%+v, %v, %q", answer, err, said)
	}
	turn.Prompt = chiefStarts + `for host in elsewhere packages; do curl --silent https://$host.invalid/; done; exit 1` + "\n"
	if _, err := s.e.Chief(t.Context(), turn, func(string) {}); err == nil || !strings.Contains(err.Error(), "may not reach: elsewhere.invalid, packages.invalid") {
		t.Errorf("other hosts: %v", err)
	}
	if program, _ := s.e.cfg.Sandbox.vendor(sidecar.ModelKindClaude); !slices.Equal(program.Hosts(), []string{"api.anthropic.com", "platform.claude.com"}) {
		t.Errorf("the hosts of the vendor: %q", program.Hosts())
	}
	turn.Prompt = chiefStarts + `echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"API Error: 429"}'; exit 1` + "\n"
	if answer, err := s.e.Chief(t.Context(), turn, func(string) {}); err == nil || answer.LimitedUntil.IsZero() {
		t.Errorf("at a limit: %+v, %v", answer, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	turn.Prompt = chiefStarts + `echo '{"type":"stream_event","event":{"delta":{"type":"text_delta","text":"fi"}}}'; exec tail -f /dev/null` + "\n"
	if _, err := s.e.Chief(ctx, turn, func(string) { cancel() }); err == nil {
		t.Error("it goes on after a stop")
	}
	s.clean()
}
