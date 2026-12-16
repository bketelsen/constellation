package vendors

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/runner/sandbox"
)

// claude is Claude Code in its mode without a person.
var claude = vendor{
	signIn: ".credentials.json",
	home:   "CLAUDE_CONFIG_DIR",
	// Without a time from the agent, a command has 2 minutes in the foreground, and the whole check
	// of a project takes longer. 10 minutes is also the most that an agent can ask for there.
	env: []string{"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "BASH_DEFAULT_TIMEOUT_MS=600000"},
	// Every sub-agent that its Task tool starts uses the model of the task. The variable alone
	// is only a default, which a model named at the start of a sub-agent or in an agent
	// definition overrides; the FORCE variable (Claude Code 2.1.257 and later) ends that.
	perModel: func(model string) []string {
		return []string{"CLAUDE_CODE_SUBAGENT_MODEL=" + model, "CLAUDE_CODE_SUBAGENT_MODEL_FORCE=1"}
	},
	commandsEnv: "CLAUDE_ENV_FILE",
	// Older versions let a sub-agent that names a model override the task's model.
	minVersion: "2.1.257",
	hosts:      []string{"api.anthropic.com", "platform.claude.com"},
	tools:      []string{"bwrap", "socat"},
	// Its sandbox covers the files that could change what a shell, git or itself does.
	clutter: []string{".bash_profile", ".bashrc", ".claude/agents", ".claude/commands", ".claude/hooks", ".claude/launch.json", ".claude/loop.md", ".claude/output-styles",
		".claude/routines", ".claude/scheduled_tasks.json", ".claude/settings.json", ".claude/settings.local.json", ".claude/skills", ".claude/workflows",
		".gitconfig", ".gitmodules", ".idea", ".mcp.json", ".profile", ".ripgreprc", ".vscode", ".zprofile", ".zshrc"},

	// Its file tools run outside its sandbox, so a rule keeps them from the sign-in. A hook
	// runs outside of it too, and an agent can write one into the project's settings.
	settings: func(hosts []string) ([]byte, error) {
		return json.Marshal(map[string]any{
			"disableAllHooks":           true,
			"disableClaudeAiConnectors": true,
			"attribution":               map[string]string{"commit": "", "pr": ""},
			"permissions":               map[string]any{"deny": []string{"Read(/" + sandbox.SignIn + "/**)", "Edit(/" + sandbox.SignIn + "/**)"}},
			"sandbox": map[string]any{
				"enabled": true, "failIfUnavailable": true, "allowUnsandboxedCommands": false,
				"filesystem": map[string]any{"allowWrite": []string{sandbox.Work, sandbox.Home, sandbox.Cache, "/tmp"}, "denyRead": []string{sandbox.SignIn}},
				"network":    map[string]any{"allowedDomains": append([]string{}, hosts...), "strictAllowlist": true},
			},
		})
	},

	// No settings but ours: those of a project can name a command that the program runs outside
	// its sandbox, such as apiKeyHelper, and an agent can write them. The instructions of a
	// project come with its settings, so a text asks for them. The tools are a list of what an
	// agent may have, because there are others that work in the owner's account, such as for
	// scheduled tasks and messages to other sessions, or that search the web.
	command: func(program, model, schema string) []string {
		args := []string{program, "-p", "--model", model, "--permission-mode", "bypassPermissions", "--setting-sources", "", "--strict-mcp-config",
			"--append-system-prompt", claudeInstructions,
			"--settings", sandbox.Config + "/" + settingsFile, "--tools", claudeTools, "--no-session-persistence", "--output-format", "stream-json", "--verbose"}
		if schema != "" {
			args = append(args, "--json-schema", schema)
		}
		return args
	},

	// With its sandbox as in a task, although there is no command that would run in it: what the
	// settings ask for is then the same, and the program says whether it has read them.
	chat: func(program, model, system string, tools bool) []string {
		args := []string{program, "-p", "--model", model, "--effort", "low", "--permission-mode", "bypassPermissions", "--setting-sources", "", "--strict-mcp-config",
			"--system-prompt", system, "--settings", sandbox.Config + "/" + settingsFile, "--tools", "", "--no-session-persistence",
			"--output-format", "stream-json", "--include-partial-messages", "--verbose"}
		if tools {
			args = append(args, "--mcp-config", sandbox.Config+"/"+toolsFile)
		}
		return args
	},
	server: func(command []string) ([]byte, error) {
		return json.Marshal(map[string]any{"mcpServers": map[string]any{claudeServer: map[string]any{"type": "stdio", "command": command[0], "args": command[1:]}}})
	},
	toolName: func(name string) string { return "mcp__" + claudeServer + "__" + name },

	read: readClaude,
}

const claudeInstructions = "Before anything else, read CLAUDE.md in the checkout, or AGENTS.md when there is none, and follow it as the instructions of this project, also for the directories that you change. Skills of the project are in .claude/skills or .agents/skills: read the SKILL.md of one when its task is yours. Git does not show new files with some names here, such as .mcp.json and .claude/settings.json: when your change needs one, add it with git add --force. Your home is /home/agent: your file tools need that path, and ~ means it only in a command."

// claudeServer is the name of our tools there.
const claudeServer = "hub"

const claudeTools = "Bash,Read,Edit,Write,NotebookEdit,Glob,Grep,Task,TaskStop,Skill"

// claudeLine has what we use of a line. Claude Code prints many more kinds and fields.
type claudeLine struct {
	Type    string
	Subtype string
	// system init
	SandboxEnabled *bool `json:"sandbox_enabled"`
	Tools          *[]string
	// stream_event
	Event struct {
		Type         string
		Delta        struct{ Type, Text string }
		ContentBlock struct{ Type, Name string } `json:"content_block"`
	}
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

var errNoSandbox = errors.New("claude runs without its sandbox, or does not say that it has one, so the agent could read its sign-in")

var errTools = errors.New("claude has tools that it was not given, or not those that it was given, so it does not answer here")

func readClaude(t *turn, raw []byte) {
	var line claudeLine
	if json.Unmarshal(raw, &line) != nil {
		return // it is nothing that the answer depends on
	}
	switch line.Type {
	case "system":
		// It ignores settings that it cannot read, and then has no sandbox.
		if line.Subtype == "init" {
			t.boxed = line.SandboxEnabled != nil && *line.SandboxEnabled
			if !t.boxed {
				t.stop(errNoSandbox)
			} else if t.task.bare && !t.hasOnlyOurs(line.Tools) {
				t.stop(errTools)
			}
		}
	case "stream_event":
		switch {
		case !t.task.bare || !t.boxed || t.refused != nil:
		case t.forbids(line.Event.ContentBlock.Type, line.Event.ContentBlock.Name):
			t.stop(errTools)
		case line.Event.Type == "message_start":
			t.soFar = "" // the last message is the answer
		case line.Event.Delta.Type == "text_delta" && line.Event.Delta.Text != "":
			t.soFar += line.Event.Delta.Text
			t.task.say(t.soFar)
		}
	case "assistant", "user":
		var blocks []claudeBlock
		if json.Unmarshal(line.Message.Content, &blocks) != nil {
			return // a text of the user, which is our own prompt
		}
		for _, b := range blocks {
			if t.task.bare && t.forbids(b.Type, b.Name) {
				t.stop(errTools) // whatever its first line said
				return
			}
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
		if !t.boxed {
			t.stop(errNoSandbox)
			return
		}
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

// hasOnlyOurs says whether the program has exactly the tools that it was given. A nil list says nothing.
func (t *turn) hasOnlyOurs(has *[]string) bool {
	return has != nil && slices.Equal(slices.Sorted(slices.Values(*has)), slices.Sorted(slices.Values(t.task.has)))
}

// forbids says whether a block is a call of a tool that is not ours, also of one that runs at the vendor.
func (t *turn) forbids(block, name string) bool {
	return strings.HasSuffix(block, "tool_use") && (block != "tool_use" || !slices.Contains(t.task.has, name))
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
