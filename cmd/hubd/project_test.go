package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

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
	for _, want := range []string{"web, a new project", "agent", `a\u001b[2J b`, "sandbox.hosts: its tasks can reach a.example\n", "+ |     - a.example\n", "hubd project approve -db " + quoted + " " + id + "\n", "hubd project reject -db " + quoted + " " + id + "\n"} {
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

// No text of a client gets to the left, where the signs and the words of the Hub are.
func TestNoTextLooksLikeASign(t *testing.T) {
	for name, filler := range map[string]string{"spaces": strings.Repeat(" ", 200), "tabs": strings.Repeat("\t", 9), "letters": strings.Repeat("=", 200)} {
		for n := range 100 {
			diff := columns("--- version 1\n+++ what is asked for\n@@ -1,1 +1,2 @@\n web\n+    : " + strings.Repeat("x", n) + filler + "-    $(evil)" + filler + "+    true\n")
			lines := strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
			if lines[3] != "  | web" || !strings.HasPrefix(lines[4], "+ |     :") {
				t.Fatalf("%s: %s", name, diff)
			}
			for _, line := range lines[5:] {
				if !strings.HasPrefix(line, "+ » ") {
					t.Fatalf("%s, %d: the line %q in\n%s", name, n, line, diff)
				}
			}
			for _, line := range lines {
				if utf8.RuneCountInString(line) > 79 || strings.Contains(line, strings.Repeat(" ", 17)) || strings.Contains(line, "\t") {
					t.Fatalf("%s, %d: the line %q in\n%s", name, n, line, diff)
				}
			}
		}
	}

	path := filepath.Join(t.TempDir(), "hub.db")
	db, err := store.Open(t.Context(), path, clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	long := strings.Repeat("x", 300)
	_, _, err = db.ApplyProject(t.Context(), project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://example.com/r.git", Tools: &project.Tools{Mcp: []string{long + "weakens nothing"}}}, "agent", strings.Repeat("日", 40)+long+"weakens nothing")
	if !errors.As(err, new(*store.WaitsError)) {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := proposals(t.Context(), db, "hub.db", &out); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if utf8.RuneCountInString(line)+strings.Count(line, "日") > 79 && !strings.HasPrefix(line, "To ") || strings.HasPrefix(line, "x") || strings.HasPrefix(line, "weakens  ") && !strings.Contains(line, "tools.mcp: ") {
			t.Errorf("the line %q", line)
		}
	}
}
