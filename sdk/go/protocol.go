package addon

import (
	"encoding/json"
	"time"
)

// The types below are the bodies of the add-on protocol, as
// spec/addon-protocol.json describes them. Settings, inputs and outputs
// whose shape depends on a kind or a capability are json.RawMessage, so an
// add-on decodes them into types of its own and a modify hook hands back
// exactly what it didn't change.

// Actor is who makes a change, and through what.
type Actor struct {
	// Type is what acted: a person, an API token, an automation, an add-on,
	// the assistant or Racksail itself.
	Type string `json:"type"`
	// ID is the user, token, automation or add-on; empty for Racksail
	// itself.
	ID string `json:"id,omitempty"`
	// Name is a username, a token's or an add-on's name.
	Name string `json:"name"`
	// Source is the surface it came through, such as the panel's pages,
	// the racksail command or the API.
	Source string `json:"source"`
	// User and UserName are the person responsible when something acted
	// for them.
	User     string `json:"user,omitempty"`
	UserName string `json:"userName,omitempty"`
	// IP is the address it came from.
	IP string `json:"ip,omitempty"`
	// Impersonator and ImpersonatorName are who was viewing the panel as
	// the person.
	Impersonator     string `json:"impersonator,omitempty"`
	ImpersonatorName string `json:"impersonatorName,omitempty"`
	// Permissions are the permission names and patterns an API token was
	// narrowed to, such as dns.* or *.read, which the add-on's routes and
	// screens hold the token to; empty when it wasn't narrowed. Only
	// requests for routes and screens carry them.
	Permissions []string `json:"permissions,omitempty"`
}

// Scope levels: who a resource belongs to.
const (
	ScopeServer   = "server"
	ScopeReseller = "reseller"
	ScopeAccount  = "account"
)

// Scope is who a resource belongs to.
type Scope struct {
	Level string `json:"level"`
	// ID is the owning reseller or account; empty for the server.
	ID string `json:"id,omitempty"`
}

// ServerScope is the scope of server-wide resources.
func ServerScope() Scope { return Scope{Level: ScopeServer} }

// AccountScope is the scope of an account's resources.
func AccountScope(account string) Scope { return Scope{Level: ScopeAccount, ID: account} }

// What a change does to a resource.
const (
	OpCreate = "create"
	OpUpdate = "update"
	OpDelete = "delete"
	OpAction = "action"
)

// Source says who contributed to a change set.
type Source struct {
	// Type is request, hook, rule, addon, module or core.
	Type string `json:"type"`
	// Name is which contributor it was, such as an add-on's id and version.
	Name string `json:"name,omitempty"`
	// Hook is the hook point the contribution came through.
	Hook string `json:"hook,omitempty"`
	// Label is how people know the contributor, such as an add-on's name
	// and version or a module's name.
	Label string `json:"label,omitempty"`
}

// FieldDiff is what a change does to one field of a resource's settings.
type FieldDiff struct {
	// Path is the field, with dots and indexes, such as domains[0].
	Path string `json:"path"`
	// Op is add, remove or replace.
	Op     string          `json:"op"`
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
	// Sensitive fields hold secrets, whose values the diff leaves out.
	Sensitive bool `json:"sensitive,omitempty"`
}

// Effect is something applying a change set does to the machine or to a
// service outside it, as the preview lists it.
type Effect struct {
	// Type is what kind of change this is, such as network, file or
	// package.
	Type string `json:"type"`
	// Action is what happens, such as install, open, start, write or
	// update.
	Action string `json:"action"`
	// Target is what changes: a package, a port such as tcp/443, a unit, a
	// path or a service.
	Target string `json:"target"`
	// Detail is extra detail such as a version.
	Detail        string `json:"detail,omitempty"`
	Source        string `json:"source,omitempty"`
	DownloadBytes int64  `json:"downloadBytes,omitempty"`
	DiskBytes     int64  `json:"diskBytes,omitempty"`
	MemoryBytes   int64  `json:"memoryBytes,omitempty"`
	Destructive   bool   `json:"destructive,omitempty"`
	// Contributor is who added the effect when it wasn't the requested
	// change itself; the panel fills it in for what a hook adds.
	Contributor string `json:"contributor,omitempty"`
}

// HealthCheck confirms that an action's steps worked.
type HealthCheck struct {
	Name string `json:"name"`
	// Type is http, tcp, unit, dns or tls.
	Type   string `json:"type"`
	Target string `json:"target"`
	Expect string `json:"expect,omitempty"`
	// Timeout is how long the check keeps trying, in nanoseconds.
	Timeout int64 `json:"timeout,omitempty"`
}

