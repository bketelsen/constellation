package jsonint

import (
	"errors"
	"strings"
	"testing"
)

func TestParseAndCanonical(t *testing.T) {
	ok := map[string]int64{"7": 7, "-30": -30, "1.0": 1, "2E0": 2, "1E+0": 1, "10e-1": 1, "1.5e1": 15, "-0.5e1": -5, "-0.0": 0,
		"0e99999999999999999999": 0, "100e-2": 1, "1" + strings.Repeat("0", 99) + "e-99": 1, "9007199254740991.0": 1<<53 - 1,
		"-9.007199254740991e15": -(1<<53 - 1)}
	for in, want := range ok {
		if got, safe, whole := parse(in); !safe || !whole || got != want {
			t.Errorf("parse(%s) = %d, %v, %v; want %d", in, got, safe, whole, want)
		}
	}
	for in, whole := range map[string]bool{"1.5": false, "1e-1": false, "1.00000000000000001": false, "1e-400": false,
		"1e-99999999999999999999": false, "9223372036854775808": true, "1e19": true, "1e999999999999": true,
		"1e+99999999999999999999": true, "9007199254740992.0": true, "-9.007199254740992e15": true} {
		if got, safe, w := parse(in); safe || w != whole {
			t.Errorf("parse(%s) = %d, %v, %v; want unsafe, whole %v", in, got, safe, w, whole)
		}
	}
	in, want := `{"s":"x\"1.0\\","n":1.0,"f":1.5,"a":[2E0,-0.0,01.0]}`, `{"s":"x\"1.0\\","n":1,"f":1.5,"a":[2,0,01.0]}`
	if got, err := Canonical([]byte(in)); err != nil || string(got) != want {
		t.Errorf("Canonical(%s) = %s, %v; want %s", in, got, err, want)
	}
}

// TestInexact pins the number rule: an infinity, or a fraction that reads as
// a whole number, is refused anywhere in a document, not only at the top.
func TestInexact(t *testing.T) {
	for _, in := range []string{"1.00000000000000001", "0.99999999999999999", "1e-400", "-1e-400", "4503599627370497.5",
		"9007199254740990.9", "1e400", "-1e309", "1" + strings.Repeat("0", 309), `{"a":[1,{"b":1.00000000000000001}]}`,
		"9007199254740992", "-9007199254740992", "18446744073709551616", "1e19", "1e308", `{"args":{"n":1e300}}`,
		`{"subject":{"items":[1,{"n":-9007199254740992}]}}`} {
		if err := Check([]byte(in)); !errors.Is(err, ErrInexact) {
			t.Errorf("Check(%s) = %v; want ErrInexact", in, err)
		}
		var v any
		if err := Unmarshal([]byte(in), &v); !errors.Is(err, ErrInexact) {
			t.Errorf("Unmarshal(%s) = %v; want ErrInexact", in, err)
		}
	}
	for _, in := range []string{"0.1", "1.5", "4503599627370495.5", "-0", "1e-5", "0e99999999999999999999",
		"9007199254740991", "-9007199254740991", "9007199254740991.0", `"1.00000000000000001"`,
		`{"args":{"a":0.1,"b":1e-5}}`} {
		if err := Check([]byte(in)); err != nil {
			t.Errorf("Check(%s) = %v; want nil", in, err)
		}
	}
}

// TestDuplicateKeys pins the duplicate-key rule: a repeated key anywhere in a
// valid document is refused, including an escaped spelling of the same name.
func TestDuplicateKeys(t *testing.T) {
	for _, in := range []string{
		`{"a":1,"a":2}`, `{"a":1,"a":1}`, `{"a":{"b":1,"b":2}}`,
		`{"a":[{"b":1},{"c":2,"c":3}]}`, `{"a":1,"\u0061":2}`, `{"outer":{"inner":true,"\u0069nner":false}}`,
	} {
		if err := Check([]byte(in)); !errors.Is(err, ErrDuplicateKey) {
			t.Errorf("Check(%s) = %v; want ErrDuplicateKey", in, err)
		}
		var v any
		if err := Unmarshal([]byte(in), &v); !errors.Is(err, ErrDuplicateKey) {
			t.Errorf("Unmarshal(%s) = %v; want ErrDuplicateKey", in, err)
		}
	}
	for _, in := range []string{
		`{"a":1,"b":2}`, `{"a":1,"A":2}`, `[{"a":1},{"a":2}]`, `{"a":1,"a ":2}`,
	} {
		if err := Check([]byte(in)); err != nil {
			t.Errorf("Check(%s) = %v; want nil", in, err)
		}
	}
}
