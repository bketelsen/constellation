package schema_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	goStruct = regexp.MustCompile(`^type (\w+) struct`)
	rawField = regexp.MustCompile("json\\.RawMessage `json:\"(\\w+)")
	tableRow = regexp.MustCompile("(?m)^\\| `(\\w+)` of (.+?) \\| `wire\\.(\\w+)` \\| (.+) \\|$")
	goType   = regexp.MustCompile("`(\\w+)\\.(\\w+)`")
	typeName = regexp.MustCompile("`([A-Z]\\w+)`")
)

// TestRawFieldTable checks the table in README.md that says which contract
// decodes each raw field: it has a row for every raw field of the generated
// types (an id needs no second decode), and the contract of each row decodes
// the field's payload in every valid fixture.
func TestRawFieldTable(t *testing.T) {
	missing := map[string]bool{}
	files, err := filepath.Glob("../pkg/schema/*/*.gen.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no generated types: %v", err)
	}
	for _, file := range files {
		typ := ""
		for line := range strings.Lines(read(t, file)) {
			if m := goStruct.FindStringSubmatch(line); m != nil {
				typ = filepath.Base(filepath.Dir(file)) + "." + m[1]
			} else if m := rawField.FindStringSubmatch(line); m != nil && m[1] != "id" {
				missing[m[1]+" of "+typ] = true
			}
		}
	}

	sets := map[string][]fixture{}
	for _, set := range fixtureSets(t) {
		sets[set.Name] = set.Valid
	}
	for _, row := range tableRow.FindAllStringSubmatch(read(t, "README.md"), -1) {
		field, contract, payload := row[1], row[3], row[4]
		for _, typ := range goType.FindAllStringSubmatch(row[2], -1) {
			key, pkg := field+" of "+typ[1]+"."+typ[2], typ[1]
			if !missing[key] {
				t.Errorf("%s: a second row, or no such raw field", key)
			}
			delete(missing, key)

			decoded := 0
			check := func(newPayload func() any, raw []byte) {
				decoded++
				if err := contracts[strings.ToLower(contract)].Decode(raw, newPayload()); err != nil {
					t.Errorf("%s: wire.%s does not decode it: %v", key, contract, err)
				}
			}
			for _, f := range sets[pkg] {
				if field == payloads[pkg].field {
					if newPayload, raw := payloadOf(t, pkg, f); newPayload != nil {
						check(newPayload, raw)
					}
					continue
				}
				// No generated table gives a result's type: the row names the types.
				for _, name := range typeName.FindAllStringSubmatch(payload, -1) {
					if newPayload := goTypes[pkg+"#"+name[1]]; newPayload != nil && f.Def == name[1] {
						check(newPayload, f.Value)
					}
				}
			}
			if decoded == 0 {
				t.Errorf("%s: no fixture has its payload", key)
			}
		}
	}
	for key := range missing {
		t.Errorf("README.md: no row for the raw field %s", key)
	}
}

// TestRawFieldText checks the same rule where it is prose: the data of an event
// belongs to the events contract, never to the contract that carried it.
func TestRawFieldText(t *testing.T) {
	wrong := regexp.MustCompile(`call on the same contract`)
	for file, rules := range map[string][]string{
		"../pkg/wire/wire.go": {"The data of an event belongs to Events, whichever contract carried the event: decode it with Events"},
		"README.md": {
			"on the contract that defines the payload, which for event data is not the contract of the message that carried it",
			"then the body's `data` with `wire.Events`",
		},
	} {
		text := strings.Join(strings.Fields(strings.ReplaceAll(read(t, file), "\n//", "\n")), " ")
		if found := wrong.FindString(text); found != "" {
			t.Errorf("%s says %q: event data needs the events contract", file, found)
		}
		for _, rule := range rules {
			if !strings.Contains(text, rule) {
				t.Errorf("%s no longer says %q", file, rule)
			}
		}
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
