package updater

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Systemd is the machine's systemd.
type Systemd struct{}

// Stop waits until the unit has stopped.
func (Systemd) Stop(ctx context.Context, unit string) error {
	_, err := systemctl(ctx, "stop", unit)
	return err
}

// Start starts the unit, also when systemd has given up on it.
func (Systemd) Start(ctx context.Context, unit string) error {
	_, _ = systemctl(ctx, "reset-failed", unit) // it fails for a unit that has not failed
	_, err := systemctl(ctx, "start", unit)
	return err
}

// Reload reads the units again.
func (Systemd) Reload(ctx context.Context) error {
	_, err := systemctl(ctx, "daemon-reload")
	return err
}

// Status says whether the unit runs, and what its program has told systemd.
func (Systemd) Status(ctx context.Context, unit string) (active bool, text string, err error) {
	out, err := systemctl(ctx, "show", "--property=ActiveState", "--property=StatusText", unit)
	if err != nil {
		return false, "", err
	}
	for _, line := range strings.Split(out, "\n") {
		switch name, value, _ := strings.Cut(line, "="); name {
		case "ActiveState":
			active = value == "active"
		case "StatusText":
			text = value
		}
	}
	return active, text, nil
}

func systemctl(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("systemctl %s: %w: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return stdout.String(), nil
}
