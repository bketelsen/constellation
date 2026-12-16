package systemd

import (
	"net"
	"path/filepath"
	"testing"
)

func TestStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify")
	socket, err := net.ListenPacket("unixgram", path)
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
