// Package systemd tells systemd how a service does. The text is in `systemctl status`, and the
// updater reads it.
package systemd

import (
	"errors"
	"net"
)

const (
	// Connected is the status of a runner that the Hub has accepted. The updater of one release
	// reads it from the runner of the next, so it does not change.
	Connected = "connected to the Hub"
	// NotConnected is the status of a runner without a connection.
	NotConnected = "not connected to the Hub"
)

// Status sends the status of this process to the socket in NOTIFY_SOCKET. With no socket, it does nothing.
func Status(socket, text string) error {
	if socket == "" {
		return nil
	}
	conn, err := net.Dial("unixgram", socket)
	if err != nil {
		return err
	}
	_, err = conn.Write([]byte("STATUS=" + text))
	return errors.Join(err, conn.Close())
}
