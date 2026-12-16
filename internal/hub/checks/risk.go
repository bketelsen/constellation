package checks

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bketelsen/constellation/pkg/jsonint"
)

// The rules for the levels are those of frostyard/core (docs/specs/risk-paths.md), which
// the triage workflow of each repository uses for its label. Both must come to the same
// level, so test/risk-levels.test.mjs holds core's own code against the cases in testdata.

// levels are the risk levels, the strictest first.
var levels = []string{"L1", "L2", "L3", "L4"}

// The floor of the organization: such a path is at least this strict, whatever the list of
// a repository says.
var (
	floorWords = []string{"secret", "secrets", "credential", "credentials", "password", "passwords", "passwd",
		"signing", "keyring", "keyrings", "keys", "gpg", "pgp"}
	floorExtensions = []string{"pem", "key", "p12", "pfx", "gpg", "asc"}
	floorGlobs      = []string{".github/workflows/**", ".github/actions/**", ".github/risk-paths.json", "policies/**", ".github/policies/**"}
)

const (
	maxWhy        = 200
	maxExpansions = 256
)

// riskList is .github/risk-paths.json of a repository.
type riskList struct {
	byDefault string
	entries   []riskEntry
}

type riskEntry struct{ glob, level, why string }

// noList is for a repository without a list: only the floor makes a path stricter.
var noList = riskList{byDefault: "L3"}

// parseList reads a list of version 1 or 2. Like the workflow it takes nothing that it does
// not know, because a misspelled word would silently make a path less strict.
func parseList(raw []byte) (riskList, error) {
	var value any
	if err := jsonint.Unmarshal(raw, &value); err != nil { // also for a name that is there twice
		return riskList{}, err
	}
	// A map and no struct: the names of a struct's fields also match in another case.
	top, ok := value.(map[string]any)
	if !ok {
		return riskList{}, errors.New("no object")
	}
	list := riskList{byDefault: "L3"}
	version, _ := top["schema_version"].(float64)
	names, entryNames := []string{"paths", "schema_version"}, []string{"glob", "why"}
	switch version {
	case 1:
	case 2:
		names, entryNames = []string{"default_level", "paths", "schema_version"}, []string{"glob", "level", "why"}
		if list.byDefault, ok = top["default_level"].(string); !ok || !slices.Contains(levels, list.byDefault) {
			return riskList{}, errors.New("default_level is no level")
		}
	default:
		return riskList{}, errors.New("schema_version is not 1 or 2")
	}
	if err := exactly(top, names); err != nil {
		return riskList{}, err
	}
	paths, ok := top["paths"].([]any)
	if !ok || len(paths) == 0 {
		return riskList{}, errors.New("paths has no entry")
	}
	for i, p := range paths {
		entry, ok := p.(map[string]any)
		if !ok {
			return riskList{}, fmt.Errorf("paths[%d] is no object", i)
		}
		if err := exactly(entry, entryNames); err != nil {
			return riskList{}, fmt.Errorf("paths[%d]: %w", i, err)
		}
		e := riskEntry{level: "L1"} // all of version 1 is
		if version == 2 {
			e.level, _ = entry["level"].(string)
		}
		e.glob, _ = entry["glob"].(string)
		e.why, _ = entry["why"].(string)
		switch globs := expand(e.glob); {
		case !slices.Contains(levels, e.level):
			return riskList{}, fmt.Errorf("paths[%d]: %q is no level", i, e.level)
		case globs == nil || slices.ContainsFunc(globs, badGlob):
			return riskList{}, fmt.Errorf("paths[%d]: %q is no valid pattern", i, e.glob)
		case slices.ContainsFunc(list.entries, func(o riskEntry) bool { return o.glob == e.glob }):
			return riskList{}, fmt.Errorf("paths[%d]: %q is there twice", i, e.glob)
		case strings.TrimFunc(e.why, space) == "" || utf8.RuneCountInString(e.why) > maxWhy:
			return riskList{}, fmt.Errorf("paths[%d]: why must have 1 to %d characters", i, maxWhy)
		}
		list.entries = append(list.entries, e)
	}
	return list, nil
}

