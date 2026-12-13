package automations

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Trigger types.
const (
	TriggerSchedule = "schedule"
	TriggerEvent    = "event"
	TriggerWebhook  = "webhook"
	TriggerManual   = "manual"
)

// Step types.
const (
	StepAction    = "action"
	StepRead      = "read"
	StepCondition = "condition"
	StepWait      = "wait"
	StepApproval  = "approval"
	StepNotify    = "notify"
	StepRecipe    = "recipe"
)

// What a concurrency limit does with a run that would go past it.
const (
	BusyQueue = "queue"
	BusySkip  = "skip"
)

// What a condition that doesn't hold does.
const (
	ElseStop     = "stop"
	ElseFail     = "fail"
	ElseContinue = "continue"
)

// Limits of a workflow.
const (
	maxSteps    = 100
	maxTriggers = 20
	maxInputs   = 30
	maxVars     = 50
)

// WorkflowSpec is what a workflow does and when.
type WorkflowSpec struct {
	Name        string `json:"name" minLength:"1" maxLength:"100" doc:"What the workflow is called, unique where it belongs" example:"Nightly updates"`
	Description string `json:"description,omitempty" maxLength:"500" doc:"What the workflow is for, in a sentence"`
	// Disabled pauses the workflow: its triggers start nothing and it
	// can't be run by hand. Runs already going on carry on.
	Disabled bool `json:"disabled,omitempty" doc:"Pause the workflow: its schedules, events and webhooks start nothing and it can't be run until it's resumed; runs going on carry on"`
	// Triggers start runs; a workflow without any is run by hand only.
	Triggers []Trigger `json:"triggers,omitempty" maxItems:"20" doc:"What starts a run: schedules, events, webhooks, or a person; without any it is run by hand"`
	// Inputs are what a run started by hand asks for.
	Inputs []Input `json:"inputs,omitempty" maxItems:"30" doc:"Values a run asks for, which steps use as inputs.<name>"`
	// Variables are set when a run starts, from templates.
	Variables map[string]string `json:"variables,omitempty" doc:"Variables every run starts with, by name, as text or {{ expressions }}; steps read them as vars.<name> and can set them"`
	Steps     []Step            `json:"steps" minItems:"1" maxItems:"100" doc:"What a run does, in order"`
	// Identity is what runs may do, which never goes beyond what the
	// person who saved the workflow may do.
	Identity    Identity    `json:"identity,omitzero" doc:"What the workflow's runs may do: they act as the workflow, with read access where it belongs and the permissions named here"`
	Concurrency Concurrency `json:"concurrency,omitzero" doc:"How many of its runs go on at once, and what happens to one that would go past that"`
	// TimeoutMinutes bounds a whole run, waits and approvals included.
	TimeoutMinutes int `json:"timeoutMinutes,omitempty" minimum:"0" maximum:"43200" doc:"How long a whole run may take, waits and approvals included, in minutes; a day when 0"`
	// OnFailure is who hears of a failed run beyond the failure event,
	// which goes where notification preferences send errors.
	OnFailure []Recipient `json:"onFailure,omitempty" maxItems:"10" doc:"Who is told when a run fails, besides those whose notification preferences take the failure event"`
}

// Trigger starts runs.
type Trigger struct {
	ID   string `json:"id" minLength:"1" maxLength:"40" pattern:"^[a-z0-9][a-z0-9-]*$" doc:"The trigger's ID, unique in the workflow, which its webhook's address names" example:"nightly"`
	Type string `json:"type" enum:"schedule,event,webhook,manual" doc:"schedule, event, webhook or manual"`
	// Schedule is five cron fields, a shortcut or @every with a duration.
	Schedule string `json:"schedule,omitempty" maxLength:"100" doc:"For schedule: five cron fields, such as 0 3 * * 1, a shortcut such as @daily, or @every 15m" example:"0 3 * * *"`
	Timezone string `json:"timezone,omitempty" maxLength:"64" doc:"For schedule: the time zone the cron fields are read in, such as Europe/Lisbon; UTC when empty"`
	// Events are type patterns, such as web.site.unreachable or backups.*.
	Events []string `json:"events,omitempty" maxItems:"20" doc:"For event: the event types that start a run, such as web.site.unreachable, with * for any part, as in backups.*"`
	// Filter is a CEL expression over the event, which must hold.
	Filter      string `json:"filter,omitempty" maxLength:"2048" doc:"For event: an expression the event has to meet, such as event.data.code >= 500; every matching event starts a run when empty"`
	MinSeverity string `json:"minSeverity,omitempty" enum:"info,notice,warning,error,critical" doc:"For event: only events at least this serious"`
	// Nonce goes into the webhook's signed address; a new one gives a new
	// address and stops the old one working. It is no secret, since only
	// the panel's key signs it, so it stays in the spec, where changing it
	// is previewed, audited and undone like any change.
	Nonce string `json:"nonce,omitempty" maxLength:"64" doc:"For webhook: what makes its signed address unique, which makeAutomationsWebhookAddress replaces, stopping the old address; a webhook without one has no address yet"`
}

