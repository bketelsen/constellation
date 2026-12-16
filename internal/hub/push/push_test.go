package push

import (
	"bytes"
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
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
	path   string
	clock  *clock.Fake
	n      *Notifier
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
	w.path = filepath.Join(t.TempDir(), "hub.db")
	w.db, err = store.Open(ctx, w.path, w.clock)
	w.ok(err)
	t.Cleanup(func() { w.ok(w.db.Close()) })
	_, _, err = w.db.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", "")
	w.ok(err)
	w.start()
	return w
}

// start makes a new Notifier, as a Hub that starts again does.
func (w *world) start() {
	w.Helper()
	var err error
	w.n, err = New(ctx, w.db, w.clock, slog.New(slog.DiscardHandler), w)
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

func (w *world) admit(issue int) store.Delivery {
	w.Helper()
	d, _, err := w.db.Admit(ctx, store.Approval{Key: fmt.Sprint(issue), By: "me", Project: "web", Repo: "acme/web", Issue: issue, Title: fmt.Sprintf("Number <%d>", issue)}, w.clock.Now().Add(time.Hour))
	w.ok(err)
	return d
}

func (w *world) to(d *store.Delivery, state events.DeliveryStateState, reason string) {
	w.Helper()
	d.State, d.Reason, d.Pull, d.Head = state, cmp.Or(reason, "ready"), 9, strings.Repeat("a", 40)
	d.WaitsFor, d.Until, d.Resume = events.DeliveryStateWaitsForOwner, time.Time{}, events.DeliveryStateStateCoding
	if state == events.DeliveryStateStateChecking {
		d.WaitsFor, d.Until, d.Resume = events.DeliveryStateWaitsForEvent, w.clock.Now().Add(time.Hour), ""
	}
	saved, err := w.db.SaveDelivery(ctx, store.DeliveryChange{Delivery: *d})
	w.ok(err)
	*d = saved
}

// pass does one pass and returns what came to the browser.
func (w *world) pass(b browser) (all []string, next time.Duration) {
	w.Helper()
	w.got, w.bodies = nil, nil
	at := w.n.pass(ctx)
	if w.status/100 == 2 {
		for _, body := range w.bodies {
			m := b.read(w.T, body)
			all = append(all, fmt.Sprintf("%s | %s | %s | %d", m.Title, m.Body, m.Tag, m.Count))
		}
	}
	if !at.IsZero() {
		next = at.Sub(w.clock.Now())
	}
	return all, next
}

const (
	ready    = events.DeliveryStateStateReady
	stopped  = events.DeliveryStateStateNeedsOwner
	checking = events.DeliveryStateStateChecking
)

func TestTheOwnerIsToldOnce(t *testing.T) {
	w := newWorld(t)
	old := w.admit(1)
	w.to(&old, stopped, "before")
	phone := w.paired("phone")
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	if m := phone.read(t, w.bodies[0]); m.Title != "Notifications are on" || m.Tag != "on" {
		t.Errorf("at the start: %+v", m)
	}
	expect := func(wantNext time.Duration, want ...string) {
		t.Helper()
		if got, next := w.pass(phone); strings.Join(got, "\n") != strings.Join(want, "\n") || next != wantNext {
			t.Errorf("got %q and %s, want %q and %s", got, next, want, wantNext)
		}
	}
	expect(0) // the owner knows the old one

	a := w.admit(2)
	expect(0)
	w.to(&a, ready, "")
	expect(0, "Ready: Number <2> | acme/web#2 | "+a.ID+" | 2")
	a.Labelled = !a.Labelled
	w.to(&a, ready, "") // only its label
	expect(0)

	// What comes within a minute is one, and says what is true at its time.
	b, c, d := w.admit(3), w.admit(4), w.admit(5)
	w.to(&b, stopped, "why\nso")
	w.clock.Advance(20 * time.Second)
	expect(40 * time.Second)
	w.to(&c, ready, "")
	w.to(&d, ready, "")
	w.to(&c, checking, "again")
	w.clock.Advance(40 * time.Second)
	expect(0, "2 deliveries need you | Stopped: Number <3>\nReady: Number <5> | several | 4")

	// A Hub that starts again tells nothing twice.
	w.start()
	expect(0)
	w.to(&c, stopped, "why\nso")
	expect(0, "Stopped: Number <4> | acme/web#4\nwhy so | "+c.ID+" | 5")
	w.clock.Advance(time.Hour)
	w.to(&b, checking, "again")
	w.to(&b, stopped, "once more")
	expect(0, "Stopped: Number <3> | acme/web#3\nonce more | "+b.ID+" | 5")
}

func TestAServiceThatDoesNotAnswer(t *testing.T) {
	w := newWorld(t)
	phone := w.paired("phone")
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	a, b := w.admit(1), w.admit(2)
	w.to(&a, ready, "")
	w.to(&b, ready, "")
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		w.down, w.status = errors.New("no way"), http.StatusCreated
		if i%2 == 1 {
			w.down, w.status = nil, http.StatusInternalServerError
		}
		if _, next := w.pass(phone); next != want*time.Minute {
			t.Errorf("try %d: the next one in %s", i, next)
		}
		w.clock.Advance(want * time.Minute)
	}
	w.down, w.status = nil, http.StatusCreated
	w.to(&a, checking, "again") // it does not wait any more
	if got, _ := w.pass(phone); len(got) != 1 || !strings.HasPrefix(got[0], "Ready: Number <2>") {
		t.Errorf("at last: %q", got)
	}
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
	if err := w.n.Subscribe(ctx, laptop.PushSubscription); !errors.Is(err, store.ErrNoToken) {
		t.Errorf("a browser without a session: %v", err)
	}
	a := w.admit(1)
	w.to(&a, ready, "")
	w.status = http.StatusGone
	if _, next := w.pass(phone); next != 0 || len(w.got) != 1 || w.got[0].URL.String() != phone.Endpoint {
		t.Errorf("%d requests, the next one in %s", len(w.got), next)
	}
	if on, err := w.db.PushEndpoints(ctx, phone.BrowserID); len(on) != 0 || err != nil {
		t.Errorf("%q is still stored, %v", on, err)
	}

	// The same browser by another name gets each one once.
	w.status = http.StatusCreated
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	again := w.paired("new phone")
	phone.BrowserID = again.BrowserID
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	w.to(&a, checking, "again")
	w.to(&a, ready, "")
	if got, _ := w.pass(phone); len(got) != 1 {
		t.Errorf("got %q", got)
	}
}

