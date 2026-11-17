package automations

import (
	"context"
	"net/http"
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var tags = []string{"Automations"}

type runsInput struct {
	Workflow store.ID `query:"workflow" doc:"Only the runs of this workflow"`
	State    string   `query:"state" enum:"queued,running,waiting,succeeded,failed,canceled,rejected,skipped" doc:"Only runs in this state"`
	Limit    int      `query:"limit" minimum:"0" maximum:"200" doc:"How many runs a page holds; 50 when 0"`
	Cursor   string   `query:"cursor" maxLength:"200" doc:"The next page's cursor, from the page before"`
}

// RunSummary is a run without its steps' logs and results.
type RunSummary struct {
	ID           store.ID    `json:"id" doc:"The run's ID"`
	Workflow     store.ID    `json:"workflow" doc:"The workflow it is a run of"`
	WorkflowName string      `json:"workflowName" doc:"The workflow's name"`
	Scope        store.Scope `json:"scope" doc:"Who the workflow belongs to"`
	Trigger      RunTrigger  `json:"trigger" doc:"What started it"`
	State        string      `json:"state" doc:"Where it is"`
	DryRun       bool        `json:"dryRun,omitempty" doc:"Whether it is a dry run"`
	Step         string      `json:"step,omitempty" doc:"The step it is at, or ended at"`
	Steps        int         `json:"steps" doc:"How many steps the workflow had"`
	Waiting      *Waiting    `json:"waiting,omitempty" doc:"What it waits for, while it waits"`
	Error        string      `json:"error,omitempty" doc:"Why it failed, was rejected or skipped"`
	Queued       string      `json:"queued" doc:"When it was started"`
	Ended        string      `json:"ended,omitempty" doc:"When it ended"`
}

// RunPage is a page of runs.
type RunPage struct {
	Runs []RunSummary `json:"runs" doc:"Runs of the workflows you may read, newest first"`
	Next string       `json:"next,omitempty" doc:"The next page's cursor, when there is one"`
}

type runsOutput struct {
	Body RunPage
}

type runInput struct {
	Run store.ID `path:"run" doc:"The run's ID"`
}

type runOutput struct {
	Body *Run
}

type workflowInput struct {
	ID store.ID `path:"id" doc:"The workflow's ID"`
}

// Export is a workflow as a YAML file.
type Export struct {
	Filename string `json:"filename" doc:"A name for the file"`
	YAML     string `json:"yaml" doc:"The workflow, as YAML that importAutomationsWorkflow takes back"`
}

type exportOutput struct {
	Body Export
}

// ImportInput brings a workflow in from YAML.
type ImportInput struct {
	YAML string `json:"yaml" minLength:"1" maxLength:"262144" doc:"The workflow, as exportAutomationsWorkflow writes it"`
	// Scope is where it goes; a workflow of the same name there is
	// replaced.
	Scope store.Scope `json:"scope" doc:"Who the workflow belongs to; one of the same name there is updated rather than made"`
}

type importInput struct {
	api.ChangeParams
	Body ImportInput
}

type addressInput struct {
	DryRun  bool     `query:"dryRun" doc:"Plan the change and return its change set without applying it or showing an address"`
	ID      store.ID `path:"id" doc:"The workflow's ID"`
	Trigger string   `path:"trigger" maxLength:"40" doc:"The webhook trigger's ID"`
}

// WebhookAddress answers making a webhook's address: the change that gives
// the trigger a new nonce and, once it is applied, the signed address,
// which is shown this once since it is what lets a request start a run.
type WebhookAddress struct {
	ChangeSet *changeset.ChangeSet `json:"changeSet" doc:"The change that gives the webhook its new address"`
	Trigger   string               `json:"trigger" doc:"The webhook trigger's ID"`
	URL       string               `json:"url,omitempty" doc:"Where to post, once the change is applied, shown this once; it starts with the panel's address when its hostname is set"`
	Path      string               `json:"path,omitempty" doc:"The address's path on the panel with its signature, shown this once"`
}

type addressOutput struct {
	Status int
	Body   WebhookAddress
}

type webhookInput struct {
	Workflow    store.ID `path:"workflow" doc:"The workflow"`
	Trigger     string   `path:"trigger" maxLength:"40" doc:"The webhook trigger's ID"`
	Signature   string   `query:"signature" maxLength:"128" doc:"The signature of the address, which is the credential"`
	ContentType string   `header:"Content-Type" doc:"The body's type"`
	UserAgent   string   `header:"User-Agent" doc:"What sent it"`
	Event       string   `header:"X-Event-Type" doc:"The kind of delivery, when the sender names it"`
	RawBody     []byte
}

// Delivery is what a webhook answers: the run it started.
type Delivery struct {
	Run store.ID `json:"run" doc:"The run the delivery started"`
}

type webhookOutput struct {
	Status int
	Body   Delivery
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)
	base := api.Prefix + "/" + ID
	read := auth.KindPermission(Workflow.Name(), "read")

	op := huma.Operation{
		OperationID: "listAutomationsRuns", Method: http.MethodGet, Path: base + "/runs", Tags: tags, Security: api.Protected,
		Summary: "List workflow runs",
		Description: "Lists the runs of the workflows you may read, newest first: what started each, where it is, the step it is at and why it failed. " +
			"getAutomationsRun has a run's steps with their logs.",
	}
	api.Describe(&op, api.Info{Kind: Workflow.Name(), Operation: "runs", Permission: string(read), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *runsInput) (*runsOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		// Every workflow the person may read, page after page, so the runs
		// of those past the first page of workflows show too.
		q := store.Query{Kind: Workflow.Name(), Limit: store.MaxLimit}
		if in.Workflow != "" {
			q.IDs = []store.ID{in.Workflow}
		}
		ids := []store.ID{}
		for {
			page, err := api.List(ctx, svc.Authorizer, svc.Store, q)
			if err != nil {
				return nil, err
			}
			for _, r := range page.Items {
				ids = append(ids, r.ID)
			}
			if page.Next == "" || page.Next == q.Cursor {
				break
			}
			q.Cursor = page.Next
		}
		runs, next, err := m.records().Runs(ctx, runQuery{Workflows: ids, State: in.State, Limit: in.Limit, Cursor: in.Cursor})
		if err != nil {
			return nil, err
		}
		out := &runsOutput{}
		out.Body.Runs, out.Body.Next = make([]RunSummary, 0, len(runs)), next
		for _, r := range runs {
			out.Body.Runs = append(out.Body.Runs, summarize(r))
		}
		return out, nil
	})

	op = huma.Operation{
		OperationID: "getAutomationsRun", Method: http.MethodGet, Path: base + "/runs/{run}", Tags: tags, Security: api.Protected,
		Summary: "Show a workflow run",
		Description: "Shows a run with every step: how it went, how often it was tried, the change set it made, what it gave later steps, " +
			"who decided an approval, and its log line by line, with the workflow as the run follows it. Steps' results, variables and the " +
			"trigger's data are left out, and redacted set, for someone who may see the workflow but not read all its identity may.",
	}
	api.Describe(&op, api.Info{Kind: Workflow.Name(), Operation: "run-record", Permission: string(read), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *runInput) (*runOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		if _, err := api.Actor(ctx); err != nil {
			return nil, err
		}
		run, err := m.runRecord(ctx, svc, in.Run)
		if err != nil {
			return nil, err
		}
		return &runOutput{Body: run}, nil
	})

	op = huma.Operation{
		OperationID: "exportAutomationsWorkflow", Method: http.MethodGet, Path: base + "/workflows/{id}/export", Tags: tags, Security: api.Protected,
		Summary: "Export a workflow as YAML",
		Description: "Writes a workflow as a YAML file, which importAutomationsWorkflow takes back here or on another panel. " +
			"Webhook addresses are left out, as the panel that imports it signs its own.",
	}
	api.Describe(&op, api.Info{Kind: Workflow.Name(), Operation: "export", Permission: string(read), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *workflowInput) (*exportOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		if _, err := api.Actor(ctx); err != nil {
			return nil, err
		}
		wf, err := Workflow.Get(ctx, svc.Store, in.ID)
		if err != nil {
			if store.ErrNotFound.Is(err) {
				if err := api.Authorize(ctx, svc.Authorizer, read, auth.Target{Scope: store.ServerScope()}); err != nil {
					return nil, err
				}
			}
			return nil, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, wf.Meta); err != nil {
			return nil, err
		}
		if wf.Deleted() {
			return nil, store.ErrNotFound.New("what", string(in.ID))
		}
		text, err := exportYAML(wf.Spec)
		if err != nil {
			return nil, err
		}
		return &exportOutput{Body: Export{Filename: exportFilename(wf.Spec.Name), YAML: text}}, nil
	})

	op = huma.Operation{
		OperationID: "importAutomationsWorkflow", Method: http.MethodPost, Path: base + "/import", Tags: tags, Security: api.Protected,
		Summary: "Import a workflow from YAML",
		Description: "Reads a workflow from a YAML file, as exportAutomationsWorkflow writes it, and makes it where scope says, or updates the workflow " +
			"of the same name there, as one change set to preview with dryRun first. A workflow updated keeps its webhooks' addresses; a new one's " +
			"webhooks have none until makeAutomationsWebhookAddress makes them.",
	}
	op.Responses = api.ChangeSetResponses(a, "The change set, applied")
	api.Describe(&op, api.Info{Kind: Workflow.Name(), Operation: "import", Permission: string(auth.KindPermission(Workflow.Name(), "create")), Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *importInput) (*api.ChangeSetOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			// Who may bring a workflow in there is settled before anything
			// there is read; the pipeline authorizes the change itself.
			target := auth.Target{Scope: in.Body.Scope}
			if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Workflow.Name(), "create"), target); err != nil {
				if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Workflow.Name(), "update"), target); err != nil {
					return changeset.Request{}, err
				}
			}
			return m.importRequest(ctx, svc, in.Body)
		})
	})

	update := auth.KindPermission(Workflow.Name(), "update")
	op = huma.Operation{
		OperationID: "makeAutomationsWebhookAddress", Method: http.MethodPost, Path: base + "/workflows/{id}/webhooks/{trigger}/address", Tags: tags, Security: api.Protected,
		Summary: "Make a webhook's signed address",
		Description: "Gives one of a workflow's webhook triggers a new signed address, as a change to preview and undo, and answers with the address, " +
			"shown this once: whoever has it can start runs, so the panel never shows it again. The address the trigger had stops working once the " +
			"change is applied, so whatever posts to it needs the new one; make another when an address is lost or leaked.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[WebhookAddress](), "The change set without applying it or showing an address, for a dry run",
			"The change set, applied, with the webhook's new address shown once"),
	}
	api.Describe(&op, api.Info{Kind: Workflow.Name(), Operation: "webhook-address", Permission: string(update), Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *addressInput) (*addressOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		return m.makeAddress(ctx, svc, in)
	})

	op = huma.Operation{
		OperationID: "receiveAutomationsWebhook", Method: http.MethodPost, Path: base + "/webhooks/{workflow}/{trigger}", Tags: tags,
		Summary: "Start a run from a webhook",
		Description: "Starts a run of a workflow from one of its webhook triggers, with the body posted, as JSON when it is JSON, and a few headers, " +
			"which steps read as trigger.data. It needs no sign-in: the signature in the address, which makeAutomationsWebhookAddress shows once, " +
			"is the credential, and a delivery with another answers as if there were no webhook.",
		MaxBodyBytes: 4 << 20,
	}
	api.Describe(&op, api.Info{Kind: Workflow.Name(), Operation: "webhook", Risk: store.RiskMedium})
	huma.Register(a, op, func(ctx context.Context, in *webhookInput) (*webhookOutput, error) {
		svc, err := m.ready()
		if err != nil {
			return nil, err
		}
		if limit := m.settingsOf(ctx).WebhookKB * 1024; len(in.RawBody) > limit {
			return nil, huma.Error413RequestEntityTooLarge("the body is larger than the module's settings allow")
		}
		headers := map[string]string{}
		for k, v := range map[string]string{"contentType": in.ContentType, "userAgent": in.UserAgent, "event": in.Event} {
			if v != "" {
				headers[k] = v
			}
		}
		run, err := m.receive(ctx, svc, in.Workflow, in.Trigger, strings.TrimSpace(in.Signature), in.RawBody, headers)
		if err != nil {
			return nil, err
		}
		out := &webhookOutput{Status: http.StatusAccepted}
		out.Body.Run = run.ID
		return out, nil
	})
}