// Step is one agent operation, as plans list them.
type Step struct {
	Op    string          `json:"op"`
	Title string          `json:"title,omitempty"`
	Input json.RawMessage `json:"input"`
}

// Result is what an agent operation changed.
type Result struct {
	Changed bool     `json:"changed"`
	Effects []Effect `json:"effects,omitempty"`
}

// StepResult is what one step of a plan returned.
type StepResult struct {
	Step   Step            `json:"step"`
	Result *Result         `json:"result,omitempty"`
	Output json.RawMessage `json:"output,omitempty"`
}

// ResourceChange is one change of a change set.
type ResourceChange struct {
	Op   string `json:"op"`
	Kind string `json:"kind"`
	ID   string `json:"id"`
	// Scope is who the resource belongs to.
	Scope Scope `json:"scope"`
	// Server is the cluster server the resource is on; empty for the
	// panel's own.
	Server string `json:"server,omitempty"`
	// Action and Input are the action a change takes, and its input.
	Action string          `json:"action,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	// Before and After are the settings before and after the change, as
	// far as the add-on may read them. Secret fields hold references.
	Before       json.RawMessage   `json:"before,omitempty"`
	After        json.RawMessage   `json:"after,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	LabelsBefore map[string]string `json:"labelsBefore,omitempty"`
	Diff         []FieldDiff       `json:"diff,omitempty"`
	Revision     int64             `json:"revision,omitempty"`
	Source       Source            `json:"source"`
	// State is how far carrying out the change got: started while it runs
	// or after it failed, done once it is in place; empty until it starts.
	State  string          `json:"state,omitempty"`
	Steps  []Step          `json:"steps,omitempty"`
	Checks []HealthCheck   `json:"checks,omitempty"`
	Output json.RawMessage `json:"output,omitempty"`
}

// Contribution is what a hook or add-on added to a change set.
type Contribution struct {
	Source  Source `json:"source"`
	Summary string `json:"summary"`
	Changes []int  `json:"changes,omitempty"`
	Effects []int  `json:"effects,omitempty"`
}

// Conflict is a field two contributors change.
type Conflict struct {
	Resource string   `json:"resource"`
	Path     string   `json:"path"`
	Sources  []Source `json:"sources"`
	Message  string   `json:"message"`
}

// Estimate is what applying a change set costs, all told.
type Estimate struct {
	DownloadBytes int64 `json:"downloadBytes"`
	DiskBytes     int64 `json:"diskBytes"`
	MemoryBytes   int64 `json:"memoryBytes"`
}

// Snapshot is a snapshot taken before a change set was applied.
type Snapshot struct {
	Source string `json:"source"`
	Path   string `json:"path"`
}

