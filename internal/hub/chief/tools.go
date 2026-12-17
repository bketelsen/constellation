package chief

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

const (
	// MaxCalls is how many calls one run has.
	MaxCalls = 20
	// maxResult and maxPart are in characters, of the result of a call and of one text of others in it.
	maxResult = 40_000
	maxPart   = 8_000
	// maxOrder is how many deliveries one call puts first, and maxNote as in RetryDelivery.
	maxOrder = 10
	maxNote  = 10_000
	// maxTitle is GitHub's, and maxText keeps an issue as short as one that agents can work with.
	maxTitle = 256
	maxText  = 20_000
)

// Records is what the tools read. Nothing in it changes anything.
type Records interface {
	// Home is what the home page shows, as in the brief.
	Home(ctx context.Context) (api.Home, error)
	// Deliveries are the open ones and the last that have ended.
	Deliveries(ctx context.Context) ([]api.DeliverySummary, error)
	Delivery(ctx context.Context, id string) (api.Delivery, error)
	// Issues are the open ones of all projects, as GitHub has them now.
	Issues(ctx context.Context) (api.IssueList, error)
	Issue(ctx context.Context, project string, number int) (api.Issue, error)
	// Projects also returns a text for each project that cannot be read.
	Projects(ctx context.Context) (all []api.ProjectVersion, unreadable []string, err error)
}

// Hub is what the tools have. Order is the one thing in it that changes something.
type Hub interface {
	Records
	// Order puts these deliveries before all others, in this order. It returns false when they come first already.
	Order(ctx context.Context, deliveries []string) (changed bool, err error)
}

// Offer is a change that a tool has prepared. Nothing makes it but the tap of the owner.
type Offer struct {
	Kind api.ChiefOfferKind
	// Project and Number are those of the issue to start. A new one has no number yet, but the repository, and the
	// words of the chief.
	Project           string
	Number            int
	Repo, Title, Text string
	// Delivery is the one to cancel or to let go on, and Since when it had last changed.
	Delivery, Note string
	Since          time.Time
}

// Result is what a call returns: the text for the model, the references that the text has, and what it has prepared.
type Result struct {
	Text  string
	Refs  []string
	Offer *Offer
}

// Problem is an error that the model gets to read, such as about a delivery that is not there.
type Problem string

func (p Problem) Error() string { return string(p) }

// said is a text that the Hub did not write.
type said struct {
	From string `json:"from"`
	Text string `json:"text"`
}

func says(from string, text *string) *said {
	if text == nil || *text == "" {
		return nil
	}
	return &said{from, clip(*text, maxPart)}
}

// clip keeps a text within so many characters, and marks one that was longer.
func clip(text string, most int) string {
	if runes := []rune(text); len(runes) > most {
		return string(runes[:most]) + "\n[cut here, because the text is longer]"
	}
	return text
}

type tool struct {
	name, about string
	// takes are the arguments: the name, the type and what it is. A name that ends with ? can be left out. The type
	// list is one of texts.
	takes [][3]string
	run   func(ctx context.Context, h Hub, a arguments, refs *given) (any, error)
}

