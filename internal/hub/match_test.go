package hub_test

import (
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

func TestMatchProject(t *testing.T) {
	sandbox, host := store.Trust{Isolation: project.RunnerIsolationSandbox}, store.Trust{Isolation: project.RunnerIsolationHost}
	needs := func(isolation project.RunnerIsolation, labels ...project.Label) func(*project.ProjectSpec) {
		return func(p *project.ProjectSpec) { p.Runner = &project.Runner{Isolation: isolation, Labels: labels} }
	}
	const notSandbox = "the project needs a runner registered as sandbox"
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
		"a label that it lacks":       {sandbox, needs("sandbox", "gpu", "os:plan9"), "the runner does not have the label os:plan9"},
		"a claimed label is no trust": {host, needs("sandbox", "isolation:sandbox"), notSandbox},
		"resources": {sandbox, func(p *project.ProjectSpec) { p.Runner = &project.Runner{Resources: &project.Resources{}} },
			"the project uses runner.resources, which no runner supports yet"},
		"hooks":    {sandbox, func(p *project.ProjectSpec) { p.Hooks = []project.Hook{{}} }, "the project uses hooks, which no runner supports yet"},
		"gates":    {sandbox, func(p *project.ProjectSpec) { p.Gates = []project.Gate{{}} }, "the project uses gates, which no runner supports yet"},
		"secrets":  {sandbox, func(p *project.ProjectSpec) { p.Secrets = []project.SecretName{"x"} }, "the project uses secrets, which no runner supports yet"},
		"mcp":      {sandbox, func(p *project.ProjectSpec) { p.Tools = &project.Tools{Mcp: []string{"x"}} }, "the project uses tools.mcp, which no runner supports yet"},
		"no tools": {sandbox, func(p *project.ProjectSpec) { p.Tools = &project.Tools{} }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := spec("acme", "web")
			if tc.change != nil {
				tc.change(&s.Project)
			}
			r := hub.Runner{Name: "box", Trust: tc.trust, Hello: runner.Hello{Labels: []project.Label{"sandbox", "isolation:sandbox", "gpu"}}}
			if got := hub.MatchProject(s, r); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A host runner that claims to be a sandbox gets no offer, and the task says
// why it waits. The registered sandbox then gets it.
func TestHostRunnerGetsNoSandboxProject(t *testing.T) {
	f := start(t, hub.Limits{}, func(cfg *hub.Config) { cfg.Match = hub.MatchProject })
	m := f.register("box", 1, store.Trust{Isolation: project.RunnerIsolationHost})
	m.connect()
	task := f.create(spec("acme", "web"))
	f.untilState(task, events.TaskStateQueued, "the project needs a runner registered as sandbox")
	m.quiet()
	f.connected("sandbox", 1).accept(task)
	m.quiet()
}