// What happens while a push service takes its time.
func TestWhileAServiceAnswers(t *testing.T) {
	w := newWorld(t)
	a, b := w.paired("a"), w.paired("b")
	w.ok(w.n.Subscribe(ctx, a.PushSubscription))
	w.ok(w.n.Subscribe(ctx, b.PushSubscription))
	d := w.admit(1)
	w.to(&d, ready, "")
	var asked []string
	during := func() {}
	w.n.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.Path)
		during()
		return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody, Request: r}, nil
	})
	// The delivery goes on, so the second browser gets nothing.
	during = func() { w.to(&d, checking, "again") }
	w.n.pass(ctx)
	if got := strings.Join(asked, " "); got != "/a" {
		t.Errorf("asked %q", got)
	}
	// The first one turns them on once more, and that loses nothing.
	w.clock.Advance(time.Hour)
	w.to(&d, ready, "")
	during = func() {}
	w.ok(w.n.Subscribe(ctx, a.PushSubscription))
	asked = nil
	w.n.pass(ctx)
	if got := strings.Join(asked, " "); got != "/a /b" {
		t.Errorf("asked %q", got)
	}

	// The Hub cannot store that it has sent one. It sends it once all the same.
	w.clock.Advance(time.Hour)
	w.to(&d, checking, "again")
	w.to(&d, ready, "")
	raw, err := sql.Open("sqlite", w.path)
	w.ok(err)
	defer raw.Close() //nolint:errcheck // the test ends
	run := func(query string) {
		_, err := raw.ExecContext(ctx, query)
		w.ok(err)
	}
	run("CREATE TRIGGER no BEFORE UPDATE ON push_subscriptions BEGIN SELECT RAISE(ABORT, 'no'); END")
	asked = nil
	for range 3 {
		if next := w.n.pass(ctx); next.IsZero() {
			t.Error("it is not tried again")
		}
		w.clock.Advance(time.Hour)
	}
	run("DROP TRIGGER no")
	if next := w.n.pass(ctx); !next.IsZero() || strings.Join(asked, " ") != "/a /b" {
		t.Errorf("asked %q, and the next is at %s", asked, next)
	}
	w.start()
	w.n.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("the place was not stored")
		return nil, errors.New("no")
	})
	w.n.pass(ctx)
}

