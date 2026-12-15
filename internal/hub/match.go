package hub

import (
	"fmt"
	"slices"

	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// MatchProject is the Config.Match of hubd: it returns why the task must not go
// to the runner, or "". Isolation, owners and projects come only from the trust
// that the Hub stored at registration, never from the runner's hello.
func MatchProject(spec runner.TaskSpec, r Runner) string {
	p := spec.Project
	needs := p.Runner
	if needs == nil {
		needs = &project.Runner{}
	}
	// Anything but an explicit host needs the stronger isolation.
	if needs.Isolation != project.RunnerIsolationHost && r.Trust.Isolation != project.RunnerIsolationSandbox {
		return "the project needs a runner registered as sandbox"
	}
	if len(r.Trust.Owners) > 0 && !slices.Contains(r.Trust.Owners, string(p.Owner)) {
		return "the runner is not registered for owner " + string(p.Owner)
	}
	if len(r.Trust.Projects) > 0 && !slices.Contains(r.Trust.Projects, string(p.Project)) {
		return "the runner is not registered for project " + string(p.Project)
	}
	for _, label := range needs.Labels {
		if !slices.Contains(r.Hello.Labels, label) {
			return "the runner does not have the label " + string(label)
		}
	}
	// What no runner does yet. A task must not run without what its project asks for.
	for _, missing := range []struct {
		field string
		used  bool
	}{
		{"runner.resources", needs.Resources != nil},
		{"hooks", len(p.Hooks) > 0},
		{"gates", len(p.Gates) > 0},
		{"secrets", len(p.Secrets) > 0},
		{"tools.mcp", p.Tools != nil && len(p.Tools.Mcp) > 0},
	} {
		if missing.used {
			return fmt.Sprintf("the project uses %s, which no runner supports yet", missing.field)
		}
	}
	return ""
}
