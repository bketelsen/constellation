// Package hub is the core of the Hub: it leases queued tasks to connected
// runners within the slot limits, takes their events and results, and streams
// the event log to clients. internal/hub/store keeps all state, so a restarted
// Hub goes on where it stopped.
package hub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/logbuf"
	"github.com/bketelsen/constellation/internal/hub/push"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/hub/webapp"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// Runner is a connected runner, as Match sees it: Trust is from the Hub's
// registration, Hello is what the runner says about itself, and Reserved is what
// the tasks that it has now asked for.
type Runner struct {
	Name     string
	Trust    store.Trust
	Hello    runner.Hello
	Reserved store.Resources
}

// Config configures a Hub.
type Config struct {
	Store  *store.Store
	Clock  clock.Clock
	Logger *slog.Logger
	Limits Limits
	// Version is the version of hubd, which the web app shows in its footer.
	Version string
	// Match says why a task must not run on a runner, without a reason when it
	// may. It decides on trust, so there is no default.
	Match func(runner.TaskSpec, Runner) Refusal
	// Heartbeat is the time between a runner's heartbeats, 5 s by default. A
	// lease ends after three times that without one.
	Heartbeat time.Duration
	// MaxAttempts is the number of leases that a task may lose, 3 by default.
	MaxAttempts int
	// GitAccess gives access to a repository at GitHub, owner/name, to read it or also
	// to push to it. It is nil for a Hub without deliveries. It can be set until Handler
	// is served.
	GitAccess func(ctx context.Context, repo string, push bool) (runner.GitAccess, error)
	// ChiefAccess is the same for the chief, nil and settable like GitAccess. What it gives to push is only for the Hub.
	ChiefAccess func(ctx context.Context, repo string, push bool) (runner.GitAccess, error)
	// Deliveries moves the deliveries, nil and settable like GitAccess.
	Deliveries Deliveries
	// Issues shows and starts issues, nil and settable like GitAccess.
	Issues Issues
	// Pulls has the open pull requests, nil and settable like GitAccess.
	Pulls Pulls
	// Chief is the model of Claude Code that answers the owner's questions, "" for a Hub without a
	// chief and settable like GitAccess.
	Chief string
	// Chat is the socket of the chief's service, "" for a Hub without one and settable like GitAccess (ADR-0035).
	Chat string
	// Push is the channel for notifications to browsers, nil and settable like GitAccess.
	Push *push.Channel
	// Merges has the merge rules, nil and settable like GitAccess.
	Merges Merges
	// Stewards changes the stewards, nil and settable like GitAccess.
	Stewards Stewards
	// Looks lets stewards look at their repositories, nil and settable like GitAccess.
	Looks Looks
	// Logs has the newest lines that the Hub logged, for GET /v1/logs. Nil: the Hub keeps none.
	Logs *logbuf.Buffer
	// Browsers says in which ways a browser may come, settable like GitAccess.
	Browsers Browsers
}

// Deliveries is what a client can ask of the engine, see delivery.Engine.
type Deliveries interface {
	Retry(ctx context.Context, id, note, changeID string) (store.Delivery, error)
	RetryShown(ctx context.Context, id, note, changeID string, shown time.Time) (store.Delivery, error)
	RetryByClient(ctx context.Context, id, note, changeID string) (store.Delivery, error)
	RetryByChief(ctx context.Context, id, note, changeID string) (store.Delivery, error)
	Reopen(ctx context.Context, id, note, changeID string) (store.Delivery, error)
	ReopenByClient(ctx context.Context, id, note, changeID string) (store.Delivery, error)
	ReopenByChief(ctx context.Context, id, note, changeID string) (store.Delivery, error)
	Cancel(ctx context.Context, id, changeID string) (store.Delivery, error)
	First(ctx context.Context, id, changeID string) (store.Delivery, error)
}

// Issues is what a paired browser can ask about issues, see delivery.Desk.
type Issues interface {
	Issues(ctx context.Context) ([]delivery.ProjectIssues, error)
	Issue(ctx context.Context, project string, number int) (repo string, issue delivery.OpenIssue, err error)
	Start(ctx context.Context, s delivery.Start) (store.Delivery, error)
	Open(ctx context.Context, n delivery.NewIssue) (store.Delivery, error)
	Pick(ctx context.Context, p delivery.Pick) (store.Delivery, error)
	Refine(ctx context.Context, s delivery.Start) (id string, err error)
	Answer(ctx context.Context, id string, rounds int, note, changeID string) error
	Update(ctx context.Context, u delivery.Update) error
	End(ctx context.Context, id, changeID string) error
}

// Pulls is what the home page shows of pull requests, see delivery.PullWatch.
type Pulls interface {
	Latest() []delivery.RepoPulls
}

