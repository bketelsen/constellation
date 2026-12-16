// Package weaken says what a change of a project allows that was not allowed before (ADR-0031).
package weaken

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// rule judges the change of one field.
type rule struct {
	// why says what the new value allows more, empty when it allows nothing more. A value is nil
	// when the spec does not have it.
	why func(old, new any) string
	// fields says that each field below this one has a rule of its own.
	fields bool
}

// rules has each field of schema/project.schema.json. A field without a rule weakens a project
// with each change.
//
// What passes twice must also pass in one step, or a client could weaken a project in small
// steps: each rule lets through only values that allow the same or less.
var rules = map[string]rule{
	"project": {why: always("it is another project")},
	"owner":   {why: always("it belongs to another owner, whose runners it can use")},
	"repo":    {why: always("its tasks work in another repository")},
	"branch":  {why: always("changes go to another branch, and its tools and its list of risk paths count")},

	"runner": {why: never, fields: true},
	"runner.isolation": {why: func(_, new any) string {
		if new == nil || new == string(project.RunnerIsolationSandbox) {
			return ""
		}
		return "its tasks can run on a runner that is not registered as sandbox"
	}},
	// A label can stand for a protection, such as sandbox.
	"runner.labels": {why: func(old, new any) string {
		return listed("its tasks can run on a runner without the label", without(list(old), list(new)))
	}},
	// These only say how much of a machine a task needs.
	"runner.resources":           {why: never, fields: true},
	"runner.resources.cpus":      {why: never},
	"runner.resources.memoryMiB": {why: never},

	// The block itself, also an empty one, makes the Hub give each task a sandbox of its own.
	"sandbox": {why: func(_, new any) string {
		if new != nil {
			return ""
		}
		return "a task that is no step of a delivery can run without a sandbox of its own"
	}, fields: true},
	"sandbox.hosts": {why: func(old, new any) string {
		return listed("its tasks can reach", slices.DeleteFunc(list(new), func(host any) bool {
			return slices.ContainsFunc(list(old), func(allowed any) bool { return covers(allowed, host) })
		}))
	}},
	"sandbox.prepare": {why: func(_, new any) string {
		if new == nil {
			return ""
		}
		return "another script makes the tools of its tasks, and can reach every public host"
	}},

	// How much runs at once is also limited by the Hub's own settings.
	"limits":       {why: never, fields: true},
	"limits.slots": {why: never},

	"gates": {why: func(old, new any) string {
		before, after := list(old), list(new)
		for i := range before {
			if i >= len(after) || !sameGate(before[i], after[i]) {
				return "a gate is gone or is another one, so a change may pass with less"
			}
		}
		return ""
	}},
	// A hook can allow something and can forbid it.
	"hooks": {why: func(old, new any) string {
		if len(list(old)) == 0 && len(list(new)) == 0 {
			return ""
		}
		return "other scripts run as hooks"
	}},
	"tools": {why: never, fields: true},
	"tools.mcp": {why: func(old, new any) string {
		return listed("its tasks can use the MCP server", without(list(new), list(old)))
	}},
	"secrets": {why: func(old, new any) string {
		return listed("its tasks get the secret", without(list(new), list(old)))
	}},
}

func never(_, _ any) string { return "" }

func always(why string) func(_, _ any) string { return func(_, _ any) string { return why } }

// Weakens returns what the new spec allows that the old one does not, nothing when it allows the
// same or less. old is nil for a new project. That one is compared with a project that has only
// its names and its repository: it may have these without an approval, because no one has put
// trust into it yet.
func Weakens(old *project.ProjectSpec, spec project.ProjectSpec) ([]api.Weakening, error) {
	if old == nil {
		old = &project.ProjectSpec{Project: spec.Project, Owner: spec.Owner, Repo: spec.Repo, Branch: spec.Branch}
	}
	before, err := fields(*old)
	if err != nil {
		return nil, err
	}
	after, err := fields(spec)
	if err != nil {
		return nil, err
	}
	return compare("", before, after), nil
}

func compare(prefix string, old, new map[string]any) []api.Weakening {
	found := []api.Weakening{}
	names := slices.AppendSeq(slices.Collect(maps.Keys(old)), maps.Keys(new))
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		path, a, b := prefix+name, old[name], new[name]
		if reflect.DeepEqual(a, b) {
			continue
		}
		r, known := rules[path]
		if !known {
			r.why = always("the Hub has no rule for this field yet, so each change of it needs an approval")
		}
		if why := r.why(a, b); why != "" {
			found = append(found, api.Weakening{Field: path, Why: why})
		}
		if r.fields {
			below, _ := a.(map[string]any)
			now, _ := b.(map[string]any)
			found = append(found, compare(path+".", below, now)...)
		}
	}
	return found
}

func list(v any) []any {
	l, _ := v.([]any)
	return slices.Clone(l)
}

// without returns the items of a list that another one does not have.
func without(all, other []any) []any {
	return slices.DeleteFunc(all, func(v any) bool { return slices.Contains(other, v) })
}

func listed(what string, items []any) string {
	if len(items) == 0 {
		return ""
	}
	names := make([]string, len(items))
	for i, item := range items {
		names[i] = fmt.Sprint(item)
		if strings.ContainsFunc(names[i], odd) {
			names[i] = strconv.QuoteToASCII(names[i]) // it could read as a sentence of the Hub
		}
	}
	return what + " " + strings.Join(names, ", ")
}

// odd says whether a character is none of those in a host, a label or the name of a secret.
func odd(r rune) bool {
	return !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-.:*", r)
}

// covers says whether a host of the allow list, such as *.example.com, allows all of another one.
func covers(allowed, host any) bool {
	a, _ := allowed.(string)
	h, _ := host.(string)
	if a == h {
		return true
	}
	below, wild := strings.CutPrefix(a, "*")
	return wild && strings.HasSuffix(strings.TrimPrefix(h, "*"), below)
}

// sameGate says whether a gate still asks for the same. One that was only a hint may block now.
func sameGate(old, new any) bool {
	a, _ := old.(map[string]any)
	b, _ := new.(map[string]any)
	a, b = maps.Clone(a), maps.Clone(b)
	hint := a["required"] == false
	blocks := b["required"] != false
	delete(a, "required")
	delete(b, "required")
	return (hint || blocks) && reflect.DeepEqual(a, b)
}
