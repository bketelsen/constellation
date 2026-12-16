package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// pairBrowser prints a link that pairs one browser, and in a terminal its QR code too.
func pairBrowser(ctx context.Context, db *store.Store, name string, onLoopback bool, out io.Writer) error {
	local, address, err := db.Addresses(ctx)
	if err != nil {
		return err
	}
	if onLoopback || address == "" {
		address = local
	}
	if address == "" {
		return errors.New("the Hub has no address for browsers yet: start hubd serve first, with an address on loopback or on the tailnet")
	}
	code, err := auth.NewPairing(ctx, db, name, time.Now())
	if err != nil {
		return err
	}
	// Browsers do not send what is after the #, so the code is in no log of an address.
	link := address + "/#pair=" + code
	text := fmt.Sprintf("Open this link within %d minutes in the browser to pair. It works once.\n\n%s\n", int(auth.PairingTime.Minutes()), link)
	if file, ok := out.(*os.File); ok {
		if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			code, err := qrcode.New(link, qrcode.Low)
			if err != nil {
				return err
			}
			text += "\n" + code.ToSmallString(false)
		}
	}
	_, err = io.WriteString(out, text)
	return err
}

// localHosts are the names under which a browser on this machine reaches an address to listen
// on, with the port. There are none when the address is not on loopback.
func localHosts(address net.Addr) []string {
	tcp, ok := address.(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() && !tcp.IP.IsUnspecified() {
		return nil
	}
	port := fmt.Sprintf("%d", tcp.Port)
	hosts := []string{net.JoinHostPort("localhost", port)}
	for _, ip := range []string{"127.0.0.1", "::1"} {
		hosts = append(hosts, strings.ToLower(net.JoinHostPort(ip, port)))
	}
	return hosts
}
