package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// pages answers requests by their URL.
type pages map[string][]byte

func (p pages) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Authorization") != "" {
		return nil, errors.New("GitHub must not get a token")
	}
	body, ok := p[r.URL.String()]
	status := http.StatusOK
	if !ok {
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

const (
	download = "https://github.com/bketelsen/constellation/releases/download/v1.1.0/"
	top      = "constellation_v1.1.0_linux_arm64"
)

func archive(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var out bytes.Buffer
	packed := gzip.NewWriter(&out)
	files := tar.NewWriter(packed)
	for _, h := range entries {
		content := "content of " + h.Name
		if strings.HasSuffix(h.Name, "VERSION") {
			content = h.Gname + "\n" // only to hand it over
		}
		h.Gname, h.Mode = "", 0o755
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(content))
		}
		if err := files.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := io.WriteString(files, content); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := errors.Join(files.Close(), packed.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestFetch(t *testing.T) {
	folder := tar.Header{Name: top + "/", Typeflag: tar.TypeDir}
	program := tar.Header{Name: top + "/deploy/hub/hubd", Typeflag: tar.TypeReg}
	inside := tar.Header{Name: top + "/deploy/hub/", Typeflag: tar.TypeDir}
	version := tar.Header{Name: top + "/VERSION", Typeflag: tar.TypeReg, Gname: newVersion}
	good := archive(t, folder, inside, program, version)
	sums := func(raw []byte) []byte {
		return fmt.Appendf(nil, "%x  other.tar.gz\n%x  %s.tar.gz\n", sha256.Sum256(nil), sha256.Sum256(raw), top)
	}
	for name, tc := range map[string]struct {
		archive, sums []byte
		noBundle      bool
		attested      error
		err           string
	}{
		"good":              {archive: good, sums: sums(good)},
		"another archive":   {archive: good, sums: sums([]byte("x")), err: "the sum in SHA256SUMS"},
		"no sum":            {archive: good, sums: []byte("\n"), err: "the sum in SHA256SUMS"},
		"no attestation":    {archive: good, sums: sums(good), noBundle: true, err: "attestation.json answers Not Found"},
		"not attested":      {archive: good, sums: sums(good), attested: errors.New("another workflow"), err: "another workflow"},
		"another version":   {err: `has version "v1.0.0"`, archive: archive(t, tar.Header{Name: top + "/VERSION", Typeflag: tar.TypeReg, Gname: oldVersion})},
		"outside of all":    {err: "outside its folder", archive: archive(t, tar.Header{Name: "../hubd", Typeflag: tar.TypeReg})},
		"out of its folder": {err: "escapes", archive: archive(t, tar.Header{Name: top + "/../../hubd", Typeflag: tar.TypeReg})},
		"a link":            {err: "neither a file nor a folder", archive: archive(t, tar.Header{Name: top + "/hubd", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.sums == nil {
				tc.sums = sums(tc.archive)
			}
			answers := pages{download + "SHA256SUMS": tc.sums, download + top + ".tar.gz": tc.archive}
			if !tc.noBundle {
				answers[download+"constellation_v1.1.0.attestation.json"] = []byte("the attestation")
			}
			dir := filepath.Join(t.TempDir(), "new")
			asked := false
			g := GitHub{HTTP: &http.Client{Transport: answers}, Arch: "arm64", Attested: func(_ context.Context, file, bundle, version string) error {
				asked = true
				raw, err := os.ReadFile(file)
				proof, bundleErr := os.ReadFile(bundle)
				if !bytes.Equal(raw, tc.archive) || string(proof) != "the attestation" || version != newVersion {
					t.Errorf("asked about other files: %v", errors.Join(err, bundleErr))
				}
				if _, err := os.Stat(filepath.Join(dir, "VERSION")); err == nil {
					t.Error("unpacked before the check")
				}
				return tc.attested
			}}
			err := g.Fetch(context.Background(), Release{Version: newVersion}, dir)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("the error is %v, want %q", err, tc.err)
				}
				if _, err := os.Stat(filepath.Join(dir, "deploy")); err == nil {
					t.Error("something was unpacked")
				}
				return
			}
			if err != nil || !asked {
				t.Fatalf("not checked, or an error: %v", err)
			}
			if raw, err := os.ReadFile(filepath.Join(dir, "deploy/hub/hubd")); string(raw) != "content of "+program.Name {
				t.Errorf("the program is %q, %v", raw, err)
			}
		})
	}
}

func TestLatest(t *testing.T) {
	const address = "https://api.github.com/repos/bketelsen/constellation/releases/latest"
	for answer, want := range map[string]string{
		`{"tag_name":"v1.10.0","published_at":"2026-12-16T04:00:00Z","new":1}`: "v1.10.0",
		`{"tag_name":"v1.1.0-rc.1","published_at":"2026-12-16T04:00:00Z"}`:     "",
		`{"tag_name":"v1.1.0"}`: "",
		`{}`:                    "",
	} {
		r, err := GitHub{HTTP: &http.Client{Transport: pages{address: []byte(answer)}}}.Latest(context.Background())
		if r.Version != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q, %v", answer, r.Version, err)
		}
	}
}

func TestNewer(t *testing.T) {
	order := []string{"v0.9.9", "v1.0.0", "v1.0.2", "v1.0.10", "v1.1.0", "v10.0.0"}
	for i, a := range order {
		for j, b := range order {
			if newer(a, b) != (i > j) {
				t.Errorf("newer(%s, %s) is %v", a, b, i <= j)
			}
		}
	}
}

