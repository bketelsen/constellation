package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
)

// Limits are the Hub's slot limits (design section 7). A task starts only when
// every level has room. 0 is no limit.
type Limits struct {
	// Global is the number of tasks that run at once.
	Global int `json:"global"`
	// Owner is the limit of each owner that Owners does not name.
	Owner  int            `json:"owner"`
	Owners map[string]int `json:"owners"`
	// Project is the limit of a project whose spec sets no limits.slots.
	Project int `json:"project"`
	// Providers is the number of tasks per minute that may start on a model
	// provider. The Hub sees task starts, not each model request.
	Providers map[string]int `json:"providers"`
}

// ParseLimits reads Limits from JSON. A misspelled name is an error, because it
// would silently be no limit.
func ParseLimits(raw []byte) (l Limits, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err = dec.Decode(&l)
	return l, err
}

// Why a task waits, when a level is full.
const (
	globalFull   = "global slot full"
	ownerFull    = "owner slot full"
	projectFull  = "project slot full"
	providerFull = "provider rate limit reached"
	runnerFull   = "runner slot full"
	noRunner     = "no runner connected"
)

// blocked returns the first level that has no room for a task, or "". For the
// provider level it also returns when the next start leaves the window. The
// level of the runner comes later, in pick.
func (l Limits) blocked(w store.Waiting, u store.Usage) (reason string, until time.Time) {
	full := func(used, limit int) bool { return limit > 0 && used >= limit }
	owner, ok := l.Owners[w.Owner]
	if !ok {
		owner = l.Owner
	}
	project := w.ProjectSlots
	if project == 0 {
		project = l.Project
	}
	paused, isPaused := u.Paused[w.Provider]
	starts, perMinute := u.Starts[w.Provider], l.Providers[w.Provider]
	switch {
	// First, because it can last for hours.
	case isPaused:
		return fmt.Sprintf("the limit of %s is reached, next try at %s", w.Provider, paused.UTC().Format("2006-01-02 15:04 UTC")), paused
	case full(u.Global, l.Global):
		return globalFull, until
	case full(u.Owners[w.Owner], owner):
		return ownerFull, until
	case full(u.Projects[store.ProjectKey(w.Owner, w.Project)], project):
		return projectFull, until
	case full(len(starts), perMinute):
		return providerFull, starts[len(starts)-perMinute].Add(store.Minute)
	}
	return "", until
}

// drainReason is why a task waits while the Hub drains.
func drainReason(until time.Time) string {
	return fmt.Sprintf("the Hub drains, no task starts until %s", until.UTC().Format("2006-01-02 15:04 UTC"))
}
