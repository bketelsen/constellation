package sidecartest

import "testing"

func TestHidesProcesses(t *testing.T) {
	const plain = "proc /proc proc rw,nosuid,nodev,noexec,relatime 0 0\n"
	for mounts, want := range map[string]bool{
		"":    false,
		plain: false,
		"proc /proc proc rw,relatime,hidepid=off 0 0\n":               false,
		"proc /proc proc rw,relatime,hidepid=invisible 0 0\n":         true,
		"proc /proc proc rw,hidepid=2,gid=4 0 0\n":                    true,
		plain + "proc /proc proc rw,hidepid=ptraceable 0 0\n":         true,
		"proc /proc proc rw,hidepid=invisible 0 0\n" + plain:          false,
		plain + "proc /srv/jail/proc proc rw,hidepid=invisible 0 0\n": false,
	} {
		if got := hidesProcesses(mounts); got != want {
			t.Errorf("%q: %v, want %v", mounts, got, want)
		}
	}
}
