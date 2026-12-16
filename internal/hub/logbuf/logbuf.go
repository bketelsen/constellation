// Package logbuf keeps the newest lines that hubd logged, in memory, so that
// the Hub can stream them to a client.
package logbuf

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
)

const (
	// Capacity is the number of lines that a Buffer keeps.
	Capacity = 1000
	// MaxLine is the most bytes of a line that a Buffer keeps; the rest is cut.
	MaxLine = 4096
)

// Line is one line of the log. IDs rise by 1 from 1 for each line.
type Line struct {
	ID   int64
	Text string
}

// Buffer is an io.Writer that keeps its last Capacity lines. The zero value is
// not usable: make one with New.
type Buffer struct {
	mu      sync.Mutex
	gen     string // names this log: the ids of another Buffer mean nothing here
	lines   []Line // the last lines, oldest first
	last    int64
	partial []byte // a line that has no end yet
	changed chan struct{}
}

// New returns an empty Buffer.
func New() *Buffer {
	g := make([]byte, 8)
	_, _ = rand.Read(g)
	return &Buffer{gen: hex.EncodeToString(g), changed: make(chan struct{})}
}

// Generation names this Buffer. IDs begin at 1 in each one, so an id is only
// the position in the log of the generation that goes with it.
func (b *Buffer) Generation() string { return b.gen }

// Write takes the text of the log. It never fails.
func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rest := string(p)
	added := false
	for {
		i := strings.IndexByte(rest, '\n')
		if i < 0 {
			if room := MaxLine - len(b.partial); room > 0 {
				b.partial = append(b.partial, rest[:min(room, len(rest))]...)
			}
			break
		}
		if room := MaxLine - len(b.partial); room > 0 {
			b.partial = append(b.partial, rest[:min(room, i)]...)
		}
		b.last++
		b.lines = append(b.lines, Line{ID: b.last, Text: strings.ToValidUTF8(string(b.partial), "�")})
		if len(b.lines) > Capacity {
			b.lines = append(b.lines[:0], b.lines[len(b.lines)-Capacity:]...)
		}
		b.partial = b.partial[:0]
		rest = rest[i+1:]
		added = true
	}
	if added {
		close(b.changed)
		b.changed = make(chan struct{})
	}
	return len(p), nil
}

// Last returns the newest n lines, oldest first.
func (b *Buffer) Last(n int) []Line {
	b.mu.Lock()
	defer b.mu.Unlock()
	n = max(0, min(n, len(b.lines)))
	return append([]Line(nil), b.lines[len(b.lines)-n:]...)
}

// After returns the lines that follow the one with this id, oldest first. For
// an id that is older than what the Buffer keeps it returns all that it has.
func (b *Buffer) After(id int64) []Line {
	b.mu.Lock()
	defer b.mu.Unlock()
	skip := 0
	if len(b.lines) > 0 && id >= b.lines[0].ID {
		skip = int(min(id-b.lines[0].ID+1, int64(len(b.lines))))
	}
	return append([]Line(nil), b.lines[skip:]...)
}

// Changed returns a channel that is closed when a line is added after this call.
func (b *Buffer) Changed() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.changed
}
