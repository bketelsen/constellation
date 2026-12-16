package chief

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/bketelsen/constellation/pkg/schema/api"
)

// Refs are the references that a run of a turn was given with its records. An answer can have no other.
type Refs struct {
	All []string
	// NeedsYou are those of the first group of the home page, in its order.
	NeedsYou []string
}

// needsYou stands in an answer for all of NeedsYou.
const needsYou = "needs-you"

var (
	// reference is what an answer writes for a record, such as [[delivery/01K…]]. What else is in two
	// brackets is text.
	reference = regexp.MustCompile(`\[\[ *(needs-you|[a-z-]+/[^\s\[\]]+) *\]\]`)
	// begun is a reference at the end of a text that is still written.
	begun = regexp.MustCompile(`(- *)?\[(\[[^\[\]\n]*\]?)?$`)
)

func ofDelivery(d api.DeliverySummary) string { return "delivery/" + string(d.ID) }
func ofChange(p api.ProjectProposal) string   { return "proposal/" + string(p.ID) }
func ofPull(p pull) string                    { return "pull/" + p.Repo + "/" + strconv.Itoa(p.Number) }

// Write returns an answer as the owner gets it, in which each reference is one that the run was given.
// It writes out the references of needs-you, and says of any other one that it is not in the records.
// Only the first needs-you is written out: a text with many of them would else become very long.
// With whole false the text is still written, and a reference that has only begun is left out.
func (r Refs) Write(answer string, whole bool) string {
	if !whole {
		answer = begun.ReplaceAllString(answer, "")
	}
	given, written := map[string]bool{}, false
	for _, ref := range r.All {
		given[ref] = true
	}
	lines := strings.Split(answer, "\n")
	for i, line := range lines {
		separator := ", "
		if alone := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")); alone == reference.FindString(alone) && strings.Contains(alone, needsYou) {
			separator, line = "\n", alone
		}
		lines[i] = replace(line, func(ref string) string {
			switch {
			case ref == needsYou && len(r.NeedsYou) == 0:
				return "Nothing needs you."
			case ref == needsYou && written:
				return "what needs you"
			case ref == needsYou:
				written = true
				return "[[" + strings.Join(r.NeedsYou, "]]"+separator+"[[") + "]]"
			case given[ref]:
				return "[[" + ref + "]]"
			}
			return ref + " (not in the records)"
		})
	}
	return strings.Join(lines, "\n")
}

// Deliveries returns the ids of the deliveries that a text from Write refers to.
func Deliveries(text string) (ids []string) {
	for _, m := range reference.FindAllStringSubmatch(text, -1) {
		if id, ok := strings.CutPrefix(m[1], "delivery/"); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// Names writes each reference of a text from Write in words, for the conversation that the chief
// gets: it could take a reference there for one that it may use now. The changes are those that wait.
// They have no title, so their name has the id, which the records have too.
func Names(text string, deliveries []api.DeliverySummary, changes []api.ProjectProposal) string {
	names := map[string]string{}
	for _, d := range deliveries {
		names[ofDelivery(d)] = d.Repo + "#" + strconv.Itoa(int(d.Issue)) + " " + strconv.Quote(d.Title)
	}
	for _, p := range changes {
		names[ofChange(p)] = "the change of " + string(p.Project) + " with the id " + string(p.ID)
	}
	return replace(text, func(ref string) string {
		if name := names[ref]; name != "" {
			return name
		}
		if id, ok := strings.CutPrefix(ref, "proposal/"); ok {
			return "a change of a project that does not wait any more, with the id " + id
		}
		kind, rest, _ := strings.Cut(ref, "/")
		at := strings.LastIndex(rest, "/")
		switch kind {
		case "pull":
			return "pull request " + rest[:max(at, 0)] + "#" + rest[at+1:]
		case "issue":
			return "issue " + rest[at+1:] + " of the project " + rest[:max(at, 0)]
		case "project":
			return "the project " + rest
		}
		return "a delivery"
	})
}

func replace(text string, f func(ref string) string) string {
	return reference.ReplaceAllStringFunc(text, func(all string) string { return f(reference.FindStringSubmatch(all)[1]) })
}