// space is what JavaScript, and so core's code, takes for a space.
func space(r rune) bool { return r == '\ufeff' || r != '\u0085' && unicode.IsSpace(r) }

func exactly(object map[string]any, names []string) error {
	if got := slices.Sorted(maps.Keys(object)); !slices.Equal(got, names) {
		return fmt.Errorf("it has the names %q and not %q", got, names)
	}
	return nil
}

// level returns the level of a path, and why it is that strict.
func (l riskList) level(file string) (level, why string) {
	level, why = l.byDefault, "the default"
	found := false
	for _, e := range l.entries {
		if (!found || e.level < level) && matches(e.glob, file) {
			level, why, found = e.level, e.why, true
		}
	}
	if floor, reason := floorOf(file); floor != "" && floor < level {
		return floor, reason
	}
	return level, why
}

func floorOf(file string) (level, why string) {
	for _, word := range strings.FieldsFunc(strings.ToLower(file), func(r rune) bool { return strings.ContainsRune("/.-_", r) }) {
		if slices.Contains(floorWords, word) {
			return "L1", fmt.Sprintf("the word %q in the path", word)
		}
	}
	name := path.Base(file)
	if dot := strings.LastIndexByte(name, '.'); dot > 0 && slices.Contains(floorExtensions, strings.ToLower(name[dot+1:])) {
		return "L1", "a file with a name like " + name[dot:]
	}
	for _, glob := range floorGlobs {
		if matches(glob, file) {
			return "L2", "governance: " + glob
		}
	}
	return "", ""
}

// expand returns the patterns that one with {a,b} stands for, or nil when it is not valid.
func expand(glob string) []string {
	out := []string{""}
	for glob != "" {
		i := strings.IndexAny(glob, "{}")
		if i < 0 {
			i = len(glob)
		}
		for n := range out {
			out[n] += glob[:i]
		}
		if glob = glob[i:]; glob == "" {
			break
		}
		end := strings.IndexByte(glob, '}')
		if glob[0] == '}' || end < 0 || strings.Contains(glob[1:end], "{") {
			return nil
		}
		words := strings.Split(glob[1:end], ",")
		if len(words) < 2 || slices.Contains(words, "") || len(out)*len(words) > maxExpansions {
			return nil
		}
		next := make([]string, 0, len(out)*len(words))
		for _, start := range out {
			for _, word := range words {
				next = append(next, start+word)
			}
		}
		out, glob = next, glob[end+1:]
	}
	return out
}

// badGlob says whether an expanded pattern is not valid.
func badGlob(glob string) bool {
	if strings.ContainsAny(glob, `[]!\`) || strings.HasPrefix(glob, "./") {
		return true
	}
	return slices.ContainsFunc(strings.Split(glob, "/"), func(part string) bool {
		return part == "" || part == ".." || part != "**" && strings.Contains(part, "**")
	})
}

// matches says whether a valid pattern matches a whole path.
func matches(glob, file string) bool {
	parts := strings.Split(file, "/")
	return slices.ContainsFunc(expand(glob), func(g string) bool { return matchParts(strings.Split(g, "/"), parts) })
}

func matchParts(glob, parts []string) bool {
	// at[i] says whether the pattern so far matches the first i parts.
	at := make([]bool, len(parts)+1)
	at[0] = true
	for _, g := range glob {
		next := make([]bool, len(parts)+1)
		for i := range next {
			if g == "**" {
				next[i] = at[i] || i > 0 && next[i-1]
			} else if i > 0 && at[i-1] {
				next[i] = matchPart([]rune(g), []rune(parts[i-1]))
			}
		}
		at = next
	}
	return at[len(parts)]
}

// matchPart matches one part of a path, by characters. path.Match also starts a match in the
// middle of one that has more than one byte.
func matchPart(glob, part []rune) bool {
	at := make([]bool, len(part)+1)
	at[0] = true
	for _, g := range glob {
		next := make([]bool, len(part)+1)
		for i := range next {
			if g == '*' {
				next[i] = at[i] || i > 0 && next[i-1]
			} else {
				next[i] = i > 0 && at[i-1] && (g == '?' || g == part[i-1])
			}
		}
		at = next
	}
	return at[len(part)]
}