// ready returns the panel's services once the module has them.
func (m *Module) ready() (*modules.Services, error) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return nil, i18n.ErrUnavailable.New("what", "Automations")
	}
	return svc, nil
}

// makeAddress gives a webhook trigger a new nonce through the change
// pipeline, and answers with its signed address once the change is applied.
func (m *Module) makeAddress(ctx context.Context, svc *modules.Services, in *addressInput) (*addressOutput, error) {
	if _, err := api.Actor(ctx); err != nil {
		return nil, err
	}
	update := auth.KindPermission(Workflow.Name(), "update")
	wf, err := Workflow.Get(ctx, svc.Store, in.ID)
	if err != nil || wf.Deleted() {
		// Nobody learns of workflows they may not change.
		if err := api.Authorize(ctx, svc.Authorizer, update, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return nil, store.ErrNotFound.New("what", string(in.ID))
	}
	if err := api.Authorize(ctx, svc.Authorizer, update, auth.Target{Scope: wf.Scope, Object: wf.ID}); err != nil {
		return nil, err
	}
	spec := wf.Spec
	spec.Triggers = append([]Trigger(nil), wf.Spec.Triggers...)
	nonce, found := newNonce(), false
	for i := range spec.Triggers {
		if spec.Triggers[i].ID == in.Trigger && spec.Triggers[i].Type == TriggerWebhook {
			spec.Triggers[i].Nonce, found = nonce, true
		}
	}
	if !found {
		return nil, ErrNoTrigger.New("trigger", in.Trigger)
	}
	raw, err := jsonOf(spec)
	if err != nil {
		return nil, err
	}
	cs, err := api.Submit(ctx, svc.Pipeline, api.ChangeParams{DryRun: in.DryRun}, changeset.Request{
		Title: "Make a new address for the webhook " + in.Trigger + " of " + wf.Spec.Name,
		Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Workflow.Name(), ID: wf.ID, Revision: wf.Revision, Spec: raw,
		}},
	})
	if err != nil {
		return nil, err
	}
	out := &addressOutput{Status: cs.Status, Body: WebhookAddress{ChangeSet: cs.Body, Trigger: in.Trigger}}
	if cs.Body.DryRun || cs.Body.State == changeset.StateFailed {
		return out, nil
	}
	key, err := m.webhookKey(ctx, svc)
	if err != nil {
		return nil, err
	}
	out.Body.URL, out.Body.Path = webhookURL(svc, key, wf.ID, in.Trigger, nonce)
	return out, nil
}

