package logbuf

import (
	"fmt"
	"strings"
	"testing"
)

func texts(l []Line) string {
	var s []string
	for _, x := range l {
		s = append(s, fmt.Sprintf("%d:%s", x.ID, x.Text))
	}
	return strings.Join(s, ",")
}

func TestLinesAcrossWrites(t *testing.T) {
	b := New()
	changed := b.Changed()
	_, _ = b.Write([]byte("a\nb"))
	select {
	case <-changed:
	default:
		t.Fatal("a whole line did not signal")
	}
	_, _ = b.Write([]byte("c\n\nd\n"))
	if got := texts(b.Last(10)); got != "1:a,2:bc,3:,4:d" {
		t.Fatalf("lines = %s", got)
	}
	if got := texts(b.Last(2)); got != "3:,4:d" {
		t.Fatalf("last 2 = %s", got)
	}
	if got := texts(b.After(2)); got != "3:,4:d" {
		t.Fatalf("after 2 = %s", got)
	}
	if got := texts(b.After(4)); got != "" {
		t.Fatalf("after 4 = %s", got)
	}
	if got := texts(b.After(0)); got != "1:a,2:bc,3:,4:d" {
		t.Fatalf("after 0 = %s", got)
	}
}

func TestKeepsOnlyTheNewest(t *testing.T) {
	b := New()
	for i := 1; i <= Capacity+5; i++ {
		_, _ = fmt.Fprintf(b, "l%d\n", i)
	}
	got := b.Last(Capacity + 100)
	if len(got) != Capacity || got[0].ID != 6 || got[len(got)-1].ID != Capacity+5 {
		t.Fatalf("kept %d lines from %d to %d", len(got), got[0].ID, got[len(got)-1].ID)
	}
	if after := b.After(1); len(after) != Capacity {
		t.Fatalf("after an id that is gone: %d lines", len(after))
	}
}

func TestCutsLongLine(t *testing.T) {
	b := New()
	_, _ = b.Write([]byte(strings.Repeat("x", MaxLine*2) + "\n"))
	_, _ = b.Write([]byte("next\n"))
	got := b.Last(2)
	if len(got[0].Text) != MaxLine || got[1].Text != "next" {
		t.Fatalf("lengths %d, %q", len(got[0].Text), got[1].Text)
	}
}
