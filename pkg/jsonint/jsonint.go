// Package jsonint lets Go int fields decode numbers that JSON Schema counts as
// integers, such as 1.0 or 2E0; the generated types decode through it.
package jsonint

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
)

// Unmarshal is json.Unmarshal after Canonical.
func Unmarshal(data []byte, v any) error { return json.Unmarshal(Canonical(data), v) }

// Canonical rewrites each integral number within ±(2^53-1), the range the
// schemas allow, as a plain integer.
func Canonical(data []byte) []byte {
	var out []byte
	last := 0
	for i := 0; i < len(data); i++ {
		if c := data[i]; c == '"' {
			for i++; i < len(data) && data[i] != '"'; i++ {
				if data[i] == '\\' {
					i++
				}
			}
		} else if c == '-' || c >= '0' && c <= '9' {
			j := i
			for j < len(data) && strings.IndexByte("+-.eE0123456789", data[j]) >= 0 {
				j++
			}
			if tok := data[i:j]; strings.ContainsAny(string(tok), ".eE") && json.Valid(tok) {
				if n, ok := parse(string(tok)); ok {
					out, last = strconv.AppendInt(append(out, data[last:i]...), n, 10), j
				}
			}
			i = j - 1
		}
	}
	if out == nil {
		return data
	}
	return append(out, data[last:]...)
}

// parse returns the exact value of a JSON number literal, such as 1.5e1, that
// is an integer within ±(2^53-1).
func parse(s string) (int64, bool) {
	mant, exp, _ := strings.Cut(strings.ToLower(s), "e")
	whole, frac, _ := strings.Cut(mant, ".")
	digits := strings.TrimRight(whole+frac, "0")
	if strings.Trim(digits, "-0") == "" {
		return 0, true
	}
	x, err := strconv.Atoi(cmp.Or(exp, "0"))
	e := x - len(frac) + len(whole+frac) - len(digits)
	if err != nil || e < 0 || e > 19 {
		return 0, false
	}
	v, err := strconv.ParseInt(digits+strings.Repeat("0", e), 10, 64)
	return v, err == nil && -maxSafe <= v && v <= maxSafe
}

const maxSafe = 1<<53 - 1
