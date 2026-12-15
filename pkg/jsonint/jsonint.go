// Package jsonint lets Go int fields decode numbers that JSON Schema counts as
// integers, such as 1.0 or 2E0; the generated types decode through it. It
// also applies the rules that ts/schema/lib/json.ts applies in TypeScript, so
// both languages read every number and object the same way.
package jsonint

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ErrInexact is the number rule: a number beyond the float64 range (1e400), a
// number whose decimal text has a fraction but which reads as a whole float64
// (1.00000000000000001, 0.99999999999999999 or 1e-400), and a whole number
// outside ±(2^53-1) (9007199254740992 or 1e300), are refused. A float64 or a
// JavaScript number would hold an infinity, an integer that the text does not
// say, or an integer that the two languages round differently.
var ErrInexact = errors.New("number beyond the float64 range, with a fraction that reads as a whole number, or a whole number beyond ±(2^53-1)")

// ErrDuplicateKey is the duplicate-key rule: a JSON object may not repeat a key
// at any depth, including two spellings that decode to the same name.
var ErrDuplicateKey = errors.New("duplicate object key")

// Unmarshal is json.Unmarshal after Canonical.
func Unmarshal(data []byte, v any) error {
	data, err := Canonical(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// Check returns ErrInexact for the first number that the rule refuses.
func Check(data []byte) error {
	_, err := Canonical(data)
	return err
}

// Canonical rewrites each integral number within ±(2^53-1), the range the
// schemas allow, as a plain integer, and refuses a number as ErrInexact says
// and a document with duplicate object keys as ErrDuplicateKey says.
func Canonical(data []byte) ([]byte, error) {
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
			if tok := data[i:j]; json.Valid(tok) {
				n, safe, whole := parse(string(tok))
				if f, _ := strconv.ParseFloat(string(tok), 64); math.IsInf(f, 0) || !whole && f == math.Trunc(f) || whole && !safe {
					return nil, fmt.Errorf("%w: %s", ErrInexact, tok)
				}
				if safe && strings.ContainsAny(string(tok), ".eE") {
					out, last = strconv.AppendInt(append(out, data[last:i]...), n, 10), j
				}
			}
			i = j - 1
		}
	}
	if out == nil {
		out = data
	} else {
		out = append(out, data[last:]...)
	}
	if json.Valid(out) {
		if err := checkDuplicateKeys(out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// checkDuplicateKeys refuses any object in valid JSON that repeats a decoded
// key. json.Decoder.Token decodes escapes in keys, so "a" and "\u0061" match.
func checkDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return checkValue(dec, "$")
}

func checkValue(dec *json.Decoder, path string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := tok.(string)
			if !ok {
				return fmt.Errorf("jsonint: object key is %T", tok)
			}
			if seen[key] {
				return fmt.Errorf("%w %q at %s", ErrDuplicateKey, key, path)
			}
			seen[key] = true
			if err := checkValue(dec, path+"."+key); err != nil {
				return err
			}
		}
		_, err := dec.Token()
		return err
	case '[':
		for i := 0; dec.More(); i++ {
			if err := checkValue(dec, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
		_, err := dec.Token()
		return err
	default:
		return fmt.Errorf("jsonint: unexpected %q", delim)
	}
}

// parse reads a JSON number literal, such as 1.5e1, as decimal text: whole
// reports whether its exact value is an integer, and safe whether that integer
// n is within ±(2^53-1).
func parse(s string) (n int64, safe, whole bool) {
	mant, exp, _ := strings.Cut(strings.ToLower(s), "e")
	w, frac, _ := strings.Cut(mant, ".")
	digits := strings.TrimRight(w+frac, "0")
	if strings.Trim(digits, "-0") == "" {
		return 0, true, true
	}
	x, err := strconv.Atoi(cmp.Or(exp, "0"))
	if err != nil { // an exponent beyond the int range
		return 0, false, !strings.HasPrefix(exp, "-")
	}
	switch e := x - len(frac) + len(w+frac) - len(digits); {
	case e < 0:
		return 0, false, false
	case e > 19:
		return 0, false, true
	default:
		v, err := strconv.ParseInt(digits+strings.Repeat("0", e), 10, 64)
		return v, err == nil && -maxSafe <= v && v <= maxSafe, true
	}
}

const maxSafe = 1<<53 - 1