// A read that fails does not make the Hub forget what it has sent.
func TestAReadThatFails(t *testing.T) {
	w := newWorld(t)
	for _, name := range []string{"a", "b", "c"} {
		w.ok(w.n.Subscribe(ctx, w.paired(name).PushSubscription))
	}
	raw, err := sql.Open("sqlite", w.path)
	w.ok(err)
	defer raw.Close() //nolint:errcheck // the test ends
	run := func(query string) {
		_, err := raw.ExecContext(ctx, query)
		w.ok(err)
	}
	run("CREATE TRIGGER no BEFORE UPDATE ON push_subscriptions WHEN old.endpoint LIKE '%/c' BEGIN SELECT RAISE(ABORT, 'no'); END")
	var asked []string
	first := true
	w.n.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.Path)
		status := http.StatusCreated
		if r.URL.Path == "/a" && first {
			first, status = false, http.StatusInternalServerError
		} else if r.URL.Path == "/a" {
			run("ALTER TABLE push_subscriptions RENAME TO away")
		}
		return &http.Response{StatusCode: status, Body: http.NoBody, Request: r}, nil
	})
	d := w.admit(1)
	w.to(&d, ready, "")
	w.n.pass(ctx) // a is refused, and that c has got it cannot be stored
	w.clock.Advance(time.Hour)
	w.n.pass(ctx) // after a, nothing can be read
	run("ALTER TABLE away RENAME TO push_subscriptions")
	run("DROP TRIGGER no")
	w.clock.Advance(time.Hour)
	w.n.pass(ctx)
	if got := strings.Join(asked, " "); got != "/a /b /c /a" {
		t.Errorf("asked %q", got)
	}
}

// What a push service sees: the proof of the Hub's key, and nothing of the text.
func TestWhatTheServiceSees(t *testing.T) {
	w := newWorld(t)
	phone := w.paired("phone")
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	a := w.admit(1)
	w.to(&a, ready, "")
	first := len(w.bodies[0])
	w.n.pass(ctx)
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
	one.Status.State, one.Status.Reason = stopped, new(strings.Repeat(`"\`, 1000))
	for _, count := range []int{1, 4, 9} {
		var all []store.ForOwner
		for range count {
			all = append(all, one)
		}
		w.ok(w.n.send(ctx, phone.PushSubscription, message(all, count)))
	}
}

func TestRun(t *testing.T) {
	w := newWorld(t)
	phone := w.paired("phone")
	w.ok(w.n.Subscribe(ctx, phone.PushSubscription))
	told := make(chan struct{}, 10)
	w.n.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		told <- struct{}{}
		return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody, Request: r}, nil
	})
	run, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() { defer close(ended); w.n.Run(run) }()
	a, b := w.admit(1), w.admit(2)
	wait := func() {
		t.Helper()
		select {
		case <-told:
		case <-time.After(10 * time.Second):
			t.Fatal("nothing is sent")
		}
	}
	w.to(&a, ready, "")
	wait()
	// The minute begins when the first one is stored.
	for end := time.Now().Add(10 * time.Second); ; {
		all, err := w.db.Notices(ctx)
		w.ok(err)
		if len(all.Waiting) == 1 && all.Subscriptions[0].Pos >= all.Waiting[0].Since {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the place is not stored")
		}
	}
	w.to(&b, ready, "")
	w.clock.Advance(gather)
	wait()
	stop()
	<-ended
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
