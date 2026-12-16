package vendors

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/bketelsen/constellation/internal/runner/sandbox"
)

// codexSettings turn on a sandbox for the agent's commands that closes the sign-in, and
// turn off what would come along from the owner's account. A command can reach every host
// that the program itself can, but has no sign-in to use there.
var codexSettings = []string{
	"-c", `default_permissions="runner"`,
	"-c", `permissions.runner.extends=":workspace"`,
	"-c", `permissions.runner.filesystem={"` + sandbox.SignIn + `"="deny","` + sandbox.Home + `"="write","` + sandbox.Cache + `"="write","` + sandbox.Work + `/.git"="write"}`,
	"-c", "permissions.runner.network.enabled=true",
	"-c", "shell_environment_policy.set=" + commandsTable(),
}

// commandsTable is sandbox.CommandEnv as a table of Codex's settings.
func commandsTable() string {
	var all []string
	for _, entry := range sandbox.CommandEnv {
		name, value, _ := strings.Cut(entry, "=")
		all = append(all, name+"="+strconv.Quote(value))
	}
	return "{" + strings.Join(all, ",") + "}"
}

// codex is Codex in its mode without a person.
var codex = vendor{
	signIn: "auth.json",
	home:   "CODEX_HOME",
	hosts:  []string{"chatgpt.com", "auth.openai.com"},
	command: func(program, model, schema string) []string {
		args := append([]string{program, "exec", "--json", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--model", model, "--disable", "apps", "--disable", "plugins", "--disable", "multi_agent",
			"-c", `web_search="disabled"`, "-c", "analytics.enabled=false", "-c", "check_for_update_on_startup=false"}, codexSettings...)
		if schema != "" {
			args = append(args, "--output-schema", sandbox.Config+"/"+schemaFile)
		}
		return append(args, "-")
	},
	probe: func(program string, command ...string) []string {
		return append(append(append([]string{program, "sandbox"}, codexSettings...), "--"), command...)
	},
	read: readCodex,
}

// codexLine has what we use of a line.
type codexLine struct {
	Type  string
	Item  json.RawMessage
	Usage struct {
		Input      int `json:"input_tokens"`
		Cached     int `json:"cached_input_tokens"`
		CacheWrite int `json:"cache_write_input_tokens"`
		Output     int `json:"output_tokens"`
	}
	Error struct{ Message string }
	// error
	Message string
}

type codexItem struct {
	ID, Type, Text, Status string
	Command                string
	Output                 string `json:"aggregated_output"`
	ExitCode               *int   `json:"exit_code"`
	Changes                json.RawMessage
}

func readCodex(t *turn, raw []byte) {
	var line codexLine
	if json.Unmarshal(raw, &line) != nil {
		return
	}
	switch line.Type {
	case "item.started", "item.completed":
		readCodexItem(t, line.Item, line.Type == "item.completed")
	case "turn.completed":
		// The input of Codex counts what came from the cache too.
		u := line.Usage
		t.usage(max(0, u.Input-u.Cached-u.CacheWrite), u.Output, u.Cached, u.CacheWrite, 0)
		t.complete = true
	case "turn.failed", "error":
		// It says an error also when it tries again by itself. Only a turn that does not
		// complete has failed.
		text := line.Error.Message
		if text == "" {
			text = line.Message
		}
		t.complete, t.failure, t.limit = false, "", nil // the last one counts
		if strings.Contains(strings.ToLower(text), "usage limit") {
			t.limited(text)
		} else {
			t.failure = text
		}
	}
	if t.complete {
		t.failure, t.limit = "", nil
	}
}

func readCodexItem(t *turn, raw json.RawMessage, done bool) {
	var item codexItem
	if json.Unmarshal(raw, &item) != nil || item.ID == "" {
		return
	}
	switch item.Type {
	case "agent_message":
		if done {
			t.answer = item.Text
			t.message(item.Text, "")
		}
		return
	case "reasoning":
		if done {
			t.thought(item.Text)
		}
		return
	case "error", "todo_list":
		return
	}
	// A tool. Some are only told of when they are done.
	args, _ := json.Marshal(map[string]string{"command": item.Command})
	if item.Type != "command_execution" {
		args = raw
	}
	if len(item.Changes) > 0 {
		args = item.Changes
	}
	t.toolStarted(item.ID, item.Type, args)
	if done {
		ok := item.Status == "completed" && (item.ExitCode == nil || *item.ExitCode == 0)
		output := item.Output
		if output == "" && item.ExitCode != nil {
			output = "exit status " + strconv.Itoa(*item.ExitCode)
		}
		t.toolFinished(item.ID, ok, output)
	}
}
