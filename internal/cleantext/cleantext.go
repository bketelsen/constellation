// Package cleantext makes text from an agent, a plugin or a file safe to print
// and to log.
package cleantext

import (
	"fmt"
	"strings"
	"unicode"
)

// Clean makes a text safe for the terminal. Only
// newlines and tabs stay: other control characters could move the cursor, change
// the window title or the clipboard, and invisible format characters could show
// text in another order than it has. They become escapes such as \u001b, which
// mean the same in a double-quoted YAML string.
func Clean(text string) string {
	var out strings.Builder
	for _, r := range strings.ReplaceAll(text, "\r\n", "\n") { // an invalid byte becomes U+FFFD
		switch {
		case r == '\r':
			r = '\n' // a progress line
		case r == '\n' || r == '\t' || r == '\u200c' || r == '\u200d': // joiners, as in emoji
		case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Noncharacter_Code_Point):
			if r > 0xffff {
				_, _ = fmt.Fprintf(&out, `\U%08x`, r)
			} else {
				_, _ = fmt.Fprintf(&out, `\u%04x`, r)
			}
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// ASCII is Clean for a text that somebody approves: each character that is not ASCII becomes an
// escape too, because many look like another one or like nothing.
func ASCII(text string) string {
	var out strings.Builder
	for _, r := range Clean(text) {
		switch {
		case r < 0x80:
			out.WriteRune(r)
		case r > 0xffff:
			_, _ = fmt.Fprintf(&out, `\U%08x`, r)
		default:
			_, _ = fmt.Fprintf(&out, `\u%04x`, r)
		}
	}
	return out.String()
}

// Line makes a text one clean line of at most about limit bytes.
func Line(text string, limit int) string {
	cut := len(text) > limit
	if cut {
		text = text[:limit]
	}
	if text = strings.Join(strings.Fields(Clean(text)), " "); len(text) > limit { // escapes are longer
		text, cut = text[:limit], true
	}
	if cut {
		text = strings.ToValidUTF8(text, "") + "…"
	}
	return text
}
