package main

import "encoding/json"

// command is one line of the input. Only one of the fields is there.
type command struct {
	Delivery *struct { // make it, or change it
		Issue                int
		Title, State, Reason string
	}
	Stop   bool // end all connections and answer none
	Start  bool // at the same address, with what is stored
	Revoke bool // the session of the browser
}

func parse(line []byte) (c command, err error) {
	err = json.Unmarshal(line, &c)
	return c, err
}
