package hub_test

import (
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runner/sandbox"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

func TestMatchProject(t *testing.T) {
	sandbox, host := store.Trust{Isolation: project.RunnerIsolationSandbox}, store.Trust{Isolation: project.RunnerIsolationHost}
	needs := func(isolation project.RunnerIsolation, labels ...project.Label) func(*project.ProjectSpec) {
		return func(p *project.ProjectSpec) { p.Runner = &project.Runner{Isolation: isolation, Labels: labels} }
	}
	resources := func(cpus, memory *int) func(*project.ProjectSpec) {
		return func(p *project.ProjectSpec) {
			p.Runner = &project.Runner{Resources: &project.Resources{Cpus: cpus, MemoryMiB: memory}}
		}
	}
	const notSandbox = "the project needs a runner registered as sandbox"
	const noSteps = "a step of a delivery needs a runner that is registered as sandbox and started with -sandbox"
	pi := func(provider string) sidecar.Model {
		return sidecar.Model{Kind: sidecar.ModelKindPi, Provider: &provider, ID: new("m")}
	}
	models := map[string]sidecar.Model{
		"its vendor's program":        {Kind: sidecar.ModelKindClaude, ID: new("opus")},
		"another vendor's program":    {Kind: sidecar.ModelKindCodex, ID: new("gpt")},
		"a key that it has":           pi("deepseek"),
		"a key that it lacks":         pi("other"),
		"a sign-in of pi, no sandbox": pi("other"),
	}
	for name, tc := range map[string]struct {
		trust  store.Trust
		change func(*project.ProjectSpec)
		want   string
	}{
		"no runner block, sandbox":    {sandbox, nil, ""},
		"no runner block, host":       {host, nil, notSandbox},
		"empty runner block, host":    {host, needs(""), notSandbox},
		"sandbox project, sandbox":    {sandbox, needs("sandbox"), ""},
		"sandbox project, host":       {host, needs("sandbox"), notSandbox},
		"host project, host":          {host, needs("host"), ""},
		"host project, sandbox":       {sandbox, needs("host"), ""},
		"no trust":                    {store.Trust{}, nil, notSandbox},
		"its owner":                   {store.Trust{Isolation: "sandbox", Owners: []string{"other", "acme"}}, nil, ""},
		"another owner":               {store.Trust{Isolation: "sandbox", Owners: []string{"other"}}, nil, "the runner is not registered for owner acme"},
		"its project":                 {store.Trust{Isolation: "sandbox", Projects: []string{"web"}}, nil, ""},
		"another project":             {store.Trust{Isolation: "sandbox", Owners: []string{"acme"}, Projects: []string{"acme"}}, nil, "the runner is not registered for project web"},
		"labels that it has":          {sandbox, needs("sandbox", "gpu", "isolation:sandbox"), ""},
		"a label that it lacks":       {sandbox, needs("sandbox", "gpu", "os:plan9"), "no runner with labels gpu, os:plan9"},
		"a claimed label is no trust": {host, needs("sandbox", "isolation:sandbox"), notSandbox},
		"no resources":                {sandbox, resources(nil, nil), ""},
		"its free resources":          {sandbox, resources(new(3), new(1024)), ""},
		"more CPUs than free":         {sandbox, resources(new(4), nil), "no runner with free resources cpus: 4"},
		"more memory than free":       {sandbox, resources(new(1), new(1025)), "no runner with free resources cpus: 1, memoryMiB: 1025"},
		"hooks":                       {sandbox, func(p *project.ProjectSpec) { p.Hooks = []project.Hook{{}} }, "the project uses hooks, which no runner supports yet"},
		"gates": {sandbox, func(p *project.ProjectSpec) {
			p.Gates = []project.Gate{{Name: new("verify"), Run: new("make verify"), When: project.GateWhenDone}}
		}, ""},
		"a gate of a catalog": {sandbox, func(p *project.ProjectSpec) { p.Gates = []project.Gate{{Use: new("go-test")}} }, "the project uses gates with use, when: tool.after or maxAttempts, which no runner supports yet"},
		"a gate after a tool": {sandbox, func(p *project.ProjectSpec) {
			p.Gates = []project.Gate{{Name: new("a"), Run: new("b"), When: project.GateWhenToolAfter}}
		}, "the project uses gates with use, when: tool.after or maxAttempts, which no runner supports yet"},
		"a gate with attempts": {sandbox, func(p *project.ProjectSpec) {
			p.Gates = []project.Gate{{Name: new("a"), Run: new("b"), MaxAttempts: new(2)}}
		}, "the project uses gates with use, when: tool.after or maxAttempts, which no runner supports yet"},
		"secrets":                     {sandbox, func(p *project.ProjectSpec) { p.Secrets = []project.SecretName{"x"} }, "the project uses secrets, which no runner supports yet"},
		"mcp":                         {sandbox, func(p *project.ProjectSpec) { p.Tools = &project.Tools{Mcp: []string{"x"}} }, "the project uses tools.mcp, which no runner supports yet"},
		"a step of a delivery":        {sandbox, nil, ""},
		"a step without a sandbox":    {sandbox, nil, noSteps},
		"a step on a host":            {host, needs("host"), noSteps},
		"a sandbox block":             {sandbox, func(p *project.ProjectSpec) { p.Sandbox = &project.Sandbox{} }, ""},
		"a sandbox block, no sandbox": {sandbox, func(p *project.ProjectSpec) { p.Sandbox = &project.Sandbox{} }, "the project has a sandbox block, so it needs a runner started with -sandbox"},
		"its vendor's program":        {sandbox, nil, ""},
		"another vendor's program":    {sandbox, nil, "the model needs a runner with the label runtime:codex"},
		"a key that it has":           {sandbox, nil, ""},
		"a key that it lacks":         {sandbox, nil, "the model needs a runner with the label provider:other"},
		"a sign-in of pi, no sandbox": {sandbox, nil, ""},
		"no tools":                    {sandbox, func(p *project.ProjectSpec) { p.Tools = &project.Tools{} }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := spec("acme", "web")
			labels := []project.Label{hub.LabelSandbox, "isolation:sandbox", "gpu", "runtime:claude", "provider:deepseek"}
			if name == "a sign-in of pi, no sandbox" || name == "a step without a sandbox" || name == "a sandbox block, no sandbox" {
				labels = labels[1:]
			}
			if strings.HasPrefix(name, "a step") {
				s.Step = &runner.Step{Kind: runner.StepKindCode}
			}
			if tc.change != nil {
				tc.change(&s.Project)
			}
			if model, ok := models[name]; ok {
				s.Model = model
			}
			r := hub.Runner{Name: "box", Trust: tc.trust, Hello: runner.Hello{Labels: labels,
				Facts: runner.Facts{Cpus: 4, MemoryMiB: 2048}}, Reserved: store.Resources{CPUs: 1, MemoryMiB: 1024}}
			if got := hub.MatchProject(s, r).Reason; got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A runner from before the step refine could not read its lease, so it gets none.
func TestRefineNeedsARunnerThatKnowsIt(t *testing.T) {
	s := spec("acme", "web")
	s.Step = &runner.Step{Kind: runner.StepKindRefine}
	r := hub.Runner{Trust: store.Trust{Isolation: project.RunnerIsolationSandbox}, Hello: runner.Hello{Labels: []project.Label{hub.LabelSandbox}}}
	if got := hub.MatchProject(s, r).Reason; got != "no runner that can refine an issue, so one needs an update" {
		t.Errorf("%q", got)
	}
	if r.Hello.Labels = append(r.Hello.Labels, sandbox.LabelRefine); hub.MatchProject(s, r).Reason != "" {
		t.Error("a runner that knows it gets none either")
	}
}

// The same for the step look.
func TestALookNeedsARunnerThatKnowsIt(t *testing.T) {
	s := spec("acme", "web")
	s.Step = &runner.Step{Kind: runner.StepKindLook}
	r := hub.Runner{Trust: store.Trust{Isolation: project.RunnerIsolationSandbox}, Hello: runner.Hello{Labels: []project.Label{hub.LabelSandbox, hub.LabelRefine}}}
	if got := hub.MatchProject(s, r).Reason; got != "no runner that can look for ideas, so one needs an update" {
		t.Errorf("%q", got)
	}
	if r.Hello.Labels = append(r.Hello.Labels, sandbox.LabelLook); hub.MatchProject(s, r).Reason != "" {
		t.Error("a runner that knows it gets none either")
	}
}

func matched(cfg *hub.Config) { cfg.Match = hub.MatchProject }

// A host runner that claims to be a sandbox and to have everything gets no
// offer, and the task says why it waits. The registered sandbox then gets it.
func TestHostRunnerGetsNoSandboxProject(t *testing.T) {
	f := start(t, hub.Limits{}, matched)
	m := f.register("box", 8, store.Trust{Isolation: project.RunnerIsolationHost})
	m.labels = []project.Label{"sandbox", "isolation:sandbox", "tool:podman"}
	m.facts.Cpus, m.facts.MemoryMiB = 1024, 1<<40
	m.connect()
	s := spec("acme", "web")
	s.Project.Runner = &project.Runner{Isolation: project.RunnerIsolationSandbox, Labels: []project.Label{"tool:podman"}, Resources: &project.Resources{Cpus: new(1)}}
	task := f.create(s)
	f.untilState(task, events.TaskStateQueued, "the project needs a runner registered as sandbox")
	m.quiet()
	n := f.register("sandbox", 1, store.Trust{})
	n.labels = []project.Label{"tool:podman"}
	n.connect()
	n.accept(task)
	m.quiet()
}

// A task waits for a runner that has all labels of its project, says so, and
// starts when one connects.
func TestTaskWaitsForItsLabels(t *testing.T) {
	f := start(t, hub.Limits{}, matched)
	m := f.connected("a", 1)
	s := spec("acme", "web")
	s.Project.Runner = &project.Runner{Labels: []project.Label{"tool:podman"}}
	task := f.create(s)
	f.untilState(task, events.TaskStateQueued, "no runner with labels tool:podman")
	m.quiet()
	n := f.register("b", 1, store.Trust{})
	n.labels = []project.Label{"gpu", "tool:podman"}
	n.connect()
	n.accept(task)
	m.quiet()
	f.wantStates(task, "queued", "queued (no runner with labels tool:podman)", "leased", "running")
}

// The task shows what the closest runner lacks, also when the first one by name
// fails an earlier check.
func TestReasonComesFromTheClosestRunner(t *testing.T) {
	f := start(t, hub.Limits{}, matched)
	f.register("a", 1, store.Trust{Isolation: project.RunnerIsolationHost}).connect()
	f.connected("b", 1)
	f.register("c", 1, store.Trust{Owners: []string{"other"}}).connect()
	s := spec("acme", "web")
	s.Project.Runner = &project.Runner{Labels: []project.Label{"gpu", "os:plan9"}}
	f.untilState(f.create(s), events.TaskStateQueued, "no runner with labels gpu, os:plan9")
}

// The tasks on a runner keep what their projects asked for until they end.
func TestTasksReserveResources(t *testing.T) {
	f := start(t, hub.Limits{}, matched)
	m := f.register("a", 4, store.Trust{})
	m.facts.Cpus, m.facts.MemoryMiB = 4, 4096
	m.connect()
	s := spec("acme", "web")
	s.Project.Runner = &project.Runner{Resources: &project.Resources{Cpus: new(2), MemoryMiB: new(1024)}}
	first := m.accept(f.create(s))
	m.accept(f.create(s))
	third := f.create(s)
	f.untilState(third, events.TaskStateQueued, "no runner with free resources cpus: 2, memoryMiB: 1024")
	m.accept(f.create(spec("acme", "api"))) // it asks for nothing
	m.finish(first.LeaseID, "")
	m.accept(third)
}