// tools are all that the chief has. A test calls each, and compares all that the Hub has stored.
var tools = []tool{
	{"deliveries", "The open deliveries and the last 50 of all projects that have ended, with where each is and why. The records of the message have the open ones and the last 10 already.",
		[][3]string{{"project?", "string", "only those of this project"}}, deliveries},
	{"delivery", "All about one delivery: the issue as it was approved, the plan, open findings, the result of each check and review with its findings, the notes of the reviewers, the tasks with their time and tokens, and what a merge rule did. Use it for why something stopped or failed, and for what was done.",
		[][3]string{{"delivery", "string", "its ref or its id"}}, delivery},
	{"issues", "The open issues at GitHub, without their texts.",
		[][3]string{{"project?", "string", "only those of this project"}}, issues},
	{"issue", "One open issue at GitHub with its text.",
		[][3]string{{"project", "string", "the name of the project"}, {"number", "integer", "the number of the issue"}}, issue},
	{"pulls", "All open pull requests that no delivery has. The records of the message have the first 10 already.",
		nil, pulls},
	{"projects", "The projects that the Hub knows, or with a name all settings of one: its repository, checks, limits, and what its tasks can reach.",
		[][3]string{{"project?", "string", "the name of one"}}, projects},
	{"offer_start", "Prepares the start of an open issue: the owner gets a card below your answer with the whole text of the issue and a button that starts it. Nothing starts before they tap it.",
		[][3]string{{"project", "string", "the name of the project"}, {"number", "integer", "the number of the issue"}}, offerStart},
	{"offer_change", "Prepares a change of one delivery: the owner gets its card below your answer with a button. With cancel its work stops for good. With retry, one that waits for the owner goes on with a full set of coding rounds. Nothing changes before they tap it.",
		[][3]string{{"delivery", "string", "its ref or its id"}, {"change", "string", "cancel or retry"}, {"note?", "string", "only for retry: what the agent has to do, in the owner's words. The owner can change it. A delivery that is ready needs one"}}, offerChange},
	{"offer_issue", "Prepares a new issue for work that has none yet: the owner gets a card below your answer with your title and text, which they can change, and a button that opens the issue at GitHub and starts it. Nothing is opened before they tap it. Only for what the owner asks for in this question.",
		[][3]string{{"project", "string", "the name of the project"}, {"title", "string", "one line that says what has to be different after the work"}, {"text", "string", "for agents that have only this text and the code: what is wrong or missing and where it shows, what must be true when it is done, and what stays as it is. Markdown. Only what the owner has said or the records show: no file, cause or way to do it that you have not read somewhere"}}, offerIssue},
	{"order", "Puts deliveries that are moving before all others, at once and without a tap. Their steps then start first, and no running task stops. One answer can do it once. The page tells the owner, with a button that puts the old order back.",
		[][3]string{{"deliveries", "list", "the refs or ids of 1 to 10 deliveries, the first one first. All others follow in the order that they have"}}, order},
}

// Tools are for the runner, which passes the calls of them to the Hub.
func Tools() []runner.ChiefTool {
	all := []runner.ChiefTool{}
	for _, t := range tools {
		properties, required := map[string]any{}, []string{}
		for _, a := range t.takes {
			name, optional := strings.CutSuffix(a[0], "?")
			properties[name] = map[string]any{"type": a[1], "description": a[2]}
			if a[1] == "list" {
				properties[name] = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": maxOrder, "description": a[2]}
			}
			if !optional {
				required = append(required, name)
			}
		}
		all = append(all, runner.ChiefTool{Name: t.name, Description: t.about,
			Input: map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}})
	}
	return all
}

// Call runs a tool. The error is a Problem when the model can read it.
func Call(ctx context.Context, h Hub, name string, args map[string]any) (out Result, err error) {
	at := slices.IndexFunc(tools, func(t tool) bool { return t.name == name })
	if at < 0 {
		return out, Problem("there is no such tool")
	}
	var has given
	result, err := tools[at].run(ctx, h, args, &has)
	if err != nil {
		return out, err
	}
	if prepared, ok := result.(Offer); ok {
		out.Offer, result = &prepared, isPrepared
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return out, err
	}
	out.Text = clip(string(raw), maxResult)
	// What was cut off was not read, also when only the end of a record is missing.
	for _, one := range has {
		if whole, err := json.Marshal(one.in); err != nil {
			return Result{}, err
		} else if strings.Contains(out.Text, string(whole)) && !slices.Contains(out.Refs, one.ref) {
			out.Refs = append(out.Refs, one.ref)
		}
	}
	return out, nil
}

// given are the references of a result, each with the part of it that has to be there for the reference to count.
type given []struct {
	ref string
	in  any
}

func (g *given) add(ref string, in any) {
	*g = append(*g, struct {
		ref string
		in  any
	}{ref, in})
}

type arguments map[string]any

// text returns an argument, "" when it is not there.
func (a arguments) text(name string) string {
	s, _ := a[name].(string)
	return strings.TrimSpace(s)
}