// summarize leaves out a run's steps.
// runRecord is a run as the actor may see it.
func (m *Module) runRecord(ctx context.Context, svc *modules.Services, id store.ID) (*Run, error) {
	read := auth.KindPermission(Workflow.Name(), "read")
	run, err := m.records().Run(ctx, id)
	if err != nil {
		// Nobody learns of runs they may not see.
		if err := api.Authorize(ctx, svc.Authorizer, read, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return nil, ErrNoRun.New("run", string(id))
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, store.Meta{ID: run.Workflow, Kind: Workflow.Name(), Scope: run.Scope}); err != nil {
		return nil, err
	}
	if !seesAll(ctx, svc, run) {
		run = redact(run)
	}
	return run, nil
}

// seesAll says whether the actor may read everything the run's identity
// may, which its steps' results, its variables and its trigger's data can
// hold: a read step's result is the resources it read.
func seesAll(ctx context.Context, svc *modules.Services, run *Run) bool {
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return false
	}
	gc, ok := svc.Authorizer.(auth.GrantChecker)
	if !ok {
		return false
	}
	return gc.CanGrant(ctx, actor, auth.Grant{Role: identityRole(run.Scope.Level), Scope: run.Scope, Limit: []string{"*.read"}}) == nil
}

// redact is a run without what its identity read, for someone who may see
// the workflow but not all of that: how each step went and what it logged
// stay.
func redact(run *Run) *Run {
	out := *run
	out.Redacted, out.Vars, out.Trigger.Data = true, nil, nil
	out.Steps = make([]StepRecord, len(run.Steps))
	for i, s := range run.Steps {
		s.Result = nil
		out.Steps[i] = s
	}
	return &out
}

