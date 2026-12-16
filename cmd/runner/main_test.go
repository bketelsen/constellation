package main

import (
	"strings"
	"testing"
)

// The runner says what is wrong before it touches the work directory, and never
// repeats the token.
func TestBadArguments(t *testing.T) {
	const token = "cst_runner_01ARZ3NDEKTSV4RRFFQ69G5FAV_hunter2"
	flags := []string{"-hub", "https://hub.example", "-work", "/dev/null/work", "sidecar"}
	for name, tc := range map[string]struct {
		token string
		args  []string
		want  string
	}{
		"no arguments":           {token, nil, "-hub, -work and the sidecar's command are required"},
		"no sidecar":             {token, flags[:4], "-hub, -work and the sidecar's command are required"},
		"no token":               {"", flags, "must have a runner's token"},
		"the token of a client":  {"cst_client_hunter2", flags, "must have a runner's token"},
		"another kind of secret": {"hunter2", flags, "must have a runner's token"},
		"a chief without Claude": {token, append([]string{"-chief"}, flags...), "-chief needs -claude"},
		"a bad work directory":   {token, flags, "work directory: "},
	} {
		err := run(t.Context(), tc.token, tc.args, t.Output())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the error repeats the token: %v", name, err)
		}
	}
}

func TestLabels(t *testing.T) {
	facts := machine()
	if facts.Cpus < 1 || facts.Os == "" || facts.Arch == "" {
		t.Errorf("facts %+v", facts)
	}
	facts.Os, facts.Arch, facts.Tools = "linux", "amd64", map[string]string{"git": ""}
	got := ""
	for _, label := range allLabels(facts, "gpu, tool:git,") {
		got += string(label) + " "
	}
	if want := "arch:amd64 gpu os:linux tool:git "; got != want {
		t.Errorf("labels %q, want %q", got, want)
	}
}
