package main

import "encoding/json"

// toolCall is a tool that the program calls before it ends. An argument such as #17 is the delivery of that issue.
type toolCall struct {
	Name string
	Args map[string]any
}

// command is one line of the input. Only one of the fields is there.
type command struct {
	Delivery *struct { // make it, or change it
		Issue                int
		Title, State, Reason string
	}
	Task *struct { // a task of the delivery: make it, or go on with the one that runs
		Issue  int
		Events []struct {
			Type string
			Data json.RawMessage
		}
		End bool
	}
	Issue *struct { // an open issue at GitHub: make it, or change it
		Number      int
		Title, Body string
	}
	Lose   bool      // GitHub opens the next new issue, or changes one, and its answer gets lost
	Refine *struct { // how the agent that refines an issue ends its round: with one of these
		Asks, Title, Text, Fail string
	}
	Look json.RawMessage // what the next look of a steward returns, as a StepResult
	Pull *struct {       // an open pull request at GitHub: make it, or close it
		Number    int
		Title, By string
		Closed    bool
		Passed    bool `json:"passed"` // its checks
	}
	Chief *struct { // the runner of the chief, and what its program does with the question that it has
		Runner    *bool // connect it, or let it vanish
		Say, Done string
		Fail      string
		Used      bool // with Fail: the plan has reached its limit
		Calls     []toolCall
	}
	Try *struct { // a merge rule takes up the commit of the delivery, and leaves it to the owner or not
		Issue   int
		Refused string
		Waits   bool // GitHub was not asked yet
	}
	Propose string    // an agent asks for this host in the project
	Prepare string    // and for this script
	Reason  string    // of the agent
	Project *struct { // make it, or give it another repository
		Name, Repo string
		Broken     bool // so that the Hub cannot read it
	}
	Log    string // a line for the log of the Hub
	Prune  string // remove the transcript of the task with this id
	Stop   bool   // end all connections and answer none
	Start  bool   // at the same address, with what is stored
	Revoke bool   // the session of the browser
}

func parse(line []byte) (c command, err error) {
	err = json.Unmarshal(line, &c)
	return c, err
}
