package hub

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/http"
	"time"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

//go:embed page
var pageFiles embed.FS

func pageFile(name string) string {
	raw, err := pageFiles.ReadFile("page/" + name)
	if err != nil {
		panic(err) // it is in the program
	}
	return string(raw)
}

var (
	pageStyle, pageScript = pageFile("page.css"), pageFile("page.js")
	// The page runs its own script only and loads nothing from elsewhere, whatever a text of
	// an issue or an agent brings into it.
	pagePolicy = fmt.Sprintf("default-src 'none'; style-src %s; script-src %s; connect-src 'self'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		sourceHash(pageStyle), sourceHash(pageScript))
	pageTemplate = template.Must(template.New("page").Funcs(template.FuncMap{
		"clean": cleantext.Clean,
		"stamp": func(at time.Time) string { return at.UTC().Format(time.RFC3339) },
		"words": func(s events.DeliveryStateState) string { return stateWords[s] },
	}).Parse(pageFile("page.html")))
)

func sourceHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

var stateWords = map[events.DeliveryStateState]string{
	events.DeliveryStateStateAdmitted:   "Starting",
	events.DeliveryStateStatePlanning:   "Planning",
	events.DeliveryStateStateCoding:     "Coding",
	events.DeliveryStateStateChecking:   "Checking",
	events.DeliveryStateStateVerifying:  "Review and CI",
	events.DeliveryStateStateReady:      "Ready for you",
	events.DeliveryStateStateNeedsOwner: "Stopped",
	events.DeliveryStateStateMerged:     "Merged",
	events.DeliveryStateStateClosed:     "Closed",
	events.DeliveryStateStateCancelled:  "Cancelled",
}

// card is a delivery on the page.
type card struct {
	api.DeliverySummary
	now time.Time
}

// NoteCount says how many notes a delivery has, such as "2 notes"; it is empty without any.
func (c card) NoteCount() string {
	switch {
	case c.Notes == nil || *c.Notes < 1:
		return ""
	case *c.Notes == 1:
		return "1 note"
	}
	return fmt.Sprintf("%d notes", *c.Notes)
}

// From says how far a time is from now, because the Hub does not know the browser's zone.
func (c card) From(at time.Time) string { return relative(at.Sub(c.now)) }

// servePage shows where each delivery is, for a browser. It changes nothing.
func (h *Hub) servePage(w http.ResponseWriter, r *http.Request, token store.Token) {
	list, err := h.Store.DeliverySummaries(r.Context(), 10)
	if err != nil {
		h.failed(w, token, "status page", err)
		return
	}
	page := struct {
		Style                template.CSS
		Script               template.JS
		Runs                 bool // the deliveries
		Owner, Moving, Ended []card
		Drain                *drainNote
	}{Style: template.CSS(pageStyle), Script: template.JS(pageScript), Runs: h.Deliveries != nil} //nolint:gosec // both are files of this program
	now := h.Clock.Now()
	if page.Drain, err = h.drainNote(r, now); err != nil {
		h.failed(w, token, "status page", err)
		return
	}
	for _, summary := range list {
		d := card{summary, now}
		switch d.Status.WaitsFor {
		case events.DeliveryStateWaitsForOwner:
			page.Owner = append(page.Owner, d)
		case events.DeliveryStateWaitsForNothing:
			page.Ended = append(page.Ended, d)
		default:
			page.Moving = append(page.Moving, d)
		}
	}
	var out bytes.Buffer
	if err := pageTemplate.Execute(&out, page); err != nil {
		h.failed(w, token, "status page", err)
		return
	}
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Security-Policy", pagePolicy)
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	if _, err := out.WriteTo(w); err != nil {
		h.Logger.Warn("answer not written", "client", token.Name, "error", err)
	}
}

func relative(d time.Duration) string {
	size := d.Abs()
	text := ""
	switch {
	case size < time.Minute:
		return "now"
	case size < time.Hour:
		text = fmt.Sprintf("%d min", size/time.Minute)
	case size < 48*time.Hour:
		text = fmt.Sprintf("%d h", size/time.Hour)
	default:
		text = fmt.Sprintf("%d days", size/(24*time.Hour))
	}
	if d < 0 {
		return text + " ago"
	}
	return "in " + text
}

// drainNote is what the page says of a drain that is on.
type drainNote struct {
	Reason  string
	Until   time.Time
	Left    string // how far Until is, because the Hub does not know the browser's zone
	Running int
}

// drainNote returns the drain that is on, nil without one.
func (h *Hub) drainNote(r *http.Request, now time.Time) (*drainNote, error) {
	d, on, err := h.Store.Drain(r.Context())
	if err != nil || !on {
		return nil, err
	}
	running, err := h.Store.Running(r.Context())
	if err != nil {
		return nil, err
	}
	return &drainNote{Reason: d.Reason, Until: d.Until, Left: relative(d.Until.Sub(now)), Running: running}, nil
}
