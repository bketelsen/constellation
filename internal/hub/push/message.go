// Package push sends notifications to the browsers of the owner, through the push service of
// each browser (ADR-0024).
package push

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
)

// contact is what push services get to reach the sender (RFC 8292). It is the same for each Hub,
// and says nothing about its owner.
const contact = "https://github.com/bketelsen/constellation"

// services are the hosts that the Hub sends to. One with a dot in front stands for all below it.
// The address comes from a browser, so without this list it could be one of the private network.
var services = []string{"fcm.googleapis.com", "web.push.apple.com", "updates.push.services.mozilla.com", ".notify.windows.com"}

// Errors of a subscription.
var (
	// ErrService is returned for an address that is at no known push service.
	ErrService = errors.New("the Hub does not know this browser's push service")
	// ErrKeys is returned for keys that no browser makes.
	ErrKeys = errors.New("the keys of the subscription are wrong")
	// ErrGone is returned when the browser does not want messages any more.
	ErrGone = errors.New("the browser has ended its notifications")
)

// check finds what is wrong with a subscription.
func check(s store.PushSubscription) error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return ErrService
	}
	known := false
	for _, service := range services {
		known = known || u.Host == service || service[0] == '.' && strings.HasSuffix(u.Host, service)
	}
	if !known {
		return ErrService
	}
	if _, err := ecdh.P256().NewPublicKey(s.PublicKey); err != nil || len(s.Auth) != 16 {
		return ErrKeys
	}
	return nil
}

// plainSize is the length of each text with its filling, so that the length says nothing. With it
// a message is below the 4096 bytes that each service has to take.
const plainSize = 2048

// encrypt makes the body of a message that only the browser can read: RFC 8291, in one record of
// RFC 8188. The key and the salt are for this message alone.
func encrypt(s store.PushSubscription, text []byte, key *ecdh.PrivateKey, salt []byte, size int) ([]byte, error) {
	if len(text) >= size {
		return nil, fmt.Errorf("the text has %d bytes", len(text))
	}
	browser, err := ecdh.P256().NewPublicKey(s.PublicKey)
	if err != nil {
		return nil, err
	}
	shared, err := key.ECDH(browser)
	if err != nil {
		return nil, err
	}
	ours := key.PublicKey().Bytes()
	secret, err := hkdf.Key(sha256.New, shared, s.Auth, "WebPush: info\x00"+string(s.PublicKey)+string(ours), 32)
	if err != nil {
		return nil, err
	}
	content, err := hkdf.Key(sha256.New, secret, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, secret, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(content)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, size)
	copy(plain, text)
	plain[len(text)] = 2 // the end of the text in the last record; zeros fill the rest
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, 4096)
	out = append(out, byte(len(ours)))
	out = append(out, ours...)
	return gcm.Seal(out, nonce, plain, nil), nil
}

// proof shows a push service that the Hub has the key that the browser was told (RFC 8292). The
// signature has no random part, so the same input gives the same proof.
func proof(key *ecdsa.PrivateKey, host string, until time.Time) (string, error) {
	public, err := key.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	claims := fmt.Sprintf(`{"aud":"https://%s","exp":%d,"sub":"%s"}`, host, until.Unix(), contact)
	text := encode([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + encode([]byte(claims))
	sum := sha256.Sum256([]byte(text))
	der, err := key.Sign(nil, sum[:], crypto.SHA256)
	if err != nil {
		return "", err
	}
	var parts struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(der, &parts); err != nil {
		return "", err
	}
	signature := make([]byte, 64)
	parts.R.FillBytes(signature[:32])
	parts.S.FillBytes(signature[32:])
	return "vapid t=" + text + "." + encode(signature) + ", k=" + encode(public), nil
}

func encode(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

// parseKey reads the key that the store has.
func parseKey(raw []byte) (*ecdsa.PrivateKey, error) {
	return ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
}

// reason finds why a service refuses a message, when it says that in one word, as Apple does. The
// rest of its answer can have the address of the browser in it.
var reason = regexp.MustCompile(`"reason"\s*:\s*"([A-Za-z]{1,40})"`)

// send gives one message to the push service, and asks it to keep it for a day when the browser is
// away. proof is what proof has made for this service.
func send(ctx context.Context, client *http.Client, proof string, s store.PushSubscription, text []byte) error {
	if err := check(s); err != nil {
		return err
	}
	once, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	body, err := encrypt(s, text, once, salt, plainSize)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("the address of the browser cannot be used")
	}
	req.Header.Set("Authorization", proof)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", "high")
	req.Header.Set("User-Agent", "constellation-hub")
	resp, err := client.Do(req)
	if err != nil {
		// The error itself can have the address in it, also from a wrong redirect. Whoever knows
		// the address can write to the browser.
		why := "the request failed"
		var dns *net.DNSError
		var timeout net.Error
		var certificate *tls.CertificateVerificationError
		switch {
		case errors.As(err, &timeout) && timeout.Timeout():
			why = "no answer in time"
		case errors.As(err, &dns):
			why = "its name is not found"
		case errors.As(err, &certificate):
			why = "its certificate is not valid"
		}
		return fmt.Errorf("the push service at %s: %s", req.URL.Host, why)
	}
	defer resp.Body.Close() //nolint:errcheck // it was only read
	said, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	switch {
	case resp.StatusCode/100 == 2:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrGone
	}
	why := ""
	if found := reason.FindSubmatch(said); found != nil {
		why = ": " + string(found[1])
	}
	return fmt.Errorf("the push service at %s answers %d%s", req.URL.Host, resp.StatusCode, why)
}
