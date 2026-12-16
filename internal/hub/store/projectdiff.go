package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/bketelsen/constellation/internal/yamljson"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// MaxDiffBytes is the most that the diff of a project.changed event has. A longer
// diff is cut at the end of a line and says so on its last line.
const MaxDiffBytes = 32 << 10

const (
	diffContext = 3
	// maxDiffCells bounds the work to find what two specs share. Past it the
	// middle of the specs, between their common first and last lines, is shown
	// as removed and added.
	maxDiffCells = 4 << 20
)

// ProjectStream returns the stream of the project.changed events of a project.
func ProjectStream(id string) string { return "project/" + id }

// specDiff returns the unified diff, as YAML, from the spec that was stored
// before to the new one. With no old one (the first version) all of the new spec
// is added. The diff is cut to MaxDiffBytes.
func specDiff(old json.RawMessage, current project.ProjectSpec, from, to int) (string, error) {
	raw, err := json.Marshal(current)
	if err != nil {
		return "", err
	}
	diff, err := wholeDiff(old, raw, from, fmt.Sprintf("version %d", to))
	return cutDiff(diff), err
}

// wholeDiff is the diff of two stored specs, not cut. name is what the new one is called.
func wholeDiff(old, current json.RawMessage, from int, name string) (string, error) {
	after, err := yamlLines(current)
	if err != nil {
		return "", err
	}
	var before []string
	if old != nil {
		if before, err = yamlLines(old); err != nil {
			return "", err
		}
	}
	oldName := "/dev/null"
	if from > 0 {
		oldName = fmt.Sprintf("version %d", from)
	}
	return fmt.Sprintf("--- %s\n+++ %s\n", oldName, name) + unified(before, after), nil
}

func yamlLines(raw json.RawMessage) ([]string, error) {
	text, err := yamljson.ToYAML("", raw)
	if err != nil {
		return nil, err
	}
	_, text, _ = strings.Cut(text, "\n") // the comment line, which is empty here
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n"), nil
}

// cutDiff keeps whole lines up to MaxDiffBytes and ends a longer diff with a mark.
func cutDiff(d string) string {
	if len(d) <= MaxDiffBytes {
		return d
	}
	const room = 128 // for the mark
	end := strings.LastIndexByte(d[:MaxDiffBytes-room], '\n') + 1
	for end < MaxDiffBytes-room && end > 0 && !utf8.ValidString(d[:end]) {
		end--
	}
	return d[:end] + fmt.Sprintf("\\ diff cut here: %d of %d bytes are shown\n", end, len(d))
}

type edit struct {
	op   byte // ' ', '-' or '+'
	line string
}

// unified returns the hunks of the difference between two lists of lines.
func unified(a, b []string) string {
	edits := lineEdits(a, b)
	var out strings.Builder
	for i := 0; i < len(edits); {
		if edits[i].op == ' ' {
			i++
			continue
		}
		// A hunk starts diffContext lines before a change and goes on while the
		// next change is within twice that.
		start := max(i-diffContext, 0)
		end, last := i, i
		for ; end < len(edits); end++ {
			if edits[end].op != ' ' {
				last = end
			} else if end-last > 2*diffContext {
				break
			}
		}
		end = min(last+diffContext+1, len(edits))
		oldStart, newStart := 1, 1
		for _, e := range edits[:start] {
			if e.op != '+' {
				oldStart++
			}
			if e.op != '-' {
				newStart++
			}
		}
		oldN, newN := 0, 0
		for _, e := range edits[start:end] {
			if e.op != '+' {
				oldN++
			}
			if e.op != '-' {
				newN++
			}
		}
		if oldN == 0 {
			oldStart--
		}
		if newN == 0 {
			newStart--
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", oldStart, oldN, newStart, newN)
		for _, e := range edits[start:end] {
			out.WriteByte(e.op)
			out.WriteString(e.line)
			out.WriteByte('\n')
		}
		i = end
	}
	return out.String()
}

// lineEdits returns the lines of a and b in order, each as kept, removed or added.
func lineEdits(a, b []string) []edit {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	var edits []edit
	for _, l := range a[:prefix] {
		edits = append(edits, edit{' ', l})
	}
	midA, midB := a[prefix:len(a)-suffix], b[prefix:len(b)-suffix]
	edits = append(edits, middleEdits(midA, midB)...)
	for _, l := range a[len(a)-suffix:] {
		edits = append(edits, edit{' ', l})
	}
	return edits
}

func middleEdits(a, b []string) (edits []edit) {
	n, m := len(a), len(b)
	if n*m > maxDiffCells {
		for _, l := range a {
			edits = append(edits, edit{'-', l})
		}
		for _, l := range b {
			edits = append(edits, edit{'+', l})
		}
		return edits
	}
	// common[i][j] is the length of the longest common run of a[i:] and b[j:].
	common := make([][]int32, n+1)
	for i := range common {
		common[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && a[i] == b[j]:
			edits = append(edits, edit{' ', a[i]})
			i++
			j++
		case i < n && (j == m || common[i+1][j] >= common[i][j+1]):
			edits = append(edits, edit{'-', a[i]})
			i++
		default:
			edits = append(edits, edit{'+', b[j]})
			j++
		}
	}
	return edits
}
