package executor

import (
	"context"
	"fmt"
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
	if _, err := s.e.Chief(t.Context(), turn, func(string) {}, nil); err == nil || !strings.Contains(err.Error(), "has no claude") {
		t.Errorf("without the program: %v", err)
	}
	s.program(sidecar.ModelKindClaude)
	s.e.cfg.Sandbox.Hosts = []string{"packages.invalid"} // which each task can reach
	turn.Prompt = chiefStarts + `echo '{"type":"stream_event","event":{"delta":{"type":"text_delta","text":"fi"}}}'
		seen="$(cat $CLAUDE_CONFIG_DIR/.credentials.json) $PWD $(ls -A | wc -l) $(ls ` + s.work + ` 2>&1 | grep -c 'No such file') $(ls -d /cache 2>&1 | grep -c 'No such file')"
		echo '{"type":"result","subtype":"success","result":"'"$seen"'","usage":{"output_tokens":4}}'` + "\n"
	var said []string
	answer, err := s.e.Chief(t.Context(), turn, func(text string) { said = append(said, text) }, nil)
	if err != nil || answer.Text != "old /work 0 1 1" || answer.Usage.Output != 4 || !answer.LimitedUntil.IsZero() || !slices.Equal(said, []string{"fi"}) {
		t.Errorf("%+v, %v, %q", answer, err, said)
	}
	turn.Prompt = chiefStarts + `for host in elsewhere packages; do curl --silent https://$host.invalid/; done; exit 1` + "\n"
	if _, err := s.e.Chief(t.Context(), turn, func(string) {}, nil); err == nil || !strings.Contains(err.Error(), "may not reach: elsewhere.invalid, packages.invalid") {
		t.Errorf("other hosts: %v", err)
	}
	if program, _ := s.e.cfg.Sandbox.vendor(sidecar.ModelKindClaude); !slices.Equal(program.Hosts(), []string{"api.anthropic.com", "platform.claude.com"}) {
		t.Errorf("the hosts of the vendor: %q", program.Hosts())
	}
	turn.Prompt = chiefStarts + `echo '{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"API Error: 429"}'; exit 1` + "\n"
	if answer, err := s.e.Chief(t.Context(), turn, func(string) {}, nil); err == nil || answer.LimitedUntil.IsZero() {
		t.Errorf("at a limit: %+v, %v", answer, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	turn.Prompt = chiefStarts + `echo '{"type":"stream_event","event":{"delta":{"type":"text_delta","text":"fi"}}}'; exec tail -f /dev/null` + "\n"
	if _, err := s.e.Chief(ctx, turn, func(string) { cancel() }, nil); err == nil {
		t.Error("it goes on after a stop")
	}
	s.clean()
}

// The program finds the tools of the turn at the place that its settings name, and each call comes back
// from the runner. With the program, the calls end.
func TestToolsOfTheChief(t *testing.T) {
	s := newSteps(t)
	s.program(sidecar.ModelKindClaude)
	turn := runner.ChiefTurn{Run: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Model: "sonnet", System: "Be short.", Tools: []runner.ChiefTool{{Name: "issue", Description: "One issue.", Input: map[string]any{"type": "object"}}}}
	const starts = `echo '{"type":"system","subtype":"init","sandbox_enabled":true,"tools":["mcp__hub__issue"]}'` + "\n"
	turn.Prompt = starts + `
		settings=$(cat /run/constellation/config/tools.json)
		[[ $settings == *'"command":"/run/constellation/init"'* && $settings == *'"args":["constellation-sandbox-tools"]'* ]] || exit 1
		coproc tools { /run/constellation/init constellation-sandbox-tools; }
		ask() { echo "$1" >&${tools[1]}; read -r line <&${tools[0]}; }
		ask '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
		[[ $line == *'"name":"issue"'*'"inputSchema":{"type":"object"}'* ]] || exit 2
		ask '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"issue","arguments":{"number":7}}}'
		echo '{"type":"result","subtype":"success","result":"'"$(echo "$line" | tr -dc 'a-z0-9 ')"'"}'` + "\n"
	answer, err := s.e.Chief(t.Context(), turn, func(string) {}, func(_ context.Context, name string, args map[string]any) (string, bool) {
		return fmt.Sprint(name, " ", args["number"], " is red"), false
	})
	if err != nil || !strings.Contains(answer.Text, "issue 7 is red") {
		t.Errorf("%+v, %v", answer, err)
	}

	// A call that is still open when the program ends.
	ended := make(chan struct{})
	turn.Prompt = starts + `echo '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"issue"}}' | /run/constellation/init constellation-sandbox-tools &
		exec tail -f /dev/null` + "\n"
	ctx, cancel := context.WithCancel(t.Context())
	_, err = s.e.Chief(ctx, turn, func(string) {}, func(ctx context.Context, _ string, _ map[string]any) (string, bool) {
		cancel()
		<-ctx.Done()
		close(ended)
		return "", true
	})
	if err == nil {
		t.Error("it goes on after a stop")
	}
	select {
	case <-ended:
	default:
		t.Error("the call goes on")
	}
	s.clean()
}
