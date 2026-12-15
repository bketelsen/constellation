package hub

import (
	"fmt"
	"slices"
	"strings"

	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// Refusal says why a task must not run on a runner. The zero value is none.
type Refusal struct {
	Reason string
	// Step is how far the runner came through the checks. When no runner fits,
	// the task shows the reason of the one that came furthest, because a runner
	// that failed an earlier check says nothing about the others.
	Step int
}

// The checks of MatchProject, in order.
const (
	stepIsolation = iota
	stepOwner
	stepProject
	stepLabels
	stepResources
	stepUnsupported
	stepRejected // the runner fits, and refused the task
)

// MatchProject is the Config.Match of hubd: the lease requirement of the
// project's spec (design section 10.2). Isolation, owners and projects come only
// from the trust that the Hub stored at registration, never from the runner's
// hello. Labels and resources are what the hello says.
func MatchProject(spec runner.TaskSpec, r Runner) Refusal {
	p := spec.Project
	needs := p.Runner
	if needs == nil {
		needs = &project.Runner{}
	}
	// Anything but an explicit host needs the stronger isolation.
	if needs.Isolation != project.RunnerIsolationHost && r.Trust.Isolation != project.RunnerIsolationSandbox {
		return Refusal{"the project needs a runner registered as sandbox", stepIsolation}
	}
	if len(r.Trust.Owners) > 0 && !slices.Contains(r.Trust.Owners, string(p.Owner)) {
		return Refusal{"the runner is not registered for owner " + string(p.Owner), stepOwner}
	}
	if len(r.Trust.Projects) > 0 && !slices.Contains(r.Trust.Projects, string(p.Project)) {
		return Refusal{"the runner is not registered for project " + string(p.Project), stepProject}
	}
	for _, label := range needs.Labels {
		if !slices.Contains(r.Hello.Labels, label) {
			return Refusal{"no runner with labels " + join(needs.Labels), stepLabels}
		}
	}
	if res := needs.Resources; res != nil {
		var want []string
		fits := true
		for _, need := range []struct {
			least    *int
			has, use int
			text     string
		}{
			{res.Cpus, r.Hello.Facts.Cpus, r.Reserved.CPUs, "cpus: %d"},
			{res.MemoryMiB, r.Hello.Facts.MemoryMiB, r.Reserved.MemoryMiB, "memoryMiB: %d"},
		} {
			if need.least != nil {
				want = append(want, fmt.Sprintf(need.text, *need.least))
				fits = fits && *need.least <= need.has-need.use
			}
		}
		if !fits {
			return Refusal{"no runner with free resources " + strings.Join(want, ", "), stepResources}
		}
	}
	if spec.Step != nil {
		return Refusal{"the task is a step of a delivery, which no runner supports yet", stepUnsupported}
	}
	// What no runner does yet. A task must not run without what its project asks for.
	for _, missing := range []struct {
		field string
		used  bool
	}{
		{"hooks", len(p.Hooks) > 0},
		{"gates", len(p.Gates) > 0},
		{"secrets", len(p.Secrets) > 0},
		{"tools.mcp", p.Tools != nil && len(p.Tools.Mcp) > 0},
	} {
		if missing.used {
			return Refusal{fmt.Sprintf("the project uses %s, which no runner supports yet", missing.field), stepUnsupported}
		}
	}
	return Refusal{}
}

func join(labels []project.Label) string {
	names := make([]string, len(labels))
	for i, l := range labels {
		names[i] = string(l)
	}
	return strings.Join(names, ", ")
}