func (a arguments) number(name string) int {
	n, _ := a[name].(float64)
	if s, ok := a[name].(string); ok {
		n, _ = strconv.ParseFloat(s, 64)
	}
	if n < 1 || n > 1e9 || n != float64(int(n)) {
		return 0
	}
	return int(n)
}

// idOf returns the id of a delivery that the model names by its id or its reference.
func idOf(named string) string {
	return strings.TrimPrefix(strings.Trim(named, "[] "), "delivery/")
}

func ofIssue(project string, number int) string {
	return "issue/" + project + "/" + strconv.Itoa(number)
}

// give makes a record with its reference, which the answer may then have.
func give[T any](refs *given, ref string, record T) withRef[T] {
	one := withRef[T]{ref, record}
	refs.add(ref, one)
	return one
}

func deliveries(ctx context.Context, r Hub, a arguments, refs *given) (any, error) {
	all, err := r.Deliveries(ctx)
	if err != nil {
		return nil, err
	}
	out := struct {
		Deliveries []withRef[api.DeliverySummary] `json:"deliveries"`
	}{[]withRef[api.DeliverySummary]{}}
	for _, d := range all {
		if only := a.text("project"); only == "" || only == string(d.Project) {
			out.Deliveries = append(out.Deliveries, give(refs, ofDelivery(d), d))
		}
	}
	return out, nil
}

// found is a finding with who says it.
type found struct {
	From string `json:"from"`
	runner.Finding
}

func findings(from string, all []runner.Finding) []found {
	out := []found{}
	for _, f := range all {
		f.Detail = clip(f.Detail, maxPart)
		out = append(out, found{from, f})
	}
	return out
}

func delivery(ctx context.Context, r Hub, a arguments, refs *given) (any, error) {
	d, err := r.Delivery(ctx, idOf(a.text("delivery")))
	if err != nil {
		return nil, err
	}
	type result struct {
		Kind     api.DeliveryResultKind `json:"kind"`
		Passed   bool                   `json:"passed"`
		At       time.Time              `json:"at"`
		Findings []found                `json:"findings"`
	}
	// The first things are those that a question is about most often: what is too long is cut at its end.
	out := struct {
		At         time.Time                    `json:"at"`
		Delivery   withRef[api.DeliverySummary] `json:"delivery"`
		ApprovedBy string                       `json:"approvedBy"`
		Open       []found                      `json:"openFindings"`
		Results    []result                     `json:"results"`
		Notes      []found                      `json:"notes"`
		Merges     []api.MergeTry               `json:"mergeRule"`
		Tasks      []api.DeliveryTaskRun        `json:"tasks"`
		Issue      *said                        `json:"issue"`
		Plan       *said                        `json:"plan,omitempty"`
		PullTitle  *said                        `json:"pullTitle,omitempty"`
		PullText   *said                        `json:"pullText,omitempty"`
	}{At: d.At, Delivery: give(refs, ofDelivery(d.Summary), d.Summary), ApprovedBy: d.ApprovedBy, Open: findings("a check or a reviewer", d.Findings), Results: []result{},
		Notes: findings("a reviewer who let it pass", d.Notes), Merges: append([]api.MergeTry{}, d.Merges...), Tasks: d.Tasks,
		Issue: says("the issue as the owner approved it", &d.Body), Plan: says("the agent that planned", d.Plan), PullTitle: says("the agent that coded", d.PullTitle), PullText: says("the agent that coded", d.PullBody)}
	for _, one := range d.Results {
		by := "the step " + string(one.Kind)
		if one.Model != nil {
			by += " of " + *one.Model
		}
		out.Results = append(out.Results, result{one.Kind, one.Passed, one.At, findings(by, one.Findings)})
	}
	return out, nil
}