// Merges is what a paired browser can ask about merge rules, see delivery.Engine.
type Merges interface {
	MergeRules(ctx context.Context) ([]delivery.Rule, error)
	SetMergeRule(ctx context.Context, repo, base, upTo string, seen int64, browser, changeID string) error
	Look(ctx context.Context, repo string, number int) (delivery.Candidate, error)
	MergeTapped(ctx context.Context, repo string, number int, base, commit, title string) error
}

// Stewards is what a paired browser and the chief can ask about stewards, see delivery.Engine.
type Stewards interface {
	SaveSteward(ctx context.Context, name string, join, leave []string, author, changeID string) error
	FreeProjects(ctx context.Context) ([]string, error)
	StewardRepos(ctx context.Context, s store.Steward) ([]delivery.StewardRepo, error)
}

// Looks is what a paired browser and the chief can ask about looks, see delivery.Looks.
type Looks interface {
	Ask(ctx context.Context, steward, by, changeID string) error
}

// Hub runs tasks on runners. Create it with New, serve Handler and call Run.
type Hub struct {
	Config
	ttl  time.Duration
	wake chan struct{}
	app  webapp.App

	chief chiefRunners

	// offerMu orders task.cancel and lease.offer messages, so a cancellation
	// cannot pass a resend between its store snapshot and its send.
	offerMu sync.Mutex
	// tapping keeps what a tap does and its record in one piece.
	tapping sync.Mutex

	mu     sync.Mutex
	limits Limits
	conns  map[string]*conn // by runner id, nil once Run has ended
}

// maxHeartbeat keeps the lease time within the schema's hour.
const maxHeartbeat = 20 * time.Minute

// New checks the configuration and returns a Hub. It gives every lease one new
// lease time, because no heartbeat could reach the Hub while it was down. It
// does so before there is a Handler, so no runner that comes back is told that
// its lease is lost.
func New(ctx context.Context, cfg Config) (*Hub, error) {
	if cfg.Store == nil || cfg.Clock == nil || cfg.Logger == nil || cfg.Match == nil {
		return nil, errors.New("hub: Store, Clock, Logger and Match are required")
	}
	if cfg.Heartbeat == 0 {
		cfg.Heartbeat = 5 * time.Second
	}
	if cfg.Heartbeat < time.Millisecond || cfg.Heartbeat > maxHeartbeat {
		return nil, fmt.Errorf("hub: Heartbeat %s is not between 1ms and %s", cfg.Heartbeat, maxHeartbeat)
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = 3
	}
	if err := cfg.Store.Lock(); err != nil {
		return nil, err
	}
	ttl := 3 * cfg.Heartbeat
	if err := cfg.Store.ExtendLeases(ctx, cfg.Clock.Now().Add(ttl)); err != nil {
		return nil, errors.Join(err, cfg.Store.Unlock())
	}
	if err := cfg.Store.ExtendChief(ctx); err != nil {
		return nil, errors.Join(err, cfg.Store.Unlock())
	}
	return &Hub{Config: cfg, ttl: ttl, wake: make(chan struct{}, 1), app: webapp.New(cfg.Version), limits: cfg.Limits, conns: map[string]*conn{}}, nil
}

// Handler serves to runners their connection and the access to repositories, and to clients the event stream, the
// snapshot, the projects, the creation of tasks and the deliveries. A browser gets the web app.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	h.routes(mux)
	return mux
}