func summarize(r *Run) RunSummary {
	s := RunSummary{
		ID: r.ID, Workflow: r.Workflow, WorkflowName: r.WorkflowName, Scope: r.Scope, Trigger: r.Trigger, State: r.State, DryRun: r.DryRun,
		Steps: len(r.Steps), Waiting: r.Waiting, Error: r.Error, Queued: timeText(r.Queued), Ended: timeText(r.Ended),
	}
	s.Trigger.Data = nil
	if r.Step < len(r.Steps) {
		s.Step = r.Steps[r.Step].ID
	}
	return s
}

// importRequest makes the change set that brings a workflow in: a new one,
// or an update of the one of the same name where it goes.
func (m *Module) importRequest(ctx context.Context, svc *modules.Services, in ImportInput) (changeset.Request, error) {
	spec, err := importYAML(in.YAML)
	if err != nil {
		return changeset.Request{}, err
	}
	if err := in.Scope.Validate(); err != nil {
		return changeset.Request{}, i18n.Invalid(i18n.Field("scope", i18n.ErrBadValue, "reason", err.Error()))
	}
	sc := in.Scope
	list, _, err := Workflow.List(ctx, svc.Store, store.Query{Scope: &sc, Index: map[string]string{"name": spec.Name}, Limit: 1})
	if err != nil {
		return changeset.Request{}, err
	}
	raw, err := jsonOf(spec)
	if err != nil {
		return changeset.Request{}, err
	}
	title := "Import the workflow " + spec.Name
	for _, wf := range list {
		if !wf.Deleted() {
			// The workflow keeps its webhooks' addresses.
			for i := range spec.Triggers {
				for _, old := range wf.Spec.Triggers {
					if old.ID == spec.Triggers[i].ID && old.Type == TriggerWebhook && spec.Triggers[i].Type == TriggerWebhook {
						spec.Triggers[i].Nonce = old.Nonce
					}
				}
			}
			if raw, err = jsonOf(spec); err != nil {
				return changeset.Request{}, err
			}
			return changeset.Request{Title: title, Changes: []changeset.Change{{
				Op: changeset.OpUpdate, Kind: Workflow.Name(), ID: wf.ID, Spec: raw, Revision: wf.Revision,
			}}}, nil
		}
	}
	return changeset.Request{Title: title, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Workflow.Name(), ID: store.NewID(Workflow.Info().Prefix), Scope: in.Scope, Spec: raw,
	}}}, nil
}