// Input is a value a run asks for.
type Input struct {
	Name        string `json:"name" minLength:"1" maxLength:"40" pattern:"^[a-zA-Z][a-zA-Z0-9_]*$" doc:"The input's name, which steps use as inputs.<name>"`
	Title       string `json:"title,omitempty" maxLength:"100" doc:"What the input is, as a person starting a run sees it"`
	Type        string `json:"type,omitempty" enum:"string,number,boolean,resource" doc:"string, number, boolean or resource; string when empty"`
	Kind        string `json:"kind,omitempty" maxLength:"64" doc:"For resource: the kind of resource to choose, such as web.site"`
	Required    bool   `json:"required,omitempty" doc:"Whether a run can't start without it"`
	Default     any    `json:"default,omitempty" doc:"The value when a run doesn't give one"`
	Description string `json:"description,omitempty" maxLength:"300" doc:"More about the input"`
}

// Step is one thing a run does. Type says which of the fields that
// describe a step is used.
type Step struct {
	ID   string `json:"id" minLength:"1" maxLength:"40" pattern:"^[a-zA-Z][a-zA-Z0-9_]*$" doc:"The step's ID, unique in the workflow, which later steps read its result by, as steps.<id>" example:"deploy"`
	Name string `json:"name,omitempty" maxLength:"100" doc:"What the step does, in a few words"`
	Type string `json:"type" enum:"action,read,condition,wait,approval,notify,recipe" doc:"action, read, condition, wait, approval, notify or recipe"`
	// If skips the step unless it holds.
	If string `json:"if,omitempty" maxLength:"2048" doc:"An expression that has to hold for the step to run, such as vars.changed; it is skipped otherwise"`

	Action    *ActionStep    `json:"action,omitempty" doc:"For action: the change to make, through the change pipeline"`
	Read      *ReadStep      `json:"read,omitempty" doc:"For read: the resource or resources to read"`
	Condition *ConditionStep `json:"condition,omitempty" doc:"For condition: what has to hold for the run to go on"`
	Wait      *WaitStep      `json:"wait,omitempty" doc:"For wait: how long to wait, or what to wait for"`
	Approval  *ApprovalStep  `json:"approval,omitempty" doc:"For approval: who is asked, and what"`
	Notify    *NotifyStep    `json:"notify,omitempty" doc:"For notify: who is told, and what"`
	Recipe    *RecipeStep    `json:"recipe,omitempty" doc:"For recipe: the recipe to run"`

	// Set sets variables from expressions once the step succeeded.
	Set            map[string]string `json:"set,omitempty" doc:"Variables to set once the step succeeded, by name, from expressions that can read its result as result"`
	Retry          *Retry            `json:"retry,omitempty" doc:"How often to try the step again when it fails"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty" minimum:"0" maximum:"2592000" doc:"How long the step may take, in seconds, waiting included; its type's own default when 0"`
	// ContinueOnError lets the run go on after the step failed.
	ContinueOnError bool `json:"continueOnError,omitempty" doc:"Go on with the run when the step fails, rather than failing the run"`
}