// routes registers each endpoint with the guard that says who may use it.
func (h *Hub) routes(mux interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}) {
	mux.HandleFunc("GET "+runnerproto.Path, h.guard(auth.Runner, h.serveRunner))
	mux.HandleFunc("POST "+runnerproto.GitAccessPath, h.guard(auth.Runner, h.serveGitAccess))
	mux.HandleFunc("POST "+runnerproto.ChiefPath+"/next", h.guardChiefRunner(h.serveChiefNext))
	mux.HandleFunc("POST "+runnerproto.ChiefPath+"/{run}/progress", h.guardChiefRunner(h.serveChiefProgress))
	mux.HandleFunc("POST "+runnerproto.ChiefPath+"/{run}/done", h.guardChiefRunner(h.serveChiefDone))
	mux.HandleFunc("POST "+runnerproto.ChiefPath+"/{run}/tool", h.guardChiefRunner(h.serveChiefTool))
	mux.HandleFunc("POST /v1/session", h.servePair)
	mux.HandleFunc("GET /v1/events", h.guardOwner(h.serveEvents, auth.Chief))
	mux.HandleFunc("GET /v1/logs", h.guardOwner(h.serveLogs, auth.Chief))
	mux.HandleFunc("GET /v1/snapshot", h.guard(auth.Client, h.serveSnapshot))
	mux.HandleFunc("POST /v1/tasks", h.guard(auth.Client, h.serveNewTask))
	mux.HandleFunc("GET /v1/tasks", h.guard(auth.Client, h.serveTasks))
	mux.HandleFunc("POST /v1/tasks/{task}/cancel", h.guard(auth.Client, h.serveCancelTask))
	mux.HandleFunc("POST /v1/projects", h.guard(auth.Client, h.serveApplyProject, auth.Chief))
	mux.HandleFunc("GET /v1/projects/{project}", h.guard(auth.Client, h.serveProject, auth.Chief))
	mux.HandleFunc("GET /v1/project-proposals/{proposal}", h.guardOwner(h.serveProposal, auth.Chief))
	mux.HandleFunc("POST /v1/project-proposals/{proposal}/approve", h.guardBrowser(h.serveApprove))
	mux.HandleFunc("POST /v1/project-proposals/{proposal}/reject", h.guardBrowser(h.serveReject))
	mux.HandleFunc("GET /v1/deliveries", h.guardOwner(h.serveDeliveries, auth.Chief))
	mux.HandleFunc("GET /v1/deliveries/{delivery}", h.guardOwner(h.serveDelivery, auth.Chief))
	mux.HandleFunc("POST /v1/deliveries/{delivery}/retry", h.guardOwner(h.serveRetry, auth.Chief))
	mux.HandleFunc("POST /v1/deliveries/{delivery}/reopen", h.guardOwner(h.serveReopen, auth.Chief))
	mux.HandleFunc("POST /v1/deliveries/{delivery}/cancel", h.guardOwner(h.serveCancel, auth.Chief))
	mux.HandleFunc("POST /v1/deliveries/{delivery}/first", h.guardOwner(h.serveFirst, auth.Chief))
	mux.HandleFunc("GET /v1/issues", h.guardIssues(h.serveIssues, auth.Chief))
	mux.HandleFunc("POST /v1/issues/{project}", h.guardIssues(h.serveNewIssue, auth.Chief))
	mux.HandleFunc("GET /v1/issues/{project}/{issue}", h.guardIssues(h.serveIssue, auth.Chief))
	mux.HandleFunc("POST /v1/issues/{project}/{issue}/start", h.guardIssues(h.serveStart, auth.Chief))
	mux.HandleFunc("POST /v1/issues/{project}/{issue}/refine", h.guardIssues(h.serveRefine, auth.Chief))
	mux.HandleFunc("GET /v1/refinements/{refinement}", h.guardIssues(h.serveRefinement, auth.Chief))
	mux.HandleFunc("POST /v1/refinements/{refinement}/answer", h.guardIssues(h.serveAnswer, auth.Chief))
	mux.HandleFunc("POST /v1/refinements/{refinement}/update", h.guardIssues(h.serveUpdate, auth.Chief))
	mux.HandleFunc("POST /v1/refinements/{refinement}/end", h.guardIssues(h.serveEnd, auth.Chief))
	mux.HandleFunc("GET /v1/drain", h.guard(auth.Client, h.serveDrain, auth.Updater, auth.Chief))
	mux.HandleFunc("POST /v1/drain", h.guard(auth.Client, h.serveStartDrain, auth.Updater, auth.Chief))
	mux.HandleFunc("DELETE /v1/drain", h.guard(auth.Client, h.serveEndDrain, auth.Updater, auth.Chief))
	mux.HandleFunc("GET /v1/runners", h.guard(auth.Client, h.serveRunners, auth.Updater, auth.Chief))
	mux.HandleFunc("GET /v1/home", h.guardOwner(h.serveHome, auth.Chief))
	mux.HandleFunc("GET /v1/chief", h.guardChief(h.serveChief))
	mux.HandleFunc("POST /v1/chief/turns", h.guardChief(h.serveAskChief))
	mux.HandleFunc("POST /v1/chief/turns/{turn}/stop", h.guardChief(h.serveStopChief))
	mux.HandleFunc("POST /v1/chief/turns/{turn}/old-order", h.guardChief(h.serveOldOrder))
	mux.HandleFunc("GET /v1/chat", h.guardChat(h.serveChat))
	mux.HandleFunc("POST /v1/chat/model", h.guardChat(h.serveToChat))
	mux.HandleFunc("GET /v1/chat/{conversation}/events", h.guardChat(h.serveChatEvents))
	mux.HandleFunc("POST /v1/chat/{conversation}/messages", h.guardChat(h.serveToChat))
	mux.HandleFunc("POST /v1/chat/{conversation}/stop", h.guardChat(h.serveToChat))
	mux.HandleFunc("POST /v1/github/{owner}/{repo}/access", h.guard(auth.Chief, h.serveChiefAccess))
	mux.HandleFunc("GET /v1/git/{owner}/{repo}/info/refs", h.gitPassword(h.guard(auth.Chief, h.serveChiefPush)))
	mux.HandleFunc("POST /v1/git/{owner}/{repo}/git-receive-pack", h.gitPassword(h.guard(auth.Chief, h.serveChiefPush)))
	mux.HandleFunc("GET /v1/push", h.guardBrowser(h.servePush))
	mux.HandleFunc("POST /v1/push", h.guardBrowser(h.serveSubscribe))
	mux.HandleFunc("DELETE /v1/push", h.guardBrowser(h.serveUnsubscribe))
	mux.HandleFunc("GET /v1/merge-rules", h.guardMerges(h.serveMergeRules, auth.Chief))
	mux.HandleFunc("POST /v1/merge-rules", h.guardMerges(h.serveSetMergeRule))
	mux.HandleFunc("GET /v1/stewards", h.guardStewards(h.serveStewards, auth.Chief))
	mux.HandleFunc("GET /v1/stewards/{steward}", h.guardStewards(h.serveSteward, auth.Chief))
	mux.HandleFunc("POST /v1/stewards/{steward}", h.guardStewards(h.serveSaveSteward, auth.Chief))
	mux.HandleFunc("POST /v1/stewards/{steward}/notebook", h.guardStewards(h.serveSaveNotebook))   // it shapes each later plan, so only the owner writes it
	mux.HandleFunc("POST /v1/stewards/{steward}/lines/{line}", h.guardStewards(h.serveDecideLine)) // as the notebook
	mux.HandleFunc("POST /v1/stewards/{steward}/look", h.guardStewards(h.serveLook, auth.Chief))
	mux.HandleFunc("GET /v1/ideas", h.guardStewards(h.serveIdeas, auth.Chief))
	mux.HandleFunc("GET /v1/ideas/{idea}", h.guardStewards(h.serveIdea, auth.Chief))
	mux.HandleFunc("POST /v1/ideas/{idea}", h.guardStewards(h.serveChangeIdea, auth.Chief))
	mux.HandleFunc("POST /v1/ideas/{idea}/pick", h.guardStewards(h.servePickIdea, auth.Chief))
	mux.HandleFunc("GET /v1/taps", h.guardMerges(h.serveTaps, auth.Chief))
	mux.HandleFunc("POST /v1/taps", h.guard(auth.Chief, h.serveNewTap))
	mux.HandleFunc("GET /v1/taps/{tap}", h.guardMerges(h.serveTap, auth.Chief))
	mux.HandleFunc("POST /v1/taps/{tap}/approve", h.guardMerges(h.serveTapDone))
	mux.HandleFunc("POST /v1/taps/{tap}/reject", h.guardMerges(h.serveTapRejected))
	mux.HandleFunc("GET /{$}", h.servePage)
	mux.HandleFunc("GET /app/{file}", h.servePage)
}

