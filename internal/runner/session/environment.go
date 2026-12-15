package session

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// toolEnvironment names the variables of the runner that a session gets. It
// is an allow list, because the agent's commands see all that the sidecar has:
// a variable that nobody thought of, such as a new credential, stays out.
var toolEnvironment = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR"}

// environment returns the session's whole environment: the allowed variables
// of this process, then extra, which wins. With model keys, extra can change
// only allowed ones: others, such as NODE_OPTIONS or LD_PRELOAD, could load code
// into the sidecar before it reads the keys, or send them elsewhere.
func environment(extra []string, keys bool) ([]string, error) {
	env := []string{} // not nil, which would mean all of them to os/exec
	for _, name := range toolEnvironment {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	for _, entry := range extra {
		if name, _, _ := strings.Cut(entry, "="); keys && !slices.Contains(toolEnvironment, name) {
			return nil, fmt.Errorf("refusing to hand over the model keys: Config.Env sets %q, and with keys it can set only %s", name, strings.Join(toolEnvironment, ", "))
		}
	}
	return append(env, extra...), nil
}