// ActionStep makes a change through the change pipeline, which previews,
// authorizes and audits it like any other.
type ActionStep struct {
	Kind string `json:"kind" minLength:"1" maxLength:"64" doc:"The kind of resource, such as web.site" example:"web.site"`
	Op   string `json:"op" enum:"create,update,delete,action" doc:"create, update, delete, or action to take one of the resource's actions"`
	// Resource is the resource's ID, or a template giving it.
	Resource string `json:"resource,omitempty" maxLength:"300" doc:"The resource, by ID or as an expression such as {{ inputs.site }}; not for create"`
	Action   string `json:"name,omitempty" maxLength:"64" doc:"For action: the action's name, such as deploy"`
	// Input and Spec are templates: every text in them may hold
	// {{ expressions }}.
	Input map[string]any `json:"input,omitempty" doc:"For action: the action's input, in which text may hold {{ expressions }}"`
	Spec  map[string]any `json:"spec,omitempty" doc:"For create and update: the settings, in which text may hold {{ expressions }}; an update changes only the fields given"`
	// Scope is where a new resource goes; the workflow's own owner when
	// empty.
	Scope string `json:"scope,omitempty" maxLength:"80" doc:"For create: who the resource belongs to, as account:<id>; where the workflow belongs when empty"`
}

// ReadStep reads resources, as the workflow may read them.
type ReadStep struct {
	Kind     string            `json:"kind" minLength:"1" maxLength:"64" doc:"The kind of resource, such as core.service_certificate"`
	Resource string            `json:"resource,omitempty" maxLength:"300" doc:"One resource, by ID or as an expression; every resource of the kind the workflow may read when empty"`
	Labels   map[string]string `json:"labels,omitempty" doc:"Only resources with these labels"`
	Limit    int               `json:"limit,omitempty" minimum:"0" maximum:"500" doc:"How many resources a list reads at most; 100 when 0"`
}

// ConditionStep checks an expression.
type ConditionStep struct {
	Expression string `json:"expression" minLength:"1" maxLength:"2048" doc:"What has to hold, such as steps.check.result.status.phase == 'ready'" example:"vars.updates > 0"`
	// Else is what a condition that doesn't hold does: stop the run as a
	// success, fail it, or go on.
	Else string `json:"else,omitempty" enum:"stop,fail,continue" doc:"When it doesn't hold: stop ends the run as done, fail fails it, continue goes on; stop when empty"`
	// Goto jumps ahead to a later step when the condition doesn't hold.
	Goto    string `json:"goto,omitempty" maxLength:"40" doc:"When it doesn't hold, go on from this later step instead"`
	Message string `json:"message,omitempty" maxLength:"300" doc:"What the run's log says when it doesn't hold"`
}

// WaitStep waits for a while, until a time, or until something holds.
type WaitStep struct {
	Duration string `json:"duration,omitempty" maxLength:"20" doc:"How long to wait, such as 10m, 2h or 1d" example:"15m"`
	Until    string `json:"until,omitempty" maxLength:"300" doc:"A time to wait until, in RFC 3339, or an expression giving one"`
	// Condition is checked every PollSeconds until it holds or the step
	// times out.
	Condition   string `json:"condition,omitempty" maxLength:"2048" doc:"An expression to wait for, checked again until it holds or the step's timeout ends"`
	PollSeconds int    `json:"pollSeconds,omitempty" minimum:"0" maximum:"86400" doc:"How often to check the condition, in seconds; every minute when 0"`
}

// ApprovalStep waits until someone approves or rejects.
type ApprovalStep struct {
	Message string `json:"message,omitempty" maxLength:"1000" doc:"What the people asked are asked, which may hold {{ expressions }}"`
	// Approvers are users; empty lets anyone who may approve the
	// workflow's runs.
	Approvers []store.ID `json:"approvers,omitempty" maxItems:"20" doc:"Users who may decide, who are told they're asked; anyone with the approve permission on the workflow when empty"`
	// TimeoutMinutes is how long the step waits for a decision; the run
	// fails when nobody decided by then.
	TimeoutMinutes int `json:"timeoutMinutes,omitempty" minimum:"0" maximum:"43200" doc:"How long to wait for a decision, in minutes; a day when 0. The run fails when nobody decided"`
}

// NotifyStep sends a notification.
type NotifyStep struct {
	To       []Recipient `json:"to" minItems:"1" maxItems:"10" doc:"Who is told"`
	Title    string      `json:"title" minLength:"1" maxLength:"200" doc:"What happened, in a few words, which may hold {{ expressions }}"`
	Body     string      `json:"body,omitempty" maxLength:"4000" doc:"The message, which may hold {{ expressions }}"`
	Severity string      `json:"severity,omitempty" enum:"info,notice,warning,error,critical" doc:"How serious it is; info when empty"`
}