func issues(ctx context.Context, r Hub, a arguments, refs *given) (any, error) {
	list, err := r.Issues(ctx)
	if err != nil {
		return nil, err
	}
	type line struct {
		Number    int       `json:"number"`
		Title     string    `json:"title"`
		CreatedAt time.Time `json:"createdAt"`
		Delivery  string    `json:"openDelivery,omitempty"`
	}
	type projectIssues struct {
		Project string          `json:"project"`
		Repo    *string         `json:"repo,omitempty"`
		Count   int             `json:"count"` // before the list, which can be cut
		More    bool            `json:"moreThanThese"`
		Issues  []withRef[line] `json:"issues"`
		Error   *string         `json:"cannotBeRead,omitempty"`
	}
	out := struct {
		At       time.Time       `json:"at"`
		Projects []projectIssues `json:"projects"`
	}{list.At, []projectIssues{}}
	only := a.text("project")
	for _, p := range list.Projects {
		if only != "" && only != string(p.Project) {
			continue
		}
		one := projectIssues{Project: string(p.Project), Repo: p.Repo, Issues: []withRef[line]{}, Count: len(p.Issues), More: p.More, Error: p.Error}
		for _, i := range p.Issues {
			l := line{Number: i.Number, Title: i.Title, CreatedAt: i.CreatedAt}
			if i.Delivery != nil {
				l.Delivery = ofDelivery(*i.Delivery)
				refs.add(l.Delivery, l)
			}
			one.Issues = append(one.Issues, give(refs, ofIssue(one.Project, i.Number), l))
		}
		out.Projects = append(out.Projects, one)
	}
	if only != "" && len(out.Projects) == 0 {
		return nil, Problem("there is no project with this name at GitHub: the tool projects has their names")
	}
	return out, nil
}

func issue(ctx context.Context, r Hub, a arguments, refs *given) (any, error) {
	name, number := a.text("project"), a.number("number")
	if name == "" || number == 0 {
		return nil, Problem("this needs the name of a project and the number of an issue")
	}
	i, err := r.Issue(ctx, name, number)
	if err != nil {
		return nil, err
	}
	type record struct {
		Repo      string          `json:"repo"`
		Number    int             `json:"number"`
		CreatedAt time.Time       `json:"createdAt"`
		Level     *api.IssueLevel `json:"level,omitempty"`
		Delivery  string          `json:"openDelivery,omitempty"`
		Title     *said           `json:"title"`
		Body      *said           `json:"body"`
	}
	by := "issue by " + i.By
	out := record{Repo: i.Repo, Number: i.Number, CreatedAt: i.CreatedAt, Level: i.Level, Title: says(by, &i.Title), Body: says(by, &i.Body)}
	if i.Delivery != nil {
		out.Delivery = ofDelivery(*i.Delivery)
		refs.add(out.Delivery, out)
	}
	return give(refs, ofIssue(string(i.Project), i.Number), out), nil
}

func pulls(ctx context.Context, r Hub, _ arguments, refs *given) (any, error) {
	home, err := r.Home(ctx)
	if err != nil {
		return nil, err
	}
	out := struct {
		Pulls   []withRef[pull] `json:"pulls"`
		Missing []string        `json:"missing"`
	}{[]withRef[pull]{}, missing(home)}
	for _, p := range others(home) {
		out.Pulls = append(out.Pulls, give(refs, ofPull(p), p))
	}
	return out, nil
}

func projects(ctx context.Context, r Hub, a arguments, refs *given) (any, error) {
	all, unreadable, err := r.Projects(ctx)
	if err != nil {
		return nil, err
	}
	type line struct {
		Repo string `json:"repo"`
	}
	out := struct {
		Projects   []withRef[line] `json:"projects"`
		Unreadable []string        `json:"cannotBeRead"`
	}{[]withRef[line]{}, append([]string{}, unreadable...)}
	only := a.text("project")
	for _, p := range all {
		switch ref := "project/" + string(p.Spec.Project); {
		case only == string(p.Spec.Project):
			return give(refs, ref, p), nil
		case only == "":
			out.Projects = append(out.Projects, give(refs, ref, line{p.Spec.Repo}))
		}
	}
	if only != "" {
		return nil, Problem(strings.Join(append([]string{"there is no such project that can be read"}, unreadable...), "\n"))
	}
	return out, nil
}