// ChangeSet is a set of changes as the change pipeline plans, previews and
// applies it.
type ChangeSet struct {
	ID            string           `json:"id"`
	Title         string           `json:"title"`
	Actor         *Actor           `json:"actor,omitempty"`
	Changes       []ResourceChange `json:"changes"`
	Effects       []Effect         `json:"effects"`
	Contributions []Contribution   `json:"contributions,omitempty"`
	Conflicts     []Conflict       `json:"conflicts,omitempty"`
	// Risk is read, low, medium, high or critical.
	Risk      string     `json:"risk"`
	Estimate  Estimate   `json:"estimate"`
	Snapshot  bool       `json:"snapshot,omitempty"`
	Snapshots []Snapshot `json:"snapshots,omitempty"`
	DryRun    bool       `json:"dryRun,omitempty"`
	// State is planned, applying, applied, failed or undone.
	State        string     `json:"state"`
	Job          string     `json:"job,omitempty"`
	Error        string     `json:"error,omitempty"`
	UndoOf       string     `json:"undoOf,omitempty"`
	ChangedSince []string   `json:"changedSince,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	AppliedAt    *time.Time `json:"appliedAt,omitempty"`
}

// ConfigPatch is the generated configuration of a service, which system
// hooks patch.
type ConfigPatch struct {
	Service string         `json:"service"`
	Config  map[string]any `json:"config"`
}

// Hook kinds, as calls and manifests name them.
const (
	KindObserve  = "observe"
	KindValidate = "validate"
	KindModify   = "modify"
	KindSystem   = "system"
)

// HookCall is what the panel posts to /hooks/{point}.
type HookCall struct {
	Point     string     `json:"point"`
	Kind      string     `json:"kind"`
	Actor     *Actor     `json:"actor,omitempty"`
	ChangeSet *ChangeSet `json:"changeSet,omitempty"`
	// Change is, for validate hooks, the index of the change to decide on.
	Change *int `json:"change,omitempty"`
	// Changes are, for modify and observe hooks, the indexes of the changes
	// the point is about.
	Changes []int           `json:"changes,omitempty"`
	Config  *ConfigPatch    `json:"config,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// HookReply is a hook's answer.
type HookReply struct {
	Deny      bool           `json:"deny,omitempty"`
	Reason    string         `json:"reason,omitempty"`
	ChangeSet *ChangeSet     `json:"changeSet,omitempty"`
	Config    map[string]any `json:"config,omitempty"`
}

// Health is an add-on's answer to GET /health.
type Health struct {
	// Status is ok when the add-on can take calls, or degraded.
	Status     string `json:"status"`
	Version    string `json:"version"`
	APIVersion string `json:"apiVersion"`
}

// ProvideCall is what the panel posts to /provide/{capability}/{method}:
// the provider's settings, as an admin saved them with its secret filled
// in, and what the method takes.
type ProvideCall struct {
	Input struct {
		Settings json.RawMessage `json:"settings"`
		Input    json.RawMessage `json:"input"`
	} `json:"input"`
}

// KindResource is a resource of a kind the add-on adds.
type KindResource struct {
	ID         string            `json:"id"`
	Kind       string            `json:"kind"`
	Scope      Scope             `json:"scope"`
	Labels     map[string]string `json:"labels,omitempty"`
	Generation int64             `json:"generation"`
	Spec       json.RawMessage   `json:"spec"`
	Status     json.RawMessage   `json:"status,omitempty"`
	// Deleted is set while the resource is deleted: the plan removes what
	// earlier plans wrote, and applying undoes what the add-on did for it.
	Deleted bool `json:"deleted,omitempty"`
}

// KindAction is an action of a resource, to plan or apply.
type KindAction struct {
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input,omitempty"`
}

// KindCall is what the panel posts to /kinds/{kind}/plan and
// /kinds/{kind}/apply.
type KindCall struct {
	Resource KindResource `json:"resource"`
	Action   *KindAction  `json:"action,omitempty"`
	// Dir is the only directory the plan's steps may touch, which the
	// add-on can read.
	Dir string `json:"dir"`
	// Results are, for apply, what each step of the plan returned.
	Results []StepResult `json:"results,omitempty"`
}

// KindPlan is a plan of a resource: the agent operations to run, and what
// applying does beyond them, for the preview.
type KindPlan struct {
	Steps   []Step   `json:"steps,omitempty"`
	Effects []Effect `json:"effects,omitempty"`
	// Spec is, for an action that changes the resource's settings, its new
	// settings.
	Spec json.RawMessage `json:"spec,omitempty"`
}

// KindApplied is the answer once a plan's steps have run.
type KindApplied struct {
	// Status is the kind's own status fields.
	Status map[string]any `json:"status,omitempty"`
	// Output is what an action returned.
	Output json.RawMessage `json:"output,omitempty"`
}

// Problem is an error answer, as RFC 9457 problem details.
type Problem struct {
	Type     string         `json:"type,omitempty"`
	Title    string         `json:"title,omitempty"`
	Status   int            `json:"status,omitempty"`
	Detail   string         `json:"detail,omitempty"`
	Instance string         `json:"instance,omitempty"`
	Code     string         `json:"code"`
	Params   map[string]any `json:"params,omitempty"`
	Errors   []FieldProblem `json:"errors,omitempty"`
}

// FieldProblem is a problem with one field of a request.
type FieldProblem struct {
	Code     string          `json:"code"`
	Message  string          `json:"message"`
	Location string          `json:"location,omitempty"`
	Params   map[string]any  `json:"params,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
}

// Headers the panel sends with its calls.
const (
	// HeaderAPI is the hook API version the panel speaks.
	HeaderAPI = "Racksail-Hook-API"
	// HeaderActor is who asks for a route or screen, as JSON.
	HeaderActor = "Racksail-Actor"
	// HeaderRequestID is the ID of the panel request a route or screen
	// request comes from.
	HeaderRequestID = "Racksail-Request-Id"
	// HeaderFrameBase is the address of the frame a screen shows in.
	HeaderFrameBase = "Racksail-Frame-Base"
	// HeaderNonce is the nonce a screen's inline scripts run with.
	HeaderNonce = "Racksail-Nonce"
)
