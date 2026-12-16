package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// Without any paired browser, the person at the Hub's machine reads a change and approves it.
func TestApproveAProjectOnTheMachine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "the owner's.db")
	command := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(t.Context(), append([]string{"project", args[0], "-db", path}, args[1:]...), &out, &out)
		return out.String(), err
	}
	ask := func(host project.Host) (id string) {
		db, err := store.Open(t.Context(), path, clock.Real{})
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = db.ApplyProject(t.Context(), project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://example.com/r.git", Sandbox: &project.Sandbox{Hosts: []project.Host{host}}}, "agent", "a\x1b[2J\nb")
		waits, ok := errors.AsType[*store.WaitsError](err)
		if !ok {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return string(waits.Proposal.ID)
	}
	if out, err := command("proposals"); err != nil || out != "no change of a project waits for an approval\n" {
		t.Errorf("%q, %v", out, err)
	}
	id := ask("a.example")
	quoted := "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	out, err := command("proposals")
	for _, want := range []string{"web, a new project", "agent", `a\u001b[2J b`, "sandbox.hosts: its tasks can reach a.example\n", "+    - a.example\n", "hubd project approve -db " + quoted + " " + id + "\n", "hubd project reject -db " + quoted + " " + id + "\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
	if err != nil || strings.Contains(out, "\x1b") {
		t.Errorf("%v, %q", err, out)
	}
	db, err := store.Open(t.Context(), path, clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	seen, err := db.WaitingProposals(t.Context())
	if err != nil || len(seen) != 1 {
		t.Fatalf("%+v, %v", seen, err)
	}
	gone := seen[0]
	gone.ID = "01JF8Z5Y0Q4M3V7K2N6P9R1T3X" // its client asked for something else meanwhile
	var listed bytes.Buffer
	if err := show(t.Context(), db, path, append([]api.ProjectProposal{gone}, seen...), &listed); err != nil || listed.String() != out {
		t.Errorf("beside one that is gone: %v, %s", err, listed.String())
	}
	if out, err := command("approve", id); err != nil || out != "approved; web is now version 1\n" {
		t.Errorf("%q, %v", out, err)
	}
	listed.Reset()
	if err := show(t.Context(), db, path, seen, &listed); err != nil || listed.String() != "no change of a project waits for an approval\n" {
		t.Errorf("one that was decided: %v, %s", err, listed.String())
	}
	if out, err := command("reject", ask("b.example")); err != nil || out != "rejected; web stays as it is\n" {
		t.Errorf("%q, %v", out, err)
	}
	if _, err := command("approve", id); !errors.Is(err, store.ErrDecided) {
		t.Errorf("a second time: %v", err)
	}
}
