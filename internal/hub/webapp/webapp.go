// Package webapp has the files of the web app, which make web builds from web/ into dist. A
// program that was built without them has none.
package webapp

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// The types of the files that the app has. Others are not served.
var types = map[string]string{
	"index.html": "text/html; charset=utf-8",
	"app.js":     "text/javascript; charset=utf-8",
	"app.css":    "text/css; charset=utf-8",
	"icon.svg":   "image/svg+xml",
	"icon.png":   "image/png",
	"sw.js":      "text/javascript; charset=utf-8",

	"manifest.webmanifest": "application/manifest+json",
}

// policy lets the page run its own files only and load nothing from elsewhere, whatever a text
// of an issue or an agent brings into it.
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

type file struct {
	body []byte
	tag  string
}

// App is the web app. The zero value has no files.
type App struct {
	files map[string]file
	// packed has the large files a second time, compressed, for a phone with a slow connection.
	packed  map[string]file
	version string
}

// New reads the files that the program has. The page says that hubd, the program that serves it, has the version hubd.
func New(hubd string) App {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the directory is in the program
	}
	return read(sub, hubd)
}

func read(from fs.FS, hubd string) App {
	app := App{files: map[string]file{}, packed: map[string]file{}}
	all := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(types)) {
		body, err := fs.ReadFile(from, name)
		if err != nil {
			return App{}
		}
		sum := sha256.Sum256(body)
		all.Write(sum[:])
		app.files[name] = file{body, `"` + hex.EncodeToString(sum[:8]) + `"`}
	}
	for _, name := range []string{"app.js", "app.css"} {
		var to bytes.Buffer
		w, _ := gzip.NewWriterLevel(&to, gzip.BestCompression) // the level is a valid one
		_, _ = w.Write(app.files[name].body)                   // a buffer takes everything
		_ = w.Close()
		app.packed[name] = file{to.Bytes(), strings.TrimSuffix(app.files[name].tag, `"`) + `-gzip"`}
	}
	// An open page compares this with what the Hub says, so another hubd makes it reload, and its footer is right.
	all.Write([]byte("\x00" + hubd))
	app.version = hex.EncodeToString(all.Sum(nil)[:8])
	// The page says which version it is, so that it notices when the Hub has another one.
	page := bytes.Replace(app.files["index.html"].body, []byte(`content="VERSION"`), []byte(`content="`+app.version+`"`), 1)
	page = bytes.Replace(page, []byte(`content="HUBD"`), []byte(`content="`+html.EscapeString(hubd)+`"`), 1)
	// Another hubd has another version, so another page, even with the same files.
	tag := sha256.Sum256([]byte(app.version))
	app.files["index.html"] = file{page, `"` + hex.EncodeToString(tag[:8]) + `"`}
	return app
}

// Version changes with the files and with the hubd that serves them. It is empty without them.
func (a App) Version() string { return a.version }

// ServeHTTP serves the page at / and its other files below /app/.
func (a App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Content-Security-Policy", policy)
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cross-Origin-Opener-Policy", "same-origin")
	if a.files == nil {
		http.Error(w, "this hubd was built without the web app: run make web before go build; the hub command works", http.StatusNotFound)
		return
	}
	name := "index.html"
	if r.URL.Path != "/" {
		name = r.PathValue("file")
	}
	f, ok := a.files[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if small, ok := a.packed[name]; ok {
		header.Set("Vary", "Accept-Encoding")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			header.Set("Content-Encoding", "gzip")
			f = small
		}
	}
	header.Set("Content-Type", types[name])
	if name == "sw.js" {
		header.Set("Service-Worker-Allowed", "/") // it opens the page, which is above its own directory
	}
	header.Set("Cache-Control", "no-cache") // ask each time, and get nothing when it is the same
	header.Set("ETag", f.tag)
	if r.Header.Get("If-None-Match") == f.tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Length", fmt.Sprint(len(f.body)))
	_, _ = w.Write(f.body) // a browser that is gone needs no answer
}
