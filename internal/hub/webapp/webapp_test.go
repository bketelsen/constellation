package webapp

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestServe(t *testing.T) {
	files := fstest.MapFS{"index.html": {Data: []byte(`<!DOCTYPE html><meta name="version" content="VERSION"><meta name="hubd-version" content="HUBD">`)}, "app.js": {Data: []byte("1")}, "app.css": {Data: []byte("a{}")}, "icon.svg": {Data: []byte("<svg/>")},
		"icon.png": {Data: []byte("png")}, "sw.js": {Data: []byte("3")}, "manifest.webmanifest": {Data: []byte("{}")}}
	app := read(files, "1.2.3")
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", app)
	mux.Handle("GET /app/{file}", app)
	ask := func(path, tag string) *http.Response {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Result()
	}
	for path, kind := range map[string]string{"/": "text/html", "/app/app.js": "text/javascript", "/app/app.css": "text/css", "/app/icon.svg": "image/svg+xml",
		"/app/icon.png": "image/png", "/app/sw.js": "text/javascript", "/app/manifest.webmanifest": "application/manifest+json"} {
		resp := ask(path, "")
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), kind) || resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d, %v", path, resp.StatusCode, resp.Header)
		}
		if got, want := resp.Header.Get("Service-Worker-Allowed"), map[bool]string{true: "/"}[path == "/app/sw.js"]; got != want {
			t.Errorf("%s: a service worker for %q", path, got)
		}
		if again := ask(path, resp.Header.Get("ETag")); again.StatusCode != http.StatusNotModified {
			t.Errorf("%s again: %d", path, again.StatusCode)
		}
	}
	if got := ask("/app/other.js", "").StatusCode; got != http.StatusNotFound {
		t.Errorf("another file: %d", got)
	}

	// The page has the version, and is another file for a browser when any of the files is.
	page := ask("/", "")
	if body, err := io.ReadAll(page.Body); err != nil || !strings.Contains(string(body), `content="`+app.Version()+`"`) {
		t.Errorf("the page: %s, %v", body, err)
	}
	if body, _ := io.ReadAll(ask("/", "").Body); !strings.Contains(string(body), `<meta name="hubd-version" content="1.2.3">`) {
		t.Errorf("the page has no version of hubd: %s", body)
	}
	if read(files, "1.2.4").files["index.html"].tag == page.Header.Get("ETag") {
		t.Error("the page of another hubd has the same tag")
	}
	if read(files, "1.2.4").Version() == app.Version() {
		t.Error("an open page would not reload for another hubd, and would show its old version")
	}
	if got := string(read(files, `"><x`).files["index.html"].body); strings.Contains(got, "<x") {
		t.Errorf("the version is not escaped: %s", got)
	}
	newer := files["app.js"]
	files["app.js"] = &fstest.MapFile{Data: []byte("2")}
	if read(files, "1.2.3").files["index.html"].tag == page.Header.Get("ETag") {
		t.Error("the page of another version has the same tag")
	}
	files["app.js"] = newer

	// The version is that of all files, and a program without one of them has no app.
	files["app.css"] = &fstest.MapFile{Data: []byte("b{}")}
	if newer := read(files, "1.2.3"); newer.Version() == app.Version() || newer.Version() == "" {
		t.Errorf("the version %q after %q", newer.Version(), app.Version())
	}
	delete(files, "app.js")
	if app = read(files, "1.2.3"); app.Version() != "" {
		t.Errorf("a version without all files: %q", app.Version())
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "make web") {
		t.Errorf("without the app: %d, %s", w.Code, w.Body)
	}
}

// The large files are compressed for a browser that says that it can read that, and for no other.
func TestCompressed(t *testing.T) {
	long := strings.Repeat("let a=1;", 1000)
	files := fstest.MapFS{"index.html": {Data: []byte("<!DOCTYPE html>")}, "app.js": {Data: []byte(long)}, "app.css": {Data: []byte("a{}")}, "icon.svg": {Data: []byte("<svg/>")},
		"icon.png": {Data: []byte("png")}, "sw.js": {Data: []byte("3")}, "manifest.webmanifest": {Data: []byte("{}")}}
	mux := http.NewServeMux()
	mux.Handle("GET /app/{file}", read(files, "1.2.3"))
	ask := func(path, accepts, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Accept-Encoding", accepts)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	small, whole := ask("/app/app.js", "gzip, deflate, br", ""), ask("/app/app.js", "br", "")
	if small.Header().Get("Content-Encoding") != "gzip" || small.Body.Len() >= len(long)/10 || small.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("%d bytes, %v", small.Body.Len(), small.Header())
	}
	tag := small.Header().Get("ETag")
	from, err := gzip.NewReader(small.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(from); err != nil || string(got) != long {
		t.Errorf("%d bytes, %v", len(got), err)
	}
	if whole.Header().Get("Content-Encoding") != "" || whole.Body.String() != long || whole.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("%d bytes, %v", whole.Body.Len(), whole.Header())
	}
	if tag == whole.Header().Get("ETag") || ask("/app/app.js", "gzip", tag).Code != http.StatusNotModified {
		t.Errorf("the tags %s and %s", tag, whole.Header().Get("ETag"))
	}
	if icon := ask("/app/icon.png", "gzip", ""); icon.Header().Get("Content-Encoding") != "" || icon.Body.String() != "png" {
		t.Errorf("the icon: %v", icon.Header())
	}
}
