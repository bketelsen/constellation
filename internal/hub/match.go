package hub

import (
	"fmt"
	"slices"
	"strings"

	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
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
	stepSandbox
	stepModel
	stepLabels
	stepResources
	stepUnsupported
	stepRejected // the runner fits, and refused the task
)

// LabelSandbox is the label of a runner that puts each task in a sandbox and knows the
// steps of a delivery. The runner's flag -sandbox sets it, see sandbox.Label.
const LabelSandbox = "sandbox"

// LabelRefine is the label of a runner with -sandbox that also knows the step refine. One from before
// that could not read the lease.
const LabelRefine = "step:refine"

// LabelLook is the same for the step look.
const LabelLook = "step:look"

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
	// Whatever the project allows for its other tasks: a step works on what others wrote,
	// and its runner gets access to the repository.
	boxed := slices.Contains(r.Hello.Labels, LabelSandbox)
	if spec.Step != nil && (r.Trust.Isolation != project.RunnerIsolationSandbox || !boxed) {
		return Refusal{"a step of a delivery needs a runner that is registered as sandbox and started with -sandbox", stepSandbox}
	}
	if spec.Step != nil && spec.Step.Kind == runner.StepKindRefine && !slices.Contains(r.Hello.Labels, LabelRefine) {
		return Refusal{"no runner that can refine an issue, so one needs an update", stepSandbox}
	}
	if spec.Step != nil && spec.Step.Kind == runner.StepKindLook && !slices.Contains(r.Hello.Labels, LabelLook) {
		return Refusal{"no runner that can look for ideas, so one needs an update", stepSandbox}
	}
	// Another runner would ignore this part, and an older one stops at it.
	if p.Sandbox != nil && !boxed {
		return Refusal{"the project has a sandbox block, so it needs a runner started with -sandbox", stepSandbox}
	}
	if want := modelLabel(spec.Model, boxed); want != "" && !slices.Contains(r.Hello.Labels, project.Label(want)) {
		return Refusal{"the model needs a runner with the label " + want, stepModel}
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
	// What no runner does yet. A task must not run without what its project asks for.
	for _, missing := range []struct {
		field string
		used  bool
	}{
		{"hooks", len(p.Hooks) > 0},
		{"gates with use, when: tool.after or maxAttempts", slices.ContainsFunc(p.Gates, func(g project.Gate) bool {
			return g.Run == nil || g.When == project.GateWhenToolAfter || g.MaxAttempts != nil
		})},
		{"secrets", len(p.Secrets) > 0},
		{"tools.mcp", p.Tools != nil && len(p.Tools.Mcp) > 0},
	} {
		if missing.used {
			return Refusal{fmt.Sprintf("the project uses %s, which no runner supports yet", missing.field), stepUnsupported}
		}
	}
	return Refusal{}
}

// modelLabel is the label of a runner that can use a model. Without a sandbox, pi can have a
// sign-in of its own on the machine, which the runner does not know about.
func modelLabel(m sidecar.Model, boxed bool) string {
	switch {
	case m.Kind == sidecar.ModelKindClaude, m.Kind == sidecar.ModelKindCodex:
		return "runtime:" + string(m.Kind)
	case m.Kind == sidecar.ModelKindPi && boxed && m.Provider != nil:
		return "provider:" + *m.Provider
	}
	return ""
}

func join(labels []project.Label) string {
	names := make([]string, len(labels))
	for i, l := range labels {
		names[i] = string(l)
	}
	return strings.Join(names, ", ")
}
