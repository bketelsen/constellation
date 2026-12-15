//go:build unix

package pluginhost

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The test binary is also the plugin: the host starts it with "plugin" and the
// name of what it does wrong, if anything. It writes JSON by hand, because it
// must be able to break the protocol. It says on stderr what it saw.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "plugin" {
		runPlugin(os.Args[2], os.Args[3:])
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// finishSteps is how often the plugin "finish" waits for the test after it closed
// its output. A Hub that takes the closed output for an exit kills it meanwhile:
// with one step the plugin was sometimes faster.
const finishSteps = 50

func runPlugin(behavior string, args []string) {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(os.Stderr, format+"\n", args...) }
	write := func(format string, args ...any) { _, _ = fmt.Printf(format+"\n", args...) }
	id, version, events, hooks := "guard", "0.1.0", `"task.state"`, ""
	switch behavior {
	case "named", "write-as":
		id = args[0]
	case "exit":
		say("cannot go on: \x1b[31mred")
		os.Exit(3)
	case "mute":
		select {}
	case "wrong-id":
		id = "other"
	case "wrong-version":
		version = `2\u001b[2J`
	case "wrong-event":
		events = `"task.state", "text.delta"`
	case "wrong-hook":
		hooks = `{"on": "task.queued"}`
	case "env":
		// Not the values: the Hub clips a long line and drops lines over its limit.
		_, token := os.LookupEnv("CONSTELLATION_TOKEN")
		say("env lang=%t token=%t", os.Getenv("LANG") == "C.UTF-8", token)
	case "hold": // keeps its end of the pipe open until it is killed
		if _, err := os.OpenFile(args[0], os.O_WRONLY, 0); err != nil {
			os.Exit(1)
		}
		select {}
	}
	lines := bufio.NewScanner(os.Stdin)
	lines.Buffer(nil, maxLine)
	for lines.Scan() {
		var m struct {
			ID            json.RawMessage
			Method        string
			Params        struct{ Data struct{ State string } }
			Result, Error json.RawMessage
		}
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil {
			say("bad line: %v", err)
			os.Exit(1)
		}
		switch m.Method {
		case "initialize":
			write(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"id":%q,"version":"%s"}}`, m.ID, id, version)
		case "register":
			write(`{"jsonrpc":"2.0","id":%s,"result":{"subscriptions":[%s],"hooks":[%s]}}`, m.ID, events, hooks)
			switch behavior {
			case "deaf":
				select {}
			case "write-as":
				write("%s", strings.Join(args[1:], " "))
			case "write":
				write("%s", strings.Join(args, " "))
			case "long":
				write("%s", strings.Repeat("x", maxLine+1))
			case "child":
				child := exec.Command(os.Args[0], "plugin", "hold", args[0])
				child.Stdout, child.Stderr = os.Stdout, os.Stderr
				if err := child.Start(); err != nil {
					os.Exit(1)
				}
			}
		case "event":
			say("event %s", m.Params.Data.State)
			if m.Params.Data.State == "failed" {
				os.Exit(3)
			}
		case "ping":
			write(`{"jsonrpc":"2.0","id":%s,"result":{}}`, m.ID)
			say("ping")
		case "shutdown":
			if behavior == "stay" {
				say("no")
				continue
			}
			write(`{"jsonrpc":"2.0","id":%s,"result":{}}`, m.ID)
			if behavior == "finish" { // its work after its output ended
				gate, err := os.Open(args[0])
				if err != nil {
					os.Exit(1)
				}
				_ = os.Stdout.Close()
				for step := range finishSteps {
					say("step %d.", step)
					if _, err := io.ReadFull(gate, make([]byte, 1)); err != nil { // the test lets it go on
						os.Exit(1)
					}
				}
				if err := os.WriteFile(args[1], []byte("saved"), 0o600); err != nil {
					os.Exit(1)
				}
			}
			say("bye")
			return
		default:
			say("answer %s%s", string(m.Result), string(m.Error))
		}
	}
}