// Recipient is who a notification goes to.
type Recipient struct {
	Channel store.ID `json:"channel,omitempty" doc:"A notification channel"`
	Person  store.ID `json:"person,omitempty" doc:"A user, by their notification preferences"`
	Email   string   `json:"email,omitempty" maxLength:"254" format:"email" doc:"An email address"`
}

// RecipeStep runs a recipe from a catalog or a module, as installing it
// would, through the change pipeline.
type RecipeStep struct {
	Catalog string         `json:"catalog,omitempty" maxLength:"64" doc:"The catalog the recipe comes from, such as official"`
	Module  string         `json:"module,omitempty" maxLength:"64" doc:"Or the module that ships it"`
	Item    string         `json:"item" minLength:"1" maxLength:"64" doc:"The recipe's item id"`
	Inputs  map[string]any `json:"inputs,omitempty" doc:"Values for the recipe's inputs, in which text may hold {{ expressions }}"`
}

// Retry says how often a failed step is tried again.
type Retry struct {
	Attempts     int     `json:"attempts" minimum:"1" maximum:"10" doc:"How many times the step is tried in all"`
	DelaySeconds int     `json:"delaySeconds,omitempty" minimum:"0" maximum:"86400" doc:"How long to wait before the second try, in seconds; 30 when 0"`
	Backoff      float64 `json:"backoff,omitempty" minimum:"1" maximum:"10" doc:"What each wait is multiplied by for the next try; 2 when 0"`
}

// Identity is what a workflow's runs may do.
type Identity struct {
	// Permissions are permission names or patterns, such as
	// web.site.deploy or databases.database.*.
	Permissions []string `json:"permissions,omitempty" maxItems:"50" doc:"What runs may change, as permissions such as web.site.deploy or patterns such as databases.database.*; they read where the workflow belongs and change nothing when empty"`
	// Owner is the person responsible for the workflow's runs, whom the
	// audit log names with them. Whoever names someone is them, or may
	// manage them; whoever adds a workflow is named unless they name
	// someone else.
	Owner store.ID `json:"owner,omitempty" doc:"The person responsible for the runs, whom the audit log names beside the workflow: whoever adds it, unless they name someone; only someone who is them or may manage them, and who may see the workflow, can be named"`
}

// Concurrency limits a workflow's runs.
type Concurrency struct {
	Limit    int    `json:"limit,omitempty" minimum:"0" maximum:"20" doc:"How many runs may go on at once, waiting ones included; 1 when 0"`
	WhenBusy string `json:"whenBusy,omitempty" enum:"queue,skip" doc:"What a run that would go past the limit does: queue waits for its turn, skip doesn't run; queue when empty"`
}

// WorkflowStatus is where a workflow stands. Webhooks' signed addresses
// are credentials, so the status never holds them: they are shown once,
// to whoever makes them.
type WorkflowStatus struct {
	store.Status
	// Next is when each schedule next starts a run.
	Next []NextRun `json:"next,omitempty" doc:"When each schedule next starts a run"`
}

// NextRun is when a schedule next fires.
type NextRun struct {
	Trigger string    `json:"trigger" doc:"The trigger's ID"`
	At      time.Time `json:"at" doc:"When it next starts a run"`
}

// RunInput starts a run by hand.
type RunInput struct {
	Inputs map[string]any `json:"inputs,omitempty" doc:"Values for the workflow's inputs, by name"`
	// DryRun runs the workflow without changing anything: changes are
	// previewed, waits and approvals pass at once and nobody is told.
	DryRun bool `json:"dryRun,omitempty" doc:"Go through the steps without changing anything: changes are previewed, waits and approvals pass at once, and nobody is notified"`
}

// RunOutput names the run an action started or decided.
type RunOutput struct {
	Run store.ID `json:"run" doc:"The run"`
}

// DecisionInput approves or rejects a run waiting for approval.
type DecisionInput struct {
	Run     store.ID `json:"run" doc:"The run waiting for approval"`
	Comment string   `json:"comment,omitempty" maxLength:"500" doc:"Why, which the run's log keeps"`
}

// CancelInput cancels a run.
type CancelInput struct {
	Run store.ID `json:"run" doc:"The run to cancel"`
}

