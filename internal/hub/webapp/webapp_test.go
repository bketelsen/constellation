package webapp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestServe(t *testing.T) {
	files := fstest.MapFS{"index.html": {Data: []byte("<!DOCTYPE html>")}, "app.js": {Data: []byte("1")}, "app.css": {Data: []byte("a{}")}, "icon.svg": {Data: []byte("<svg/>")}}
	app := read(files)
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
	for path, kind := range map[string]string{"/": "text/html", "/app/app.js": "text/javascript", "/app/app.css": "text/css", "/app/icon.svg": "image/svg+xml"} {
		resp := ask(path, "")
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), kind) || resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d, %v", path, resp.StatusCode, resp.Header)
		}
		if again := ask(path, resp.Header.Get("ETag")); again.StatusCode != http.StatusNotModified {
			t.Errorf("%s again: %d", path, again.StatusCode)
		}
	}
	if got := ask("/app/other.js", "").StatusCode; got != http.StatusNotFound {
		t.Errorf("another file: %d", got)
	}

	// The version is that of all files, and a program without one of them has no app.
	files["app.css"] = &fstest.MapFile{Data: []byte("b{}")}
	if newer := read(files); newer.Version() == app.Version() || newer.Version() == "" {
		t.Errorf("the version %q after %q", newer.Version(), app.Version())
	}
	delete(files, "app.js")
	if app = read(files); app.Version() != "" {
		t.Errorf("a version without all files: %q", app.Version())
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "make web") {
		t.Errorf("without the app: %d, %s", w.Code, w.Body)
	}
}
