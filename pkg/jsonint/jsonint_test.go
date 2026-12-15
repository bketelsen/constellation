package jsonint

import (
	"strings"
	"testing"
)

func TestParseAndCanonical(t *testing.T) {
	ok := map[string]int64{"7": 7, "-30": -30, "1.0": 1, "2E0": 2, "1.5e1": 15, "-0.5e1": -5, "-0.0": 0, "0e99999999999999999999": 0,
		"100e-2": 1, "1" + strings.Repeat("0", 99) + "e-99": 1, "-9.223372036854775808e18": -9223372036854775808}
	for in, want := range ok {
		if got, ok := parse(in); !ok || got != want {
			t.Errorf("parse(%s) = %d, %v; want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"1.5", "1e-1", "9223372036854775808", "1e19", "1e999999999999", "1e+99999999999999999999"} {
		if got, ok := parse(in); ok {
			t.Errorf("parse(%s) = %d; want not an int64", in, got)
		}
	}
	in, want := `{"s":"x\"1.0\\","n":1.0,"f":1.5,"a":[2E0,-0.0,1e30,01.0]}`, `{"s":"x\"1.0\\","n":1,"f":1.5,"a":[2,0,1e30,01.0]}`
	if got := string(Canonical([]byte(in))); got != want {
		t.Errorf("Canonical(%s) = %s; want %s", in, got, want)
	}
}
