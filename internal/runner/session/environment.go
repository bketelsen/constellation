package session

import "os"

// toolEnvironment names the variables of the runner that a session gets. It
// is an allow list, because the agent's commands see all that the sidecar has:
// a variable that nobody thought of, such as a new credential, stays out.
var toolEnvironment = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR"}

// environment returns the session's whole environment: the allowed variables
// of this process, then extra, which wins.
func environment(extra []string) []string {
	env := []string{} // not nil, which would mean all of them to os/exec
	for _, name := range toolEnvironment {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return append(env, extra...)
}
