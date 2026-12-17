package sidecartest

import (
	"os"
	"strings"
	"testing"
)

// SeesProcesses skips a test whose command looks at the sidecar in /proc, or goes past it up to the
// runner, where /proc hides the processes that a user cannot trace. The sidecar is one of them. A
// systemd service with ProtectProc=invisible has such a /proc, as that of the chief has.
func SeesProcesses(t testing.TB) {
	t.Helper()
	mounts, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		t.Fatal(err)
	}
	if hidesProcesses(string(mounts)) {
		t.Skip("/proc hides the sidecar here (hidepid), which this test has to find there")
	}
}

// hidesProcesses says it of the last mount on /proc, which covers the others.
func hidesProcesses(mounts string) (hides bool) {
	for line := range strings.Lines(mounts) {
		f := strings.Fields(line)
		if len(f) < 4 || f[1] != "/proc" {
			continue
		}
		hides = false
		for option := range strings.SplitSeq(f[3], ",") {
			if how, ok := strings.CutPrefix(option, "hidepid="); ok {
				hides = how != "0" && how != "off"
			}
		}
	}
	return hides
}