// Workflow is the automations.workflow kind.
var Workflow = store.Define[WorkflowSpec, WorkflowStatus](store.KindInfo{
	Name: "automations.workflow", Prefix: "auwf", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeReseller, store.ScopeServer},
	Title: "Automation", Plural: "workflows",
	Description: "A workflow that runs on a schedule, when events happen, when something posts to its signed webhook, or by hand. " +
		"Its steps make changes through the change pipeline, read resources, check conditions, wait, ask people for approval, send notifications " +
		"and run recipes, with variables, retries, timeouts and a limit on how many runs go on at once. Runs act as the workflow, which may do " +
		"only what the person who saved it gave it, and every change they make is audited. A dry run goes through the steps without changing anything.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, PerScope: true, Conflict: ErrNameTaken}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskMedium},
	Actions: []store.Action{
		{
			Name: "run", Title: "Run now", ChangeTitle: "Run an automation", Summary: "Start a run of the workflow now",
			Description: "Starts a run with the inputs given, as a person starting it by hand, and answers with the run. " +
				"A dry run goes through every step without changing anything: changes are previewed, waits and approvals pass at once and nobody is notified.",
			Risk: store.RiskMedium, Input: RunInput{}, Output: RunOutput{}, Past: "ran",
		},
		{
			Name: "approve", Title: "Approve", Summary: "Approve a run waiting for approval",
			Description: "Lets a run waiting at an approval step go on. When the step names approvers, only they may decide.",
			Risk:        store.RiskMedium, Input: DecisionInput{}, Output: RunOutput{}, Past: "approved",
		},
		{
			Name: "reject", Title: "Reject", Summary: "Reject a run waiting for approval",
			Description: "Stops a run waiting at an approval step; it ends as rejected and changes nothing more.",
			Risk:        store.RiskLow, Input: DecisionInput{}, Output: RunOutput{}, Past: "rejected",
		},
		{
			Name: "cancel", Title: "Cancel run", ChangeTitle: "Cancel an automation's run", Summary: "Cancel a run that is going on",
			Description: "Stops a queued, running or waiting run before its next step. What its finished steps changed stays; each change can be undone from its change set.",
			Risk:        store.RiskLow, Input: CancelInput{}, Output: RunOutput{}, Past: "canceled",
		},
	},
	UI: store.UIHints{
		Icon: "workflow", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.description"}, {Field: "spec.disabled", Format: "badge"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "workflow", Fields: []string{"name", "description", "disabled"}},
			{Name: "triggers", Fields: []string{"triggers", "inputs"}},
			{Name: "steps", Fields: []string{"variables", "steps"}},
			{Name: "limits", Fields: []string{"identity", "concurrency", "timeoutMinutes", "onFailure"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"name":           {Placeholder: "Nightly updates"},
			"identity.owner": {Widget: "resource", Kind: "core.user"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithDefaults(defaultWorkflow).WithValidator(func(ctx context.Context, obj, old *store.Object[WorkflowSpec, WorkflowStatus]) error {
	// Once someone is responsible for the runs, someone stays: the audit
	// log names them beside every change the runs make.
	if old != nil && old.Spec.Identity.Owner != "" && obj.Spec.Identity.Owner == "" {
		return i18n.Invalid(i18n.Field("identity.owner", i18n.ErrBadValue, "reason", "someone stays responsible for the runs once named, so name who takes over"))
	}
	return validateSpec(obj.Scope, obj.Spec)
})

var (
	stepIDPattern    = lazyregexp.New(`^[a-zA-Z][a-zA-Z0-9_]*$`)
	triggerIDPattern = lazyregexp.New(`^[a-z0-9][a-z0-9-]*$`)
	kindPattern      = lazyregexp.New(`^[a-z][a-z0-9]*\.[a-z][a-z0-9_]*$`)
	eventPattern     = lazyregexp.New(`^[a-z0-9_*]+(\.[a-z0-9_*]+)*$`)
	varPattern       = lazyregexp.New(`^[a-zA-Z][a-zA-Z0-9_]*$`)
)

// validateSpec checks everything a workflow says that the schema can't:
// that IDs are unique, every step has what its type needs, expressions
// compile and schedules parse.
func validateSpec(scope store.Scope, s WorkflowSpec) error {
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	// The name heads notifications, the audit log and run lists, so it is
	// one line, and spaces at either end would let two names look the same.
	if strings.TrimSpace(s.Name) != s.Name || strings.ContainsFunc(s.Name, unicode.IsControl) {
		bad("name", "use one line, without spaces at either end")
	}
	if len(s.Steps) == 0 {
		bad("steps", "a workflow needs at least one step")
	}
	if len(s.Steps) > maxSteps {
		bad("steps", fmt.Sprintf("a workflow has at most %d steps", maxSteps))
	}
	if len(s.Triggers) > maxTriggers {
		bad("triggers", fmt.Sprintf("a workflow has at most %d triggers", maxTriggers))
	}
	if len(s.Inputs) > maxInputs {
		bad("inputs", fmt.Sprintf("a workflow has at most %d inputs", maxInputs))
	}
	if len(s.Variables) > maxVars {
		bad("variables", fmt.Sprintf("a workflow has at most %d variables", maxVars))
	}
	triggers := map[string]bool{}
	for i, t := range s.Triggers {
		p := "triggers[" + strconv.Itoa(i) + "]"
		if !triggerIDPattern.MatchString(t.ID) {
			bad(p+".id", "use lowercase letters, digits and hyphens")
		} else if triggers[t.ID] {
			bad(p+".id", "another trigger has the ID "+t.ID)
		}
		triggers[t.ID] = true
		switch t.Type {
		case TriggerSchedule:
			if _, err := parseSchedule(t.Schedule); err != nil {
				bad(p+".schedule", err.Error())
			}
			if t.Timezone != "" {
				if _, err := time.LoadLocation(t.Timezone); err != nil {
					bad(p+".timezone", "it isn't a time zone, such as Europe/Lisbon")
				}
			}
		case TriggerEvent:
			if len(t.Events) == 0 {
				bad(p+".events", "name the event types that start a run, such as web.site.unreachable")
			}
			for j, e := range t.Events {
				if !eventPattern.MatchString(e) {
					bad(p+".events["+strconv.Itoa(j)+"]", "use an event type such as web.site.unreachable, with * for any part")
				}
			}
			if t.Filter != "" {
				if err := checkExpression(t.Filter); err != nil {
					bad(p+".filter", err.Error())
				}
			}
		case TriggerWebhook, TriggerManual:
		default:
			bad(p+".type", "use schedule, event, webhook or manual")
		}
	}
	inputs := map[string]bool{}
	for i, in := range s.Inputs {
		p := "inputs[" + strconv.Itoa(i) + "]"
		if inputs[in.Name] {
			bad(p+".name", "another input is called "+in.Name)
		}
		inputs[in.Name] = true
		if in.Type == "resource" && !kindPattern.MatchString(in.Kind) {
			bad(p+".kind", "name the kind of resource to choose, such as web.site")
		}
	}
	for name, v := range s.Variables {
		if !varPattern.MatchString(name) {
			bad("variables."+name, "a variable's name starts with a letter and holds letters, digits and underscores")
		}
		if err := checkTemplate(v); err != nil {
			bad("variables."+name, err.Error())
		}
	}
	ids := map[string]int{}
	for i, st := range s.Steps {
		if _, dup := ids[st.ID]; dup {
			bad("steps["+strconv.Itoa(i)+"].id", "another step has the ID "+st.ID)
		}
		ids[st.ID] = i
	}
	for i, st := range s.Steps {
		validateStep(scope, "steps["+strconv.Itoa(i)+"]", i, st, ids, bad)
	}
	// Only the patterns are checked here; whether the person saving the
	// workflow may hand them out is checked when the change is planned.
	if err := (auth.Grant{Role: auth.RoleAdmin, Scope: store.ServerScope(), Limit: identityLimit(s.Identity)}).Validate(); err != nil {
		bad("identity.permissions", "use permissions such as web.site.deploy or patterns such as web.site.*")
	}
	for i, r := range s.OnFailure {
		if err := checkRecipient(scope, r); err != "" {
			bad("onFailure["+strconv.Itoa(i)+"]", err)
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// validateStep checks one step of a workflow that belongs to scope.
func validateStep(scope store.Scope, p string, index int, st Step, ids map[string]int, bad func(path, reason string)) {
	if !stepIDPattern.MatchString(st.ID) {
		bad(p+".id", "a step's ID starts with a letter and holds letters, digits and underscores")
	}
	if st.If != "" {
		if err := checkExpression(st.If); err != nil {
			bad(p+".if", err.Error())
		}
	}
	for name, expr := range st.Set {
		if !varPattern.MatchString(name) {
			bad(p+".set."+name, "a variable's name starts with a letter and holds letters, digits and underscores")
		}
		if err := checkExpression(expr); err != nil {
			bad(p+".set."+name, err.Error())
		}
	}
	given := map[string]bool{
		StepAction: st.Action != nil, StepRead: st.Read != nil, StepCondition: st.Condition != nil, StepWait: st.Wait != nil,
		StepApproval: st.Approval != nil, StepNotify: st.Notify != nil, StepRecipe: st.Recipe != nil,
	}
	for typ, set := range given {
		if set && typ != st.Type {
			bad(p+"."+typ, "only a step of type "+typ+" has it")
		}
	}
	if !given[st.Type] {
		if _, known := given[st.Type]; known {
			bad(p+"."+st.Type, "a step of type "+st.Type+" needs it")
		} else {
			bad(p+".type", "use action, read, condition, wait, approval, notify or recipe")
		}
		return
	}
	switch st.Type {
	case StepAction:
		a := st.Action
		if !kindPattern.MatchString(a.Kind) {
			bad(p+".action.kind", "name a kind such as web.site")
		}
		switch a.Op {
		case "create":
			if a.Resource != "" {
				bad(p+".action.resource", "a new resource gets its ID when it is made")
			}
		case "update", "delete", "action":
			if strings.TrimSpace(a.Resource) == "" {
				bad(p+".action.resource", "name the resource, by ID or as an expression")
			}
		default:
			bad(p+".action.op", "use create, update, delete or action")
		}
		if a.Op == "action" && a.Action == "" {
			bad(p+".action.name", "name the action, such as deploy")
		}
		// Approvals are for people, and runs are stopped by people too.
		if a.Kind == "automations.workflow" && a.Op == "action" && slices.Contains([]string{"approve", "reject", "cancel"}, a.Action) {
			bad(p+".action.name", "a workflow can't approve, reject or cancel runs; people do")
		}
		if a.Scope != "" && !strings.Contains(a.Scope, "{{") {
			if _, err := store.ParseScope(a.Scope); err != nil {
				bad(p+".action.scope", "write it as account:<id>, reseller:<id> or server")
			}
		}
		checkTemplates(p+".action.resource", a.Resource, bad)
		checkTemplateTree(p+".action.input", a.Input, bad)
		checkTemplateTree(p+".action.spec", a.Spec, bad)
	case StepRead:
		if !kindPattern.MatchString(st.Read.Kind) {
			bad(p+".read.kind", "name a kind such as web.site")
		}
		checkTemplates(p+".read.resource", st.Read.Resource, bad)
	case StepCondition:
		c := st.Condition
		if err := checkExpression(c.Expression); err != nil {
			bad(p+".condition.expression", err.Error())
		}
		if c.Goto != "" {
			if at, ok := ids[c.Goto]; !ok {
				bad(p+".condition.goto", "no step has the ID "+c.Goto)
			} else if at <= index {
				bad(p+".condition.goto", "a condition can only go on from a later step")
			}
		}
	case StepWait:
		w := st.Wait
		set := 0
		for _, v := range []string{w.Duration, w.Until, w.Condition} {
			if v != "" {
				set++
			}
		}
		if set != 1 {
			bad(p+".wait", "give one of duration, until or condition")
		}
		if w.Duration != "" {
			if _, err := parseDuration(w.Duration); err != nil {
				bad(p+".wait.duration", err.Error())
			}
		}
		checkTemplates(p+".wait.until", w.Until, bad)
		if w.Condition != "" {
			if err := checkExpression(w.Condition); err != nil {
				bad(p+".wait.condition", err.Error())
			}
		}
	case StepApproval:
		checkTemplates(p+".approval.message", st.Approval.Message, bad)
		for i, u := range st.Approval.Approvers {
			if !u.Valid() {
				bad(p+".approval.approvers["+strconv.Itoa(i)+"]", "it isn't a user's ID")
			}
		}
	case StepNotify:
		n := st.Notify
		if len(n.To) == 0 {
			bad(p+".notify.to", "say who is told")
		}
		for i, r := range n.To {
			if err := checkRecipient(scope, r); err != "" {
				bad(p+".notify.to["+strconv.Itoa(i)+"]", err)
			}
		}
		checkTemplates(p+".notify.title", n.Title, bad)
		checkTemplates(p+".notify.body", n.Body, bad)
	case StepRecipe:
		r := st.Recipe
		if (r.Catalog == "") == (r.Module == "") {
			bad(p+".recipe", "name the catalog or the module the recipe comes from")
		}
		checkTemplateTree(p+".recipe.inputs", r.Inputs, bad)
	}
}

// checkRecipient says what is wrong with a recipient of a workflow that
// belongs to scope, or nothing. Whether the people and addresses it names
// may see the workflow is checked when the change is planned.
func checkRecipient(scope store.Scope, r Recipient) string {
	set := 0
	for _, v := range []bool{r.Channel != "", r.Person != "", r.Email != ""} {
		if v {
			set++
		}
	}
	switch {
	case set != 1:
		return "give one of channel, person or email"
	case r.Channel != "" && !r.Channel.Valid(), r.Person != "" && !r.Person.Valid():
		return "it isn't a resource ID"
	case r.Email != "" && !strings.Contains(r.Email, "@"):
		return "it isn't an email address"
	case r.Channel != "" && scope.Level != store.ScopeServer:
		return "notification channels are the server's; a workflow of an account or a reseller tells people"
	case r.Email != "" && scope.Level == store.ScopeReseller:
		return "a reseller's workflow tells people, by their notification settings, rather than addresses"
	}
	return ""
}

func checkTemplates(path, s string, bad func(path, reason string)) {
	if err := checkTemplate(s); err != nil {
		bad(path, err.Error())
	}
}

// checkTemplateTree checks the templates in every text of a JSON value.
func checkTemplateTree(path string, v any, bad func(path, reason string)) {
	switch t := v.(type) {
	case string:
		checkTemplates(path, t, bad)
	case map[string]any:
		for k, item := range t {
			checkTemplateTree(path+"."+k, item, bad)
		}
	case []any:
		for i, item := range t {
			checkTemplateTree(path+"["+strconv.Itoa(i)+"]", item, bad)
		}
	}
}

// identityRole is the role a workflow's runs act with where it belongs,
// before their limit narrows it.
func identityRole(level store.ScopeLevel) auth.Role {
	switch level {
	case store.ScopeServer:
		return auth.RoleAdmin
	case store.ScopeReseller:
		return auth.RoleReseller
	default:
		return auth.RoleOwner
	}
}

// identityLimit is what a workflow's runs may do: read where it belongs,
// and what its identity names.
func identityLimit(id Identity) []string {
	out := []string{"*.read"}
	for _, p := range id.Permissions {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// identityGrant is the grant a workflow's runs act with.
func identityGrant(scope store.Scope, id Identity) auth.Grant {
	return auth.Grant{Role: identityRole(scope.Level), Scope: scope, Limit: identityLimit(id)}
}

// runIdentity is the actor a run acts as: the workflow itself, with the
// person responsible for it when the run started beside it. A run follows
// the steps it started with, which whoever saved them could hand the
// identity saved with them, so it acts with that identity, kept to what the
// workflow's identity allows now: widening it since is for later runs,
// while narrowing it holds at once. wf is nil once the workflow is gone.
func runIdentity(run *Run, wf *store.Object[WorkflowSpec, WorkflowStatus]) *auth.Actor {
	limit := identityLimit(run.Spec.Identity)
	if wf != nil {
		limit, _ = auth.NarrowLimit(limit, identityLimit(wf.Spec.Identity))
	}
	if len(limit) == 0 {
		// Both limits hold reads, so this never happens; an empty limit
		// would be none at all.
		limit = []string{"*.read"}
	}
	return &auth.Actor{
		Type: auth.ActorAutomation, ID: run.Workflow, Name: run.WorkflowName, User: run.Spec.Identity.Owner, Source: auth.SourceAutomation,
		Grants: []auth.Grant{{Role: identityRole(run.Scope.Level), Scope: run.Scope, Limit: limit}},
	}
}

// defaultWorkflow names whoever adds a workflow as the person responsible
// for its runs, unless they named someone.
func defaultWorkflow(ctx context.Context, obj *store.Object[WorkflowSpec, WorkflowStatus]) error {
	// Whoever adds a workflow is responsible for its runs unless they name
	// someone; whoever changes it later doesn't take over by leaving the
	// owner out, which the validator refuses instead.
	if actor, ok := auth.ActorFrom(ctx); ok && obj.Spec.Identity.Owner == "" && obj.Revision == 0 {
		obj.Spec.Identity.Owner = actor.Person()
	}
	return nil
}