// isPrepared is what the model reads of an offer.
const isPrepared = "Prepared. The owner sees the card with its button below your answer. Nothing has happened yet, and only their tap does it."

func offerStart(ctx context.Context, h Hub, a arguments, _ *given) (any, error) {
	name, number := a.text("project"), a.number("number")
	if name == "" || number == 0 {
		return nil, Problem("this needs the name of a project and the number of an issue")
	}
	i, err := h.Issue(ctx, name, number)
	if err != nil {
		return nil, err
	}
	if i.Delivery != nil {
		return nil, Problem("this issue has an open delivery already: " + string(i.Delivery.ID))
	}
	return Offer{Kind: api.ChiefOfferKindStart, Project: string(i.Project), Repo: i.Repo, Number: i.Number}, nil
}

func offerIssue(ctx context.Context, h Hub, a arguments, _ *given) (any, error) {
	o := Offer{Kind: api.ChiefOfferKindIssue, Project: a.text("project"), Title: strings.TrimSpace(cleantext.Clean(a.text("title"))), Text: strings.TrimSpace(cleantext.Clean(a.text("text")))}
	switch {
	case o.Project == "" || o.Title == "" || o.Text == "":
		return nil, Problem("this needs the name of a project, a title and a text")
	case strings.Contains(o.Title, "\n") || utf8.RuneCountInString(o.Title) > maxTitle:
		return nil, Problem("the title must be one line of at most 256 characters")
	case utf8.RuneCountInString(o.Text) > maxText:
		return nil, Problem("the text must have at most 20000 characters")
	}
	all, _, err := h.Projects(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range all {
		if string(p.Spec.Project) == o.Project {
			if o.Repo = repourl.GitHub(p.Spec.Repo); o.Repo == "" {
				return nil, Problem("this project has no repository at GitHub, so it has no issues")
			}
			return o, nil
		}
	}
	return nil, Problem("there is no such project that can be read: the tool projects has their names")
}

func offerChange(ctx context.Context, h Hub, a arguments, _ *given) (any, error) {
	d, err := h.Delivery(ctx, idOf(a.text("delivery")))
	if err != nil {
		return nil, err
	}
	o := Offer{Kind: api.ChiefOfferKind(a.text("change")), Delivery: string(d.Summary.ID), Since: d.Summary.UpdatedAt}
	waitsFor := d.Summary.Status.WaitsFor
	switch {
	case o.Kind != api.ChiefOfferKindCancel && o.Kind != api.ChiefOfferKindRetry:
		return nil, Problem("change must be cancel or retry")
	case waitsFor == events.DeliveryStateWaitsForNothing:
		return nil, Problem("this delivery has ended")
	case o.Kind == api.ChiefOfferKindCancel:
		return o, nil
	case waitsFor != events.DeliveryStateWaitsForOwner:
		return nil, Problem("this delivery goes on already: only one that waits for the owner can be retried")
	}
	o.Note = a.text("note")
	switch {
	case len([]rune(o.Note)) > maxNote:
		return nil, Problem("the note is too long")
	case o.Note == "" && d.Summary.Status.State == events.DeliveryStateStateReady:
		return nil, Problem("this delivery is ready, so it needs a note that says what must change")
	}
	return o, nil
}

func order(ctx context.Context, h Hub, a arguments, _ *given) (any, error) {
	var ids []string
	named, _ := a["deliveries"].([]any)
	for _, one := range named {
		id, _ := one.(string)
		if id = idOf(id); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 || len(named) > maxOrder {
		return nil, Problem("this needs 1 to 10 deliveries")
	}
	changed, err := h.Order(ctx, ids)
	if err != nil {
		return nil, err
	}
	if !changed {
		return "These come first already, so nothing has changed.", nil
	}
	return "Done: they come first now, in this order. The page tells the owner, with a button that puts the old order back.", nil
}

// Explain is what the model gets for an error. Of one that is no Problem it hears only that there is one.
func Explain(err error) string {
	if p, ok := errors.AsType[Problem](err); ok {
		return p.Error()
	}
	return "the Hub cannot read this at the moment"
}
