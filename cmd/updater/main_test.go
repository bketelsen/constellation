package main

import (
	"os"
	"testing"
)

// systemctl and every other program that the updater starts gets its environment.
func TestTokenLeavesTheEnvironment(t *testing.T) {
	t.Setenv(tokenVariable, "made up")
	token, err := takeToken()
	if _, found := os.LookupEnv(tokenVariable); token != "made up" || found || err != nil {
		t.Errorf("got %q, still there: %v, %v", token, found, err)
	}
}
