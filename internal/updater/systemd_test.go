package updater

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSystemdStatus(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for answer, want := range map[string]struct {
		active bool
		text   string
	}{
		`ActiveState=active\nStatusText=connected to the Hub\n`:       {true, "connected to the Hub"},
		`StatusText=\nActiveState=activating\n`:                       {false, ""},
		`ActiveState=inactive\nStatusText=not connected to the Hub\n`: {false, "not connected to the Hub"},
	} {
		script := "#!/bin/sh\n[ \"$*\" = 'show --property=ActiveState --property=StatusText x.service' ] && printf '" + answer + "'\n"
		if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil { //nolint:gosec // a program of the test
			t.Fatal(err)
		}
		if active, text, err := (Systemd{}).Status(context.Background(), "x.service"); active != want.active || text != want.text || err != nil {
			t.Errorf("%s is %v, %q, %v", answer, active, text, err)
		}
	}
	if err := (Systemd{}).Stop(context.Background(), "x.service"); err == nil {
		t.Error("a systemctl that fails is taken for a yes")
	}
}