// gh says yes with its exit status only, and must ask for exactly this workflow and this tag.
func TestAttestedBy(t *testing.T) {
	t.Setenv("CONSTELLATION_CLIENT_TOKEN", "the token")
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	program := func(status int) {
		script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" >%s/args\n/usr/bin/env >%[1]s/env\necho no such thing\nexit %d\n", dir, status)
		if err := os.WriteFile(gh, []byte(script), 0o700); err != nil { //nolint:gosec // a program of the test
			t.Fatal(err)
		}
	}
	check := func(path string) error {
		return AttestedBy(path, dir)(context.Background(), "FILE", "BUNDLE", "v1.1.0")
	}
	program(0)
	if err := check(gh); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	want := []string{"attestation", "verify", "FILE", "--bundle", "BUNDLE", "--repo", "bketelsen/constellation",
		"--cert-identity", "https://github.com/bketelsen/constellation/.github/workflows/release.yml@refs/tags/v1.1.0",
		"--source-ref", "refs/tags/v1.1.0", "--deny-self-hosted-runners"}
	if got := strings.Fields(string(args)); !slices.Equal(got, want) {
		t.Errorf("gh gets %q", got)
	}
	if env, err := os.ReadFile(filepath.Join(dir, "env")); err != nil || strings.Contains(string(env), "the token") {
		t.Errorf("gh gets the Hub's token: %v", err)
	}
	program(1)
	if err := check(gh); err == nil || !strings.Contains(err.Error(), "no such thing") {
		t.Errorf("a no is %v", err)
	}
	if err := check(filepath.Join(dir, "missing")); err == nil {
		t.Error("without gh the answer is yes")
	}
	if _, err := os.Stat("../../" + workflow); err != nil {
		t.Errorf("the workflow has another name: %v", err)
	}
}

// The real Hub answers what the updater asks.
func TestHubAPI(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "hub.db"), clock.NewFake(start))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	token, err := auth.NewUpdater(ctx, db, "updater")
	if err != nil {
		t.Fatal(err)
	}
	h, err := hub.New(ctx, hub.Config{Store: db, Clock: clock.NewFake(start), Logger: slog.New(slog.DiscardHandler), Match: hub.MatchProject})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h.Handler())
	defer server.Close()
	api, err := NewHubAPI(server.URL, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := auth.NewClient(ctx, db, "another updater")
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewHubAPI(server.URL, second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if one, two := api.Name("runner"), other.Name("runner"); one == two || len(one) != len("runner")+7 || strings.Contains(one, token) {
		t.Errorf("the names are %q and %q", one, two)
	}
	if err := api.StartDrain(ctx, "updater here: update to v1.1.0", MaxWait+installTime); err != nil {
		t.Fatal(err)
	}
	if d, err := api.Drain(ctx); err != nil || !d.On || d.Reason != "updater here: update to v1.1.0" || *d.Running != 0 {
		t.Errorf("the drain is %+v, %v", d, err)
	}
	if err := api.EndDrain(ctx); err != nil {
		t.Fatal(err)
	}
	if d, err := api.Drain(ctx); err != nil || d.On {
		t.Errorf("the drain is %+v, %v", d, err)
	}
	if all, err := api.Runners(ctx); err != nil || len(all) != 0 {
		t.Errorf("the runners are %+v, %v", all, err)
	}
	// A client's token, from before there was one for the updater, does the same.
	if _, err := other.Drain(ctx); err != nil {
		t.Error(err)
	}
	if err := db.Revoke(ctx, auth.Updater, "updater"); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Drain(ctx); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("with a revoked token: %v", err)
	}
	_, runner, err := auth.NewRunner(ctx, db, "box", store.Trust{Isolation: "sandbox"})
	if err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{runner, ""} {
		if _, err := NewHubAPI(server.URL, wrong, nil); err == nil || !strings.Contains(err.Error(), "hubd token updater") {
			t.Errorf("a token that is none for the updater: %v", err)
		}
	}
}

// A newer Hub may say more, and one that says less has not answered the question.
func TestHubAPIOfAnotherVersion(t *testing.T) {
	answer := `{"on":false,"running":0,"new":{}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) }))
	defer server.Close()
	api, err := NewHubAPI(server.URL, "cst_client_01JF8Z5Y0Q4M3V7K2N6P9R1T3W_secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := api.Drain(ctx); err != nil {
		t.Error(err)
	}
	answer = `{}`
	if _, err := api.Drain(ctx); err == nil {
		t.Error("an answer without the number of tasks is taken for one")
	}
}

// The Hub's user owns the folder of the database, and must not make root read another file.
func TestCopyFollowsNoLink(t *testing.T) {
	dir := t.TempDir()
	d := &Disk{Root: dir}
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "secret"), []byte("x"), 0o600), os.Symlink("secret", filepath.Join(dir, "hub.db")),
		os.Mkdir(filepath.Join(dir, "folder"), 0o700)); err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{"hub.db", "folder"} {
		if err := d.copy(from, "copy", 0); err == nil {
			t.Errorf("%s is copied", from)
		}
	}
	// One that is written over is replaced, so what it leads to stays.
	if err := d.write("hub.db", []byte("new")); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "secret")); string(raw) != "x" {
		t.Errorf("the file behind the link is %q, %v", raw, err)
	}
}
