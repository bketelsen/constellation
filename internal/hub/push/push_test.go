package push

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/notify"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

var ctx = context.Background()

func decode(t *testing.T, text string) []byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The example of RFC 8291, section 5 and appendix A.
func TestEncryptAsTheStandardSays(t *testing.T) {
	ours, err := ecdh.P256().NewPrivateKey(decode(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	text := []byte("When I grow up, I want to be a watermelon")
	got, err := encrypt(store.PushSubscription{
		PublicKey: decode(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"),
		Auth:      decode(t, "BTBZMqHH6r4Tts7J_aSIgg"),
	}, text, ours, decode(t, "DGv6ra1nlYgDCS1FRnbzlw"), len(text)+1)
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if err != nil || encode(got) != want {
		t.Errorf("%v\ngot  %s\nwant %s", err, encode(got), want)
	}
}

func TestOnlyKnownServices(t *testing.T) {
	b := newBrowser(t, "x")
	for endpoint, want := range map[string]error{
		"https://web.push.apple.com/a":           nil,
		"https://fcm.googleapis.com/fcm/send/a":  nil,
		"https://db5p.notify.windows.com/w/?t=a": nil,
		"http://web.push.apple.com/a":            ErrService,
		"https://web.push.apple.com:8443/a":      ErrService,
		"https://web.push.apple.com@10.0.0.1/a":  ErrService,
		"https://me@web.push.apple.com/a":        ErrService,
		"https://10.0.0.1/a":                     ErrService,
		"https://localhost/a":                    ErrService,
		"https://notify.windows.com.evil.test/a": ErrService,
		"https://evilfcm.googleapis.com/a":       ErrService,
		"https://evilnotify.windows.com/a":       ErrService,
		"":                                       ErrService,
	} {
		s := b.PushSubscription
		s.Endpoint = endpoint
		if err := check(s); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", endpoint, err, want)
		}
	}
	for _, edit := range []func(*store.PushSubscription){
		func(s *store.PushSubscription) { s.Auth = s.Auth[1:] },
		func(s *store.PushSubscription) { s.PublicKey = s.PublicKey[1:] },
		func(s *store.PushSubscription) { s.PublicKey = make([]byte, 65) },
	} {
		s := b.PushSubscription
		edit(&s)
		if err := check(s); !errors.Is(err, ErrKeys) {
			t.Errorf("wrong keys: %v", err)
		}
	}
}

// browser has the private part of a subscription, and reads messages as a browser does.
type browser struct {
	store.PushSubscription
	key *ecdh.PrivateKey
}

func newBrowser(t *testing.T, name string) browser {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return browser{store.PushSubscription{Name: name, Endpoint: "https://web.push.apple.com/" + name, PublicKey: key.PublicKey().Bytes(), Auth: []byte("sixteen bytes ok")}, key}
}

func (b browser) read(t *testing.T, body []byte) (m api.PushMessage) {
	t.Helper()
	salt, theirs, sealed := body[:16], body[21:86], body[86:]
	public, err := ecdh.P256().NewPublicKey(theirs)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := b.key.ECDH(public)
	if err != nil {
		t.Fatal(err)
	}
	derive := func(secret, salt []byte, info string, size int) []byte {
		out, err := hkdf.Key(sha256.New, secret, salt, info, size)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	secret := derive(shared, b.Auth, "WebPush: info\x00"+string(b.PublicKey)+string(theirs), 32)
	block, _ := aes.NewCipher(derive(secret, salt, "Content-Encoding: aes128gcm\x00", 16))
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, derive(secret, salt, "Content-Encoding: nonce\x00", 12), sealed, nil)
	if err != nil {
		t.Fatal(err)
	}
	plain = bytes.TrimRight(plain, "\x00")
	if plain[len(plain)-1] != 2 {
		t.Fatal("the text does not end with 2")
	}
	if err := wire.API.Decode(plain[:len(plain)-1], &m); err != nil {
		t.Fatalf("%s: %v", plain, err)
	}
	return m
}

// world has a store, a push service that answers what the test says, and one browser.
type world struct {
	*testing.T
	db     *store.Store
	clock  *clock.Fake
	n      *Channel
	status int
	down   error
	got    []*http.Request
	bodies [][]byte
}

func (w *world) RoundTrip(r *http.Request) (*http.Response, error) {
	if w.down != nil {
		return nil, w.down
	}
	body, err := io.ReadAll(r.Body)
	w.ok(err)
	w.got, w.bodies = append(w.got, r), append(w.bodies, body)
	return &http.Response{StatusCode: w.status, Body: io.NopCloser(strings.NewReader(`{"reason":"BadJwtToken","for":"` + r.URL.String() + `"}`)), Header: http.Header{"Location": {"%zz" + r.URL.String()}}, Request: r}, nil
}

func (w *world) ok(err error) {
	w.Helper()
	if err != nil {
		w.Fatal(err)
	}
}

func newWorld(t *testing.T) *world {
	w := &world{T: t, clock: clock.NewFake(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)), status: http.StatusCreated}
	var err error
	w.db, err = store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"), w.clock)
	w.ok(err)
	t.Cleanup(func() { w.ok(w.db.Close()) })
	w.start()
	return w
}

// start makes a new Channel, as a Hub that starts again does.
func (w *world) start() {
	w.Helper()
	var err error
	w.n, err = New(ctx, w.db, w.clock, w)
	w.ok(err)
}

func (w *world) paired(name string) browser {
	w.Helper()
	code, err := auth.NewPairing(ctx, w.db, name, w.clock.Now())
	w.ok(err)
	_, session, err := auth.Pair(ctx, w.db, code)
	w.ok(err)
	b := newBrowser(w.T, name)
	b.BrowserID = strings.Split(session, "_")[2]
	return b
}

func TestWhoGetsNoMore(t *testing.T) {
	w := newWorld(t)
	phone, laptop := w.paired("phone"), w.paired("laptop")
	for _, status := range []int{http.StatusForbidden, http.StatusGone, http.StatusFound} {
		w.status = status
		if err := w.n.Subscribe(ctx, phone.PushSubscription); err == nil {
			t.Errorf("%d is a success", status)
		} else if strings.Contains(err.Error(), phone.Name) || status == http.StatusForbidden && !strings.HasSuffix(err.Error(), "403: BadJwtToken") {
			t.Errorf("the error: %v", err)
		}
	}
	w.down = errors.New("no way")
	if err := w.n.Subscribe(ctx, phone.PushSubscription); err == nil || strings.Contains(err.Error(), phone.Name) {
		t.Errorf("without an answer: %v", err)
	}
	if on, err := w.db.PushEndpoints(ctx, phone.BrowserID); len(on) != 0 || err != nil {
		t.Errorf("%q is stored, %v", on, err)
	}
	w.down, w.status = nil, http.StatusCreated
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	w.ok(w.n.Subscribe(ctx, laptop.PushSubscription))

	w.ok(w.db.Revoke(ctx, auth.Browser, "laptop"))
	if err := w.n.Subscribe(ctx, laptop.PushSubscription); !errors.Is(err, store.ErrNoToken) || !errors.Is(err, ErrNotStored) {
		t.Errorf("a browser without a session: %v", err)
	}
	if all, err := w.n.Targets(ctx); err != nil || len(all) != 1 || all[0] != (notify.Target{ID: target(phone.PushSubscription), Name: "phone"}) {
		t.Errorf("targets %+v, %v", all, err)
	}
	asked := len(w.got)
	if err := w.n.Send(ctx, target(laptop.PushSubscription), notify.Message{Title: "x"}); !errors.Is(err, notify.ErrGone) || len(w.got) != asked {
		t.Errorf("the session has ended: %v", err)
	}
	w.ok(w.n.Send(ctx, target(phone.PushSubscription), notify.Message{Title: "a", Body: "b", Page: "#delivery/c", Tag: "d", Count: 5}))
	if m := phone.read(t, w.bodies[asked]); m != (api.PushMessage{Title: "a", Body: "b", To: "#delivery/c", Tag: "d", Count: 5}) || w.got[asked].URL.String() != phone.Endpoint {
		t.Errorf("%+v to %s", m, w.got[asked].URL)
	}
	w.status = http.StatusGone
	if err := w.n.Send(ctx, target(phone.PushSubscription), notify.Message{Title: "x"}); !errors.Is(err, notify.ErrGone) {
		t.Errorf("the browser has ended it: %v", err)
	}

	// What it knows stays, and never gets less, also when the same browser gets another name.
	w.status = http.StatusCreated
	w.ok(w.n.Told(ctx, target(phone.PushSubscription), 7))
	w.ok(w.n.Told(ctx, target(phone.PushSubscription), 5))
	before := target(phone.PushSubscription)
	phone.BrowserID = w.paired("new phone").BrowserID
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	// An answer that was on its way for the old pairing changes nothing at the new one.
	w.ok(w.n.Told(ctx, before, 9))
	w.ok(w.n.Forget(ctx, before))
	if err := w.n.Send(ctx, before, notify.Message{Title: "x"}); !errors.Is(err, notify.ErrGone) {
		t.Errorf("a message for the old pairing: %v", err)
	}
	if all, err := w.n.Targets(ctx); err != nil || len(all) != 1 || all[0] != (notify.Target{ID: target(phone.PushSubscription), Name: "new phone", Pos: 7}) {
		t.Errorf("targets %+v, %v", all, err)
	}
	w.ok(w.n.Forget(ctx, target(phone.PushSubscription)))
	w.ok(w.n.Forget(ctx, target(phone.PushSubscription)))
	if all, err := w.n.Targets(ctx); err != nil || len(all) != 0 {
		t.Errorf("targets %+v, %v", all, err)
	}
}

// What a push service sees: the proof of the Hub's key, and nothing of the text.
func TestWhatTheServiceSees(t *testing.T) {
	w := newWorld(t)
	phone := w.paired("phone")
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	first := len(w.bodies[0])
	w.ok(w.n.Send(ctx, target(phone.PushSubscription), notify.Message{Title: "Ready: Number 1"}))
	r := w.got[1]
	if len(w.bodies[1]) != first || first > 4096 || bytes.Contains(w.bodies[1], []byte("Number")) {
		t.Errorf("messages of %d and %d bytes", first, len(w.bodies[1]))
	}
	if r.Header.Get("TTL") != "86400" || r.Header.Get("Content-Encoding") != "aes128gcm" {
		t.Errorf("%v", r.Header)
	}
	token, key, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "vapid t="), ", k=")
	if key != w.n.Key() {
		t.Errorf("the key is %s", key)
	}
	parts := strings.Split(token, ".")
	public, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), decode(t, key))
	w.ok(err)
	sum, signature := sha256.Sum256([]byte(parts[0]+"."+parts[1])), decode(t, parts[2])
	if !ecdsa.Verify(public, sum[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Error("the signature is wrong")
	}
	var claims struct {
		Aud, Sub string
		Exp      int64
	}
	w.ok(json.Unmarshal(decode(t, parts[1]), &claims))
	if claims.Aud != "https://web.push.apple.com" || claims.Sub != contact || claims.Exp != w.clock.Now().Add(13*time.Hour).Unix() {
		t.Errorf("%+v", claims)
	}
	// Apple wants the same proof for at least an hour, and it must not be too old either.
	use := func() string {
		w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
		return w.got[len(w.got)-1].Header.Get("Authorization")
	}
	proof := r.Header.Get("Authorization")
	w.clock.Advance(10 * time.Hour)
	w.start()
	if use() != proof {
		t.Error("another proof after 10 hours and a restart")
	}
	w.clock.Advance(2 * time.Hour)
	if use() == proof {
		t.Error("the proof is too old")
	}
	before := w.n.Key()
	w.start()
	if w.n.Key() != before {
		t.Error("the Hub has another key after a start")
	}
}

// The longest texts still fit.
func TestLongTexts(t *testing.T) {
	w := newWorld(t)
	phone := w.paired("phone")
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	one := store.ForOwner{}
	one.ID, one.Repo, one.Title = "01M9Z5WDFDYFVJEA317RDF5AG3", strings.Repeat("r", 140), strings.Repeat(`"\<`, 100)
	one.Status.State, one.Status.Reason = events.DeliveryStateStateNeedsOwner, new(strings.Repeat(`"\`, 1000))
	for _, count := range []int{1, 4, 9} {
		var all []store.ForOwner
		for range count {
			all = append(all, one)
		}
		w.ok(w.n.Send(ctx, target(phone.PushSubscription), notify.Text(all, count)))
	}
}
