package systemd

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify")
	socket, err := net.ListenPacket("unixgram", path)
	// Claude Code gives its commands a sandbox that forbids Unix sockets.
	if (errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)) && os.Getenv("SANDBOX_TESTS") != "required" {
		t.Skipf("this system does not let the test make a Unix socket: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close() //nolint:errcheck // only read
	if err := Status(path, Connected); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 100)
	n, _, err := socket.ReadFrom(got)
	if err != nil || string(got[:n]) != "STATUS=connected to the Hub" {
		t.Errorf("systemd got %q, %v", got[:n], err)
	}
	if err := Status("", Connected); err != nil {
		t.Errorf("without systemd: %v", err)
	}
}
