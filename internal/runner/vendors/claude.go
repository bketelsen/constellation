package vendors

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/runner/sandbox"
)

// claude is Claude Code in its mode without a person.
var claude = vendor{
	signIn: ".credentials.json",
	home:   "CLAUDE_CONFIG_DIR",
	env:    []string{"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"},
	hosts:  []string{"api.anthropic.com", "platform.claude.com"},
	tools:  []string{"bwrap", "socat"},
	// Its sandbox covers the files that could change what a shell, git or itself does.
	clutter: []string{".bash_profile", ".bashrc", ".claude/agents", ".claude/commands", ".claude/hooks", ".claude/launch.json", ".claude/loop.md", ".claude/output-styles",
		".claude/routines", ".claude/scheduled_tasks.json", ".claude/settings.json", ".claude/settings.local.json", ".claude/skills", ".claude/workflows",
		".gitconfig", ".gitmodules", ".idea", ".mcp.json", ".profile", ".ripgreprc", ".vscode", ".zprofile", ".zshrc"},

	// Its file tools run outside its sandbox, so a rule keeps them from the sign-in. A hook
	// runs outside of it too, and an agent can write one into the project's settings.
	settings: func(hosts []string) ([]byte, error) {
		return json.Marshal(map[string]any{
			"disableAllHooks": true,
			"attribution":     map[string]string{"commit": "", "pr": ""},
			"permissions":     map[string]any{"deny": []string{"Read(/" + sandbox.SignIn + "/**)", "Edit(/" + sandbox.SignIn + "/**)"}},
			"sandbox": map[string]any{
				"enabled": true, "failIfUnavailable": true, "allowUnsandboxedCommands": false,
				"filesystem": map[string]any{"allowWrite": []string{sandbox.Work, sandbox.Home, sandbox.Cache, "/tmp"}, "denyRead": []string{sandbox.SignIn}},
				"network":    map[string]any{"allowedDomains": append([]string{}, hosts...), "strictAllowlist": true},
			},
		})
	},

	// The project's settings are there for its instructions. The tools are a list of what an
	// agent may have, because there are others that work in the owner's account, such as for
	// scheduled tasks and messages to other sessions, or that search the web.
	command: func(program, model, schema string) []string {
		args := []string{program, "-p", "--model", model, "--permission-mode", "bypassPermissions", "--setting-sources", "project", "--strict-mcp-config",
			"--settings", sandbox.Config + "/" + settingsFile, "--tools", claudeTools, "--no-session-persistence", "--output-format", "stream-json", "--verbose"}
		if schema != "" {
			args = append(args, "--json-schema", schema)
		}
		return args
	},

	read: readClaude,
}

const claudeTools = "Bash,Read,Edit,Write,NotebookEdit,Glob,Grep,Task,TaskStop,Skill"

// claudeLine has what we use of a line. Claude Code prints many more kinds and fields.
type claudeLine struct {
	Type    string
	Subtype string
	// system init
	SandboxEnabled *bool `json:"sandbox_enabled"`
	// assistant and user
	Message struct {
		ID         string
		StopReason string `json:"stop_reason"`
		Content    json.RawMessage
	}
	// rate_limit_event
	RateLimitInfo struct {
		Status   string
		ResetsAt int64
	} `json:"rate_limit_info"`
	// result
	IsError          bool            `json:"is_error"`
	APIErrorStatus   int             `json:"api_error_status"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	TotalCost        float64         `json:"total_cost_usd"`
	Errors           []string
	Usage            struct {
		Input      int `json:"input_tokens"`
		Output     int `json:"output_tokens"`
		CacheRead  int `json:"cache_read_input_tokens"`
		CacheWrite int `json:"cache_creation_input_tokens"`
	}
}

type claudeBlock struct {
	Type, Text, Thinking string
	ID, Name             string
	Input                json.RawMessage
	ToolUseID            string `json:"tool_use_id"`
	Content              json.RawMessage
	IsError              bool `json:"is_error"`
}

func readClaude(t *turn, raw []byte) {
	var line claudeLine
	if json.Unmarshal(raw, &line) != nil {
		return // it is nothing that the answer depends on
	}
	switch line.Type {
	case "system":
		// It ignores settings that it cannot read, and then has no sandbox.
		if line.Subtype == "init" && (line.SandboxEnabled == nil || !*line.SandboxEnabled) {
			t.stop(fmt.Errorf("claude runs without its sandbox, so the agent could read its sign-in"))
		}
	case "assistant", "user":
		var blocks []claudeBlock
		if json.Unmarshal(line.Message.Content, &blocks) != nil {
			return // a text of the user, which is our own prompt
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if line.Type == "assistant" { // and not what the program itself tells the model
					t.message(b.Text, line.Message.StopReason)
				}
			case "thinking":
				t.thought(b.Thinking)
			case "tool_use":
				t.toolStarted(b.ID, b.Name, b.Input)
			case "tool_result":
				t.toolFinished(b.ToolUseID, !b.IsError, claudeText(b.Content))
			}
		}
	case "rate_limit_event":
		if line.RateLimitInfo.Status == "rejected" && line.RateLimitInfo.ResetsAt > 0 {
			t.resets = time.Unix(line.RateLimitInfo.ResetsAt, 0)
		}
	case "result":
		// There is another one when the agent goes on, after a command in the background. The
		// last one counts.
		t.complete, t.failure, t.limit = false, "", nil
		u := line.Usage
		t.usage(u.Input, u.Output, u.CacheRead, u.CacheWrite, line.TotalCost)
		switch {
		case line.IsError && line.APIErrorStatus == 429:
			t.limited(line.Result)
		case line.IsError || line.Subtype != "success":
			t.failure = strings.TrimSpace(line.Subtype + ": " + strings.Join(append(line.Errors, line.Result), "\n"))
		case t.schema && (len(line.StructuredOutput) == 0 || string(line.StructuredOutput) == "null"):
			t.failure = "it gave no answer in the form that was asked for: " + line.Result
		case t.schema:
			t.complete, t.answer = true, string(line.StructuredOutput)
		default:
			t.complete, t.answer = true, line.Result
		}
	}
}

// claudeText returns the text of a tool's result: a string, or a list of blocks.
func claudeText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []claudeBlock
	_ = json.Unmarshal(raw, &blocks)
	var all []string
	for _, b := range blocks {
		if b.Text != "" {
			all = append(all, b.Text)
		}
	}
	return strings.Join(all, "\n")
}