// CreateTask queues a task.
func (h *Hub) CreateTask(ctx context.Context, n api.NewTask, p store.Priority) (store.Task, error) {
	t, err := h.Store.CreateTask(ctx, n, p)
	h.poke()
	return t, err
}

// ApplyProject saves a project's spec, or stores it as a proposal; see Store.ApplyProject.
// A queued task may now fit a runner, or no longer.
func (h *Hub) ApplyProject(ctx context.Context, spec project.ProjectSpec, author, reason string) (api.ProjectVersion, bool, error) {
	v, created, err := h.Store.ApplyProject(ctx, spec, author, reason)
	h.poke()
	return v, created, err
}

// CancelTask ends a queued task, or tells the runner that holds it to stop. The
// task then ends when the runner confirms or its lease runs out.
func (h *Hub) CancelTask(ctx context.Context, id string) error {
	h.offerMu.Lock()
	defer h.offerMu.Unlock()
	runnerID, leaseID, err := h.Store.Cancel(ctx, id)
	if err != nil {
		return err
	}
	if c := h.conn(runnerID); c != nil {
		c.offer(runner.TaskCancel{LeaseID: events.Ulid(leaseID)}) // if this fails, the next heartbeat says it again
	}
	h.poke()
	return nil
}

// SetLimits changes the slot limits. Running tasks keep their slots.
func (h *Hub) SetLimits(l Limits) {
	h.mu.Lock()
	h.limits = l
	h.mu.Unlock()
	h.poke()
}

// Wake asks for a scheduler pass, after a task was stored without CreateTask.
func (h *Hub) Wake() { h.poke() }

// poke asks for a scheduler pass.
func (h *Hub) poke() {
	select {
	case h.wake <- struct{}{}:
	default: // one is due already
	}
}

func (h *Hub) conn(runnerID string) *conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[runnerID]
}
