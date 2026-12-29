package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Risk ranks how much harm an operation can do. It decides how changes are
// confirmed in the UI and whether the assistant may apply them on its own.
type Risk string

// Risk levels, from harmless to dangerous.
const (
	// RiskRead operations change nothing.
	RiskRead Risk = "read"
	// RiskLow changes are reversible and limited to the resource itself.
	RiskLow Risk = "low"
	// RiskMedium changes are reversible but visible, such as a restart.
	RiskMedium Risk = "medium"
	// RiskHigh changes delete data or affect many resources.
	RiskHigh Risk = "high"
	// RiskCritical changes can lock people out or take the server down.
	RiskCritical Risk = "critical"
)

var riskRank = map[Risk]int{RiskRead: 0, RiskLow: 1, RiskMedium: 2, RiskHigh: 3, RiskCritical: 4}

// Valid reports whether r is a known risk level.
func (r Risk) Valid() bool { _, ok := riskRank[r]; return ok }

// Rank orders risk levels from 0 (read) to 4 (critical).
func (r Risk) Rank() int { return riskRank[r] }

// MaxRisk returns the higher of two risk levels.
func MaxRisk(a, b Risk) Risk {
	if b.Rank() > a.Rank() {
		return b
	}
	return a
}

// Action is an operation on a resource beyond create, update and delete,
// such as deploying a site or scrubbing a pool. Actions become API operations
// (POST .../{id}/actions/<name>), CLI commands, assistant tools, hook points
// and events.
type Action struct {
	// Name is lowercase words joined by underscores, for example "deploy".
	Name string
	// Title is the label shown on buttons and in menus.
	Title string
	// ChangeTitle titles a change that runs the action, for a title the
	// kind's name can't follow, such as "Add a disk". When empty, the
	// change is the title and the kind's name, as in "Deploy site", if the
	// title is a single word, and the summary otherwise. Every action of
	// the panel's own whose title is more than a verb has one.
	ChangeTitle string
	// Summary is one line for API docs, CLI help and assistant tools.
	Summary string
	// Description explains what the action does and when to use it.
	Description string
	Risk        Risk
	// Past is the past tense used in event names ("deployed" gives
	// web.site.deployed). When empty it is derived from Name.
	Past string
	// Input is a zero value of the action's input type, or nil when the action
	// takes no input. Its JSON Schema documents and validates requests.
	Input any
	// Output is a zero value of the action's result type, or nil.
	Output any
	// Long actions run as a job; the API answers 202 with the job id.
	Long bool
	// Destructive actions need a typed confirmation in the UI.
	Destructive bool
	// Reversible actions can be undone with a new change set, which lets the
	// assistant apply them when auto-approve is on.
	Reversible bool
	// Confirms says that the action checks whether what its change set did
	// works, as an installation's health checks do. One that ends a request
	// runs after what hooks add to the request too, since what it checks
	// may need that: an app that is checked at its own address needs the
	// publication its module's hook adds.
	Confirms bool
	// StopsServer says that the action restarts the server or shuts it
	// down. It happens when it is asked for or not at all: its change set
	// waits behind no other, isn't carried out late when the panel stopped
	// before it began, and a schedule that came while the server was off
	// leaves it out. It counts as done once its steps have run, since the
	// panel goes down with the server moments later.
	StopsServer bool
}

// EventName returns the event emitted after the action succeeds on kind.
func (a Action) EventName(kind string) string {
	past := a.Past
	if past == "" {
		past = pastTense(a.Name)
	}
	return kind + "." + past
}

// Index declares a spec field that the store indexes, so lists can filter on
// it, sort by it and search it, and, when Unique is set, two resources can't
// share a value.
type Index struct {
	// Name identifies the index in queries, for example "domain". It is a
	// camelCase word, and lists take it as a query parameter of its own.
	Name string
	// Path is the field path in the spec, with dots for nested objects. When
	// the field is an array every element is indexed.
	Path string
	// Unique rejects a second resource with the same value.
	Unique bool
	// PerScope makes uniqueness apply within each owner instead of across the
	// whole installation.
	PerScope bool
	// Fold compares values case-insensitively, as for domain names.
	Fold bool
	// Conflict is the error returned when a unique value is taken. Its message
	// can use {value}. When nil, core.already_exists is used.
	Conflict *i18n.Def
	// Adopt lets a catalog item's install take over the resource that holds
	// a unique value its recipe's resource would hold, rather than fail on
	// it, as a runtime item does with the runtime a site installed first.
	Adopt bool
}

// UIHints tell the generic screens how to present a kind until the module
// ships a custom screen.
type UIHints struct {
	// Icon is a lucide icon name, for example "globe".
	Icon string `json:"icon,omitempty" doc:"The Lucide icon the screens show the kind with, such as globe"`
	// TitleField is the spec path shown as the resource's title.
	TitleField string `json:"titleField,omitempty" doc:"The spec field that names a resource in lists and headings"`
	// SubtitleField is the spec path shown under the title.
	SubtitleField string               `json:"subtitleField,omitempty" doc:"The spec field shown under the title"`
	Columns       []Column             `json:"columns,omitempty" doc:"The columns of the list screen, in order"`
	Groups        []FieldGroup         `json:"groups,omitempty" doc:"Fields the form shows together, under a heading"`
	Fields        map[string]FieldHint `json:"fields,omitempty" doc:"How the form shows each field, by its path in the spec"`
	// Hidden kinds get no generic screen or navigation entry.
	Hidden bool `json:"hidden,omitempty" doc:"Whether the kind gets no generic screens, as when its module shows it on screens of its own"`
}

// Column is a column in the generic list screen.
type Column struct {
	Field string `json:"field" doc:"What the column shows: a path into the resource, such as spec.domains or status.phase"`
	// Format is one of text, date, bytes, duration, status, badge or link.
	Format string `json:"format,omitempty" enum:"text,date,bytes,duration,status,badge,link" doc:"How the value is shown: text, date, bytes, duration, status, badge or link"`
}

// columnFormats are the formats a list's column can show its value in.
var columnFormats = []string{"", "text", "date", "bytes", "duration", "status", "badge", "link"}

// FieldGroup groups fields on the generic form.
type FieldGroup struct {
	Name     string   `json:"name" doc:"The group's heading on the form"`
	Fields   []string `json:"fields" doc:"The paths of the fields in the group, in order"`
	Advanced bool     `json:"advanced,omitempty" doc:"Whether the group starts folded away, as settings few people change"`
}

// FieldHint adjusts how one field is shown on the generic form.
type FieldHint struct {
	// Widget overrides the default input, for example textarea, code, password,
	// select, toggle, size, duration or resource.
	Widget      string `json:"widget,omitempty" doc:"The input the form uses instead of the type's own, such as textarea, code, password, select, toggle, size, duration or resource"`
	Placeholder string `json:"placeholder,omitempty" doc:"What the empty input shows as an example"`
	Advanced    bool   `json:"advanced,omitempty" doc:"Whether the field starts folded away, as a setting few people change"`
	// Sensitive fields hold secrets. Their value is a reference to one of
	// the resource's own secrets (a secrets.Ref), never the secret itself:
	// values arrive in a change's Secrets, and change sets show the field
	// redacted.
	Sensitive bool `json:"sensitive,omitempty" doc:"Whether the field holds a secret: its value is a reference to one of the resource's secrets, set through a change's secrets and never shown"`
	// CreateOnly fields can be set on create and are read-only afterwards.
	CreateOnly bool `json:"createOnly,omitempty" doc:"Whether the field is only set when the resource is created, and read-only after"`
	Order      int  `json:"order,omitempty" doc:"Where the field comes on the form; lower first"`
	// Kind is the kind of the resources a field with the resource widget
	// names by ID, such as databases.database, so forms can offer them to
	// choose from. Without it, forms take the ID as text.
	Kind string `json:"kind,omitempty" doc:"For the resource widget, the kind of the resources the field names by ID, which the form offers to choose from"`
}

// Backup says whether resources of the kind are covered by backups, restores
// and the portable account archive. Every kind is covered unless it opts out
// with a reason; what data belongs to a resource is contributed by its module.
type Backup struct {
	Exclude bool
	Reason  string
	// SettingsOnly says a resource's settings, which backups keep with
	// every resource, are all there is of it to keep: what it makes outside
	// the store, such as configuration, units or downloaded software, is
	// made again from them, so its module contributes no data for it. A
	// kind says so, has its data contributed or opts out, so one whose
	// data nobody contributes can't pass for one that has none.
	SettingsOnly bool
	// ArchiveExclude leaves the data of an account's resources of the kind
	// out of the portable account archive, which still lists their
	// settings, while backups and restores take it; ArchiveReason says why.
	// A kind whose module contributes data and that an account can own is
	// exported by its module's archive contribution unless it says so.
	ArchiveExclude bool
	ArchiveReason  string
}

// Risks gives the risk of creating, updating and deleting resources of a
// kind. Empty fields default to low, low and high.
type Risks struct {
	Create Risk
	Update Risk
	Delete Risk
}

// KindInfo describes a kind. Modules fill it in once, when they define the
// kind; everything generated for the kind is derived from it.
type KindInfo struct {
	// Name is <module>.<name> in lowercase, for example "web.site".
	Name string
	// Prefix is the TypeID prefix, short and unique, for example "site".
	Prefix string
	Scope  ScopeLevel
	// Levels are further levels resources of the kind may be owned at,
	// for kinds whose resources belong wherever they're made, as users
	// belong to the server, a reseller or an account.
	Levels []ScopeLevel
	// Title is the singular display name, "Site".
	Title string
	// Plural is lowercase and used in API paths: /api/v1/web/sites.
	Plural string
	// Description is written for people: it documents the API, labels CLI
	// help and describes assistant tools.
	Description string
	Actions     []Action
	Indexes     []Index
	Risks       Risks
	UI          UIHints
	Backup      Backup
	// Singleton kinds have at most one resource per scope, like settings.
	Singleton bool
	// Confirm asks people in the panel to confirm it's them before they
	// change resources of the kind, whatever the change's risk, as for
	// users and how everyone signs in.
	Confirm bool
	// ConfirmCreate names a string field of the spec, such as name, whose
	// value whoever creates a resource of the kind types again when
	// creating it removes data, as making a pool formats its disks. The
	// change pipeline refuses such a create without it, from the panel's
	// pages, the API and the racksail command alike.
	ConfirmCreate string
	// Leads says that what a change set changes with a resource of the
	// kind waits for that resource's change, which comes first, as what an
	// install or an upgrade makes waits for its installation (a reconcile
	// gate holds it back meanwhile). An undo puts such a resource back
	// first too, rather than last, or what waits for it would wait for
	// the undo's own revert of it.
	Leads bool
}

// OwnedAt reports whether resources of the kind may be owned at level.
func (k *KindInfo) OwnedAt(level ScopeLevel) bool {
	return level == k.Scope || slices.Contains(k.Levels, level)
}

// TitleOf is what a resource of the kind is called in messages: the value
// of the kind's title field in its spec, the first one when the field is a
// list, or else its ID.
func (k *KindInfo) TitleOf(id ID, spec json.RawMessage) string {
	if k.UI.TitleField == "" {
		return string(id)
	}
	var v any
	if json.Unmarshal(spec, &v) != nil {
		return string(id)
	}
	for _, key := range strings.Split(k.UI.TitleField, ".") {
		fields, _ := v.(map[string]any)
		v = fields[key]
	}
	if list, ok := v.([]any); ok && len(list) > 0 {
		v = list[0]
	}
	if name, ok := v.(string); ok && name != "" {
		return name
	}
	return string(id)
}

// levelsText says where resources of the kind are owned, for messages.
func (k *KindInfo) levelsText() string {
	levels := append([]ScopeLevel{k.Scope}, k.Levels...)
	parts := make([]string, len(levels))
	for i, l := range levels {
		parts[i] = string(l)
	}
	if len(parts) == 1 {
		return parts[0] + " level"
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " or " + parts[len(parts)-1] + " level"
}

// Module returns the module part of the kind name.
func (k *KindInfo) Module() string {
	module, _, _ := strings.Cut(k.Name, ".")
	return module
}

// Path is where the API serves the kind's operations, below /api/v1:
// <module>/<plural>, such as web/sites.
func (k *KindInfo) Path() string { return k.Module() + "/" + k.Plural }

// TypeName names the kind's schemas and operations: web.site gives WebSite
// and mail.mailbox_alias gives MailMailboxAlias.
func (k *KindInfo) TypeName() string {
	return camel(strings.FieldsFunc(k.Name, func(r rune) bool { return r == '.' || r == '_' || r == '-' })...)
}

// OperationID is the ID of an operation the API generates for the kind:
// list, get, create, update, delete or history, or the name of one of its
// actions. web.site's are listWebSites, getWebSite, createWebSite,
// updateWebSite, deleteWebSite, getWebSiteHistory and, for its deploy
// action, deployWebSite.
func (k *KindInfo) OperationID(operation string) string {
	name := k.TypeName()
	switch operation {
	case "list":
		return "list" + camel(k.Module(), k.Plural)
	case "get", "create", "update", "delete":
		return operation + name
	case "history":
		return "get" + name + "History"
	}
	id := camel(operation)
	if id == "" {
		return name
	}
	return strings.ToLower(id[:1]) + id[1:] + name
}

// OperationIDs lists the IDs of every operation the API generates for the
// kind, which no other kind's may share.
func (k *KindInfo) OperationIDs() []string {
	ops := []string{"list", "get", "create", "update", "delete", "history"}
	for _, a := range k.Actions {
		ops = append(ops, a.Name)
	}
	out := make([]string, len(ops))
	for i, op := range ops {
		out[i] = k.OperationID(op)
	}
	return out
}

// camel joins words, each starting with a capital letter, splitting them
// further at dots, underscores, hyphens and spaces.
func camel(words ...string) string {
	var b strings.Builder
	for _, w := range words {
		for _, part := range strings.FieldsFunc(w, func(r rune) bool { return r == '.' || r == '_' || r == '-' || r == ' ' }) {
			b.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
	}
	return b.String()
}

// Action returns the declared action with the given name.
func (k *KindInfo) Action(name string) (Action, bool) {
	for _, a := range k.Actions {
		if a.Name == name {
			return a, true
		}
	}
	return Action{}, false
}

// Kind is the untyped view of a defined kind, used by generic code such as
// the API server, the change pipeline and the hook registry.
type Kind interface {
	Info() *KindInfo
	// SpecType and StatusType are the Go types of the spec and status.
	SpecType() reflect.Type
	StatusType() reflect.Type
	// Default fills defaults into the spec of a new resource, and into the
	// new settings an update gives one, whose Revision then isn't zero.
	Default(ctx context.Context, r *Resource) error
	// Validate checks a resource. old is nil on create.
	Validate(ctx context.Context, r, old *Resource) error
	// Err reports a problem with the kind's definition.
	Err() error
}

// SchemaKind is a kind whose settings are described by JSON Schema
// documents rather than Go types, as the kinds add-ons add are. Such kinds
// come and go while the panel runs, so the API serves them through
// operations of their own rather than generating some for each.
type SchemaKind interface {
	Kind
	// SpecSchema and StatusSchema are standalone JSON Schema documents.
	SpecSchema() json.RawMessage
	StatusSchema() json.RawMessage
	// InputSchema is the JSON Schema of an action's input, or nil when it
	// takes none.
	InputSchema(action string) json.RawMessage
}

// OwnersKind is a kind whose resources keep on the server what
// capabilities make for resources of other kinds, such as the firewall
// openings of an app, which grants elsewhere don't reach.
type OwnersKind interface {
	// ChangeOwners returns the resources a change of one of its resources
	// is for, from old, nil when it is created, to r, deleted when it is
	// deleted, and false when the change does more than keep what they
	// asked for.
	ChangeOwners(r, old *Resource) ([]ID, bool)
}

// KindOf is a kind with spec type S and status type T. T must embed Status.
type KindOf[S, T any] struct {
	info KindInfo
	err  error
	// spec is the JSON Schema of S, generated the first time a resource of
	// the kind is checked: every process defines every kind, and most never
	// check a resource of most kinds, the agent and the console none.
	spec      func() (*huma.Schema, error)
	defaults  func(ctx context.Context, obj *Object[S, T]) error
	validator func(ctx context.Context, obj, old *Object[S, T]) error
	owners    func(obj, old *Object[S, T]) ([]ID, bool)
}

// Define describes a kind. It is meant for package-level variables in a
// module:
//
//	var Site = store.Define[SiteSpec, SiteStatus](store.KindInfo{
//		Name: "web.site", Prefix: "site", Scope: store.ScopeAccount,
//		Title: "Site", Plural: "sites",
//		Description: "A website served by the edge.",
//	})
//
// Problems with the definition are reported by Err and refuse registration,
// so a broken kind stops the binary at startup and fails the tests. The
// JSON Schemas of the spec and of the actions' inputs are generated when
// they're first needed, and a spec Huma can't describe refuses the
// resources then; test binaries generate them here, so such a kind fails
// the tests too.
func Define[S, T any](info KindInfo) *KindOf[S, T] {
	k := &KindOf[S, T]{info: info}
	if k.info.Risks.Create == "" {
		k.info.Risks.Create = RiskLow
	}
	if k.info.Risks.Update == "" {
		k.info.Risks.Update = RiskLow
	}
	if k.info.Risks.Delete == "" {
		k.info.Risks.Delete = RiskHigh
	}
	errs := []error{checkKind(&k.info, reflect.TypeFor[S](), reflect.TypeFor[T]())}
	k.spec = sync.OnceValues(func() (*huma.Schema, error) {
		s, err := generateSchema(reflect.TypeFor[S](), k.info.Title+"Spec")
		if err != nil {
			return nil, fmt.Errorf("kind %q: %w", info.Name, err)
		}
		return s, nil
	})
	// The schemas are generated when they're first needed, but a test
	// binary generates them here, so a kind whose types Huma can't describe
	// fails the tests of every package that defines or imports it.
	check := testing.Testing()
	if check {
		if _, err := k.spec(); err != nil {
			errs = append(errs, err)
		}
	}
	for _, a := range k.info.Actions {
		if a.Input == nil {
			continue
		}
		if t := reflect.TypeOf(a.Input); t.Kind() != reflect.Struct {
			errs = append(errs, fmt.Errorf("kind %q: action %q: the input must be a struct, not %s", info.Name, a.Name, t))
		} else if check {
			if _, err := generateSchema(t, a.Name+"Input"); err != nil {
				errs = append(errs, fmt.Errorf("kind %q: action %q: %w", info.Name, a.Name, err))
			}
		}
	}
	k.err = errors.Join(errs...)
	return k
}

// CheckInfo reports the problems Define finds in a kind's description, for
// kinds whose settings are described by JSON Schema rather than Go types.
func CheckInfo(info *KindInfo) error { return checkKind(info, reflect.TypeFor[struct{}](), statusType) }

// WithDefaults sets the function that fills defaults on create, and on
// updates that give new settings: those find the resource's Revision set,
// so a default that only suits a new resource, such as where to place it,
// can leave them be.
func (k *KindOf[S, T]) WithDefaults(fn func(ctx context.Context, obj *Object[S, T]) error) *KindOf[S, T] {
	k.defaults = fn
	return k
}

// WithValidator sets the kind's own validation. old is nil on create.
func (k *KindOf[S, T]) WithValidator(fn func(ctx context.Context, obj, old *Object[S, T]) error) *KindOf[S, T] {
	k.validator = fn
	return k
}

// WithOwners says which resources a change of one of the kind's resources
// is for, for a server kind that keeps what capabilities make for others,
// as OwnersKind describes. old is nil on create, and obj is deleted on
// delete. The change pipeline then lets a module's hook add such a change
// to the request of someone who changes those resources, accounts' or
// resellers' own, with their own grants, though not the kind itself
// (decision D8). The kind's module keeps what it makes for an owner from
// reaching anything of another's, and removes it when the owner goes.
func (k *KindOf[S, T]) WithOwners(fn func(obj, old *Object[S, T]) ([]ID, bool)) *KindOf[S, T] {
	k.owners = fn
	return k
}

// ChangeOwners implements OwnersKind, answering false for a kind that
// didn't say whom its resources are for.
func (k *KindOf[S, T]) ChangeOwners(r, old *Resource) ([]ID, bool) {
	if k.owners == nil || r == nil {
		return nil, false
	}
	obj, err := k.Decode(r)
	if err != nil {
		return nil, false
	}
	var prev *Object[S, T]
	if old != nil {
		if prev, err = k.Decode(old); err != nil {
			return nil, false
		}
	}
	return k.owners(obj, prev)
}

// Info returns the kind's description.
func (k *KindOf[S, T]) Info() *KindInfo { return &k.info }

// Name returns the kind name.
func (k *KindOf[S, T]) Name() string { return k.info.Name }

// SpecType returns the Go type of the spec.
func (k *KindOf[S, T]) SpecType() reflect.Type { return reflect.TypeFor[S]() }

// StatusType returns the Go type of the status.
func (k *KindOf[S, T]) StatusType() reflect.Type { return reflect.TypeFor[T]() }

// Err reports a problem with the definition.
func (k *KindOf[S, T]) Err() error { return k.err }

// New returns a typed object of this kind for scope with the given spec. The
// store assigns the ID when it is created.
func (k *KindOf[S, T]) New(scope Scope, spec S) *Object[S, T] {
	return &Object[S, T]{Meta: Meta{Kind: k.info.Name, Scope: scope}, Spec: spec}
}

// Decode converts a stored resource of this kind to its typed form.
func (k *KindOf[S, T]) Decode(r *Resource) (*Object[S, T], error) {
	if r.Kind != k.info.Name {
		return nil, fmt.Errorf("resource %s is a %s, not a %s", r.ID, r.Kind, k.info.Name)
	}
	obj := &Object[S, T]{Meta: r.Meta}
	if len(r.Spec) > 0 {
		if err := json.Unmarshal(r.Spec, &obj.Spec); err != nil {
			return nil, fmt.Errorf("decoding spec of %s: %w", r.ID, err)
		}
	}
	if len(r.Status) > 0 {
		if err := json.Unmarshal(r.Status, &obj.Status); err != nil {
			return nil, fmt.Errorf("decoding status of %s: %w", r.ID, err)
		}
	}
	return obj, nil
}

// Encode converts a typed object to a resource for storing.
func (k *KindOf[S, T]) Encode(obj *Object[S, T]) (*Resource, error) {
	spec, err := json.Marshal(obj.Spec)
	if err != nil {
		return nil, fmt.Errorf("encoding spec: %w", err)
	}
	status, err := json.Marshal(obj.Status)
	if err != nil {
		return nil, fmt.Errorf("encoding status: %w", err)
	}
	r := &Resource{Meta: obj.Meta, Spec: spec, Status: status}
	r.Kind = k.info.Name
	return r, nil
}

// Get reads one resource of this kind. A resource of another kind is
// reported as not found, as when an ID for one kind is passed where another
// is expected.
func (k *KindOf[S, T]) Get(ctx context.Context, rd Reader, id ID) (*Object[S, T], error) {
	r, err := rd.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Kind != k.info.Name {
		return nil, ErrNotFound.New("what", string(id))
	}
	return k.Decode(r)
}

// List reads a page of resources of this kind. The query's Kind is set for
// the caller.
func (k *KindOf[S, T]) List(ctx context.Context, rd Reader, q Query) ([]*Object[S, T], string, error) {
	q.Kind = k.info.Name
	page, err := rd.List(ctx, q)
	if err != nil {
		return nil, "", err
	}
	out := make([]*Object[S, T], 0, len(page.Items))
	for _, r := range page.Items {
		obj, err := k.Decode(r)
		if err != nil {
			return nil, "", err
		}
		out = append(out, obj)
	}
	return out, page.Next, nil
}

// Default implements Kind.
func (k *KindOf[S, T]) Default(ctx context.Context, r *Resource) error {
	if k.defaults == nil {
		return nil
	}
	schema, err := k.spec()
	if err != nil {
		return err
	}
	// Decoding drops the fields S doesn't have, so a misspelled one would
	// be gone before Validate saw it; it is refused here instead, as it is
	// for kinds without defaults. Fields the defaults fill in may still be
	// missing, so only unknown ones count yet.
	fields := validateDocument(schema, r.Spec, "spec")
	if unknown := slices.DeleteFunc(slices.Clone(fields), func(f i18n.FieldError) bool {
		return f.Code != i18n.ErrUnknownName.Code
	}); len(unknown) > 0 {
		return i18n.Invalid(unknown...)
	}
	obj, err := k.Decode(r)
	if err != nil {
		// A spec whose fields have the wrong types can't be defaulted, so
		// it is refused here, naming the fields, as Validate would.
		if len(fields) > 0 {
			return i18n.Invalid(fields...)
		}
		return i18n.Invalid(i18n.Field("spec", i18n.ErrBadValue, "reason", "the spec doesn't match the kind's schema"))
	}
	if err := k.defaults(ctx, obj); err != nil {
		return err
	}
	spec, err := json.Marshal(obj.Spec)
	if err != nil {
		return err
	}
	r.Spec = keepEmpty(r.Spec, spec)
	return nil
}

// keepEmpty puts back into a spec encoded from S the empty lists and
// objects that the spec it was decoded from gave and the encoding dropped,
// as omitempty does. An empty list says none, where one left out gets the
// kind's default, and an update starts from the settings stored, so
// dropping it would bring the default back with the next change. Where
// both have a value, it looks inside: in objects by key, and in lists of
// the same length item by item.
func keepEmpty(in, out json.RawMessage) json.RawMessage {
	if inMembers, ok := objectMembers(in); ok {
		outMembers, ok := objectMembers(out)
		if !ok {
			return out
		}
		at := make(map[string]int, len(outMembers))
		for i, m := range outMembers {
			at[m.key] = i
		}
		changed := false
		for _, m := range inMembers {
			i, found := at[m.key]
			switch {
			case found:
				if kept := keepEmpty(m.value, outMembers[i].value); !bytes.Equal(kept, outMembers[i].value) {
					outMembers[i].value, changed = kept, true
				}
			case emptyJSON(m.value):
				// A key given twice is put back once.
				at[m.key] = len(outMembers)
				outMembers = append(outMembers, member{key: m.key, value: m.value})
				changed = true
			}
		}
		if !changed {
			return out
		}
		var b bytes.Buffer
		b.WriteByte('{')
		for i, m := range outMembers {
			if i > 0 {
				b.WriteByte(',')
			}
			key, _ := json.Marshal(m.key)
			b.Write(key)
			b.WriteByte(':')
			if err := json.Compact(&b, m.value); err != nil {
				return out
			}
		}
		b.WriteByte('}')
		return b.Bytes()
	}
	var inItems, outItems []json.RawMessage
	if json.Unmarshal(in, &inItems) != nil || json.Unmarshal(out, &outItems) != nil || len(inItems) != len(outItems) {
		return out
	}
	changed := false
	for i := range outItems {
		if kept := keepEmpty(inItems[i], outItems[i]); !bytes.Equal(kept, outItems[i]) {
			outItems[i], changed = kept, true
		}
	}
	if !changed {
		return out
	}
	raw, err := json.Marshal(outItems)
	if err != nil {
		return out
	}
	return raw
}

// member is one member of a JSON object.
type member struct {
	key   string
	value json.RawMessage
}

// objectMembers returns the members of a JSON object in their order; ok is
// false when raw is no object.
func objectMembers(raw json.RawMessage) (members []member, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, _ := tok.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		members = append(members, member{key: key, value: value})
	}
	return members, true
}

// emptyJSON reports whether raw is an empty list or object.
func emptyJSON(raw json.RawMessage) bool {
	v := bytes.TrimSpace(raw)
	if len(v) < 2 || (v[0] != '[' && v[0] != '{') {
		return false
	}
	return len(bytes.TrimSpace(v[1:len(v)-1])) == 0
}

// Previous returns the settings a resource had before the update whose new
// settings obj has, as the change is planned against them, for defaults
// that keep what was chosen once, such as a port or a version, when the new
// settings leave it out. ok is false for a new resource, and when nothing
// says what the resource had.
func Previous[S, T any](ctx context.Context, obj *Object[S, T]) (spec S, ok bool) {
	if obj.Revision == 0 {
		return spec, false
	}
	rd, found := ReaderFrom(ctx)
	if !found {
		return spec, false
	}
	r, err := rd.Get(ctx, obj.ID)
	if err != nil || r.Kind != obj.Kind || json.Unmarshal(r.Spec, &spec) != nil {
		return spec, false
	}
	return spec, true
}

// Validate implements Kind. It checks the scope and labels, then the spec
// against the JSON Schema of S and that it decodes into S, and finally runs
// the kind's own validator.
func (k *KindOf[S, T]) Validate(ctx context.Context, r, old *Resource) error {
	var fields []i18n.FieldError
	if !k.info.OwnedAt(r.Scope.Level) {
		fields = append(fields, i18n.Field("scope.level", i18n.ErrBadValue, "reason", fmt.Sprintf("%s resources are owned at %s", k.info.Title, k.info.levelsText())))
	} else if err := r.Scope.Validate(); err != nil {
		fields = append(fields, i18n.Field("scope", i18n.ErrBadValue, "reason", err.Error()))
	}
	if err := ValidateLabels(r.Labels); err != nil {
		fields = append(fields, i18n.Field("labels", i18n.ErrBadValue, "reason", err.Error()))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	spec, err := k.spec()
	if err != nil {
		return err
	}
	if fields := validateDocument(spec, r.Spec, "spec"); len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	obj, err := k.Decode(r)
	if err != nil {
		return i18n.Invalid(i18n.Field("spec", i18n.ErrBadValue, "reason", "the spec doesn't match the kind's schema"))
	}
	if k.validator == nil {
		return nil
	}
	var prev *Object[S, T]
	if old != nil {
		if prev, err = k.Decode(old); err != nil {
			return err
		}
	}
	return k.validator(ctx, obj, prev)
}

// SensitiveFields lists the spec paths of a kind's sensitive fields, sorted.
func SensitiveFields(info *KindInfo) []string {
	var out []string
	for path, hint := range info.UI.Fields {
		if hint.Sensitive {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

// Sensitive field paths become part of secret names, which are limited to
// 128 characters, so they are kept short and simple.
const maxSensitivePath = 48

var (
	sensitivePathPattern = lazyregexp.New(`^[a-z][a-zA-Z0-9]*(\.[a-z][a-zA-Z0-9]*)*$`)
	kindNamePattern      = lazyregexp.New(`^[a-z][a-z0-9]*\.[a-z][a-z0-9_]*$`)
	pluralPattern        = lazyregexp.New(`^[a-z][a-z0-9-]*$`)
	actionNamePattern    = lazyregexp.New(`^[a-z][a-z0-9_]*$`)
	indexNamePattern     = lazyregexp.New(`^[a-z][a-zA-Z0-9]*$`)
	// Actions named like the operations every kind has would be confused
	// with them, in the API and in hook points.
	reservedActions = map[string]bool{
		"create": true, "update": true, "delete": true, "get": true, "list": true, "read": true,
		"history": true, "fail": true, "drift": true,
	}
	// Verbs of the events every kind emits, which no action may produce.
	reservedEventVerbs = map[string]bool{"created": true, "updated": true, "deleted": true, "failed": true, "drifted": true}
	// Lists take every index as a query parameter, next to these.
	reservedIndexNames = map[string]bool{
		"cursor": true, "limit": true, "sort": true, "scope": true, "label": true, "phase": true, "q": true,
		"fields": true, "includeDeleted": true, "server": true, "id": true, "ids": true,
	}
	statusType = reflect.TypeFor[Status]()
)

func checkKind(info *KindInfo, spec, status reflect.Type) error {
	var errs []error
	bad := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("kind %q: "+format, append([]any{info.Name}, args...)...))
	}
	if !kindNamePattern.MatchString(info.Name) {
		bad("name must be <module>.<name> in lowercase")
	}
	if !ValidPrefix(info.Prefix) || len(info.Prefix) > 16 {
		bad("prefix %q must be up to 16 lowercase letters", info.Prefix)
	}
	if !info.Scope.Valid() {
		bad("unknown scope level %q", info.Scope)
	}
	for i, l := range info.Levels {
		switch {
		case !l.Valid():
			bad("unknown scope level %q", l)
		case l == info.Scope || slices.Contains(info.Levels[:i], l):
			bad("scope level %q is named twice", l)
		}
	}
	if strings.TrimSpace(info.Title) == "" || strings.TrimSpace(info.Description) == "" {
		bad("title and description are required")
	}
	if !pluralPattern.MatchString(info.Plural) {
		bad("plural %q must be lowercase words joined by hyphens", info.Plural)
	}
	if spec.Kind() != reflect.Struct {
		bad("spec type %s must be a struct", spec)
	}
	if status != statusType && !embedsStatus(status) {
		bad("status type %s must embed store.Status", status)
	}
	for _, r := range []Risk{info.Risks.Create, info.Risks.Update, info.Risks.Delete} {
		if !r.Valid() {
			bad("unknown risk %q", r)
		}
	}
	if info.ConfirmCreate != "" && !stringField(spec, info.ConfirmCreate) {
		bad("ConfirmCreate %q must name a string field of the spec", info.ConfirmCreate)
	}
	seen := map[string]bool{}
	emitted := map[string]string{}
	for _, a := range info.Actions {
		verb := strings.TrimPrefix(a.EventName(info.Name), info.Name+".")
		switch {
		case !actionNamePattern.MatchString(a.Name):
			bad("action %q must be lowercase words joined by underscores", a.Name)
		case reservedActions[a.Name]:
			bad("action name %q is reserved", a.Name)
		case seen[a.Name]:
			bad("action %q is declared twice", a.Name)
		case !a.Risk.Valid():
			bad("action %q needs a risk level", a.Name)
		case strings.TrimSpace(a.Summary) == "":
			bad("action %q needs a summary", a.Name)
		case a.Past != "" && !actionNamePattern.MatchString(a.Past):
			bad("action %q: past tense %q must be lowercase words joined by underscores", a.Name, a.Past)
		case reservedEventVerbs[verb]:
			bad("action %q: its event %s.%s is one every kind emits; set Past to another word", a.Name, info.Name, verb)
		case emitted[verb] != "":
			bad("actions %q and %q both emit %s.%s; set Past on one of them", emitted[verb], a.Name, info.Name, verb)
		}
		seen[a.Name] = true
		if emitted[verb] == "" {
			emitted[verb] = a.Name
		}
	}
	indexes := map[string]bool{}
	for _, ix := range info.Indexes {
		switch {
		case ix.Name == "" || ix.Path == "":
			bad("indexes need a name and a path")
		case !indexNamePattern.MatchString(ix.Name):
			bad("index name %q must be a camelCase word", ix.Name)
		case reservedIndexNames[ix.Name]:
			bad("index name %q is taken by a list parameter", ix.Name)
		case indexes[ix.Name]:
			bad("index %q is declared twice", ix.Name)
		}
		indexes[ix.Name] = true
	}
	if info.Backup.Exclude && strings.TrimSpace(info.Backup.Reason) == "" {
		bad("opting out of backups needs a reason")
	}
	switch {
	case info.Backup.ArchiveExclude && strings.TrimSpace(info.Backup.ArchiveReason) == "":
		bad("leaving data out of the account archive needs a reason")
	case !info.Backup.ArchiveExclude && info.Backup.ArchiveReason != "":
		bad("an archive reason is for leaving data out of the account archive, which the kind doesn't")
	case info.Backup.ArchiveExclude && info.Backup.Exclude:
		bad("a kind backups leave out is out of the account archive already")
	case info.Backup.ArchiveExclude && !info.OwnedAt(ScopeAccount):
		bad("only kinds an account can own are in its archive")
	case info.Backup.SettingsOnly && info.Backup.Exclude:
		bad("a kind backups leave out has no settings in them either")
	case info.Backup.SettingsOnly && info.Backup.ArchiveExclude:
		bad("a kind whose settings are all there is of it has no data for the account archive to leave out")
	}
	for _, path := range SensitiveFields(info) {
		if len(path) > maxSensitivePath || !sensitivePathPattern.MatchString(path) {
			bad("sensitive field %q must be a path of camelCase field names joined by dots, at most %d characters", path, maxSensitivePath)
		}
	}
	for _, c := range info.UI.Columns {
		if !slices.Contains(columnFormats, c.Format) {
			// The screens would show the value as it is.
			bad("column %q has the format %q, which isn't text, date, bytes, duration, status, badge or link", c.Field, c.Format)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(info.UI.Fields)) {
		hint := info.UI.Fields[path]
		switch {
		case hint.Kind == "":
		case hint.Widget != "resource":
			bad("field %q names a kind but doesn't show resources", path)
		case !kindNamePattern.MatchString(hint.Kind):
			bad("field %q names %q, which isn't a kind's name", path, hint.Kind)
		}
	}
	return errors.Join(errs...)
}

// stringField reports whether t is a struct with a string field JSON names
// name.
func stringField(t reflect.Type, name string) bool {
	if t.Kind() != reflect.Struct {
		return false
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if tag, _, _ := strings.Cut(f.Tag.Get("json"), ","); tag == name {
			return f.Type.Kind() == reflect.String
		}
	}
	return false
}

func embedsStatus(t reflect.Type) bool {
	if t.Kind() != reflect.Struct {
		return false
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous && f.Type == statusType && f.Tag.Get("json") == "" {
			return true
		}
	}
	return false
}

// irregularPast holds action verbs whose past tense the spelling rules in
// pastOf don't produce. Prefixed forms (rerun, unset, rebuild) are derived
// from these.
var irregularPast = map[string]string{
	"run": "ran", "send": "sent", "build": "built", "set": "set", "put": "put", "begin": "began",
	"do": "done", "wake": "woken", "sleep": "slept", "shut": "shut", "cut": "cut", "freeze": "frozen",
	"spin": "spun", "split": "split", "bind": "bound", "write": "written", "read": "read",
	"make": "made", "take": "taken", "hide": "hidden", "keep": "kept", "hold": "held",
	"feed": "fed", "find": "found", "lead": "led", "quit": "quit", "let": "let", "shed": "shed",
	// Words that look like a prefix and a short verb but aren't.
	"render": "rendered", "reckon": "reckoned",
}

// doublingPast are verbs stressed on their last syllable, which double
// their final consonant although the rules only double one-syllable verbs.
var doublingPast = map[string]bool{
	"submit": true, "commit": true, "permit": true, "omit": true, "emit": true, "admit": true,
	"transmit": true, "transfer": true, "prefer": true, "defer": true, "confer": true, "infer": true,
	"occur": true, "incur": true, "control": true, "patrol": true, "compel": true, "expel": true,
	"propel": true, "equip": true, "forget": true,
}

// verbParticles complete phrasal verbs and stay after the verb: spin_down
// gives spun_down, not down_spun.
var verbParticles = map[string]bool{
	"up": true, "down": true, "on": true, "off": true, "in": true, "out": true,
	"over": true, "back": true, "away": true,
}

// pastTense derives an event verb from an action name, the verb first:
// "deploy" gives "deployed", "reset_password" gives "password_reset" (the
// object moves in front) and "spin_down" gives "spun_down" (particles stay
// behind). Kinds set Action.Past for anything these rules get wrong.
func pastTense(name string) string {
	words := strings.Split(name, "_")
	rest := words[1:]
	var particles []string
	for len(rest) > 0 && verbParticles[rest[0]] {
		particles = append(particles, rest[0])
		rest = rest[1:]
	}
	out := append(append(slices.Clone(rest), pastOf(words[0])), particles...)
	return strings.Join(out, "_")
}

// pastOf puts one verb in the past tense.
func pastOf(verb string) string {
	if past, ok := irregularPast[verb]; ok {
		return past
	}
	for _, prefix := range []string{"re", "un"} {
		if base, ok := strings.CutPrefix(verb, prefix); ok {
			if past, ok := irregularPast[base]; ok {
				return prefix + past
			}
			if doublingPast[base] || doublesFinalConsonant(base) {
				return verb + verb[len(verb)-1:] + "ed"
			}
		}
	}
	switch {
	case strings.HasSuffix(verb, "e"):
		return verb + "d"
	case strings.HasSuffix(verb, "y") && len(verb) > 1 && !isVowel(verb[len(verb)-2]):
		return verb[:len(verb)-1] + "ied"
	case doublingPast[verb] || doublesFinalConsonant(verb):
		return verb + verb[len(verb)-1:] + "ed"
	}
	return verb + "ed"
}

func isVowel(b byte) bool { return strings.IndexByte("aeiou", b) >= 0 }

// doublesFinalConsonant covers short one-vowel verbs like stop, scrub and
// plan, which double their last letter.
func doublesFinalConsonant(v string) bool {
	if len(v) < 3 || len(v) > 5 {
		return false
	}
	vowels := 0
	for i := 0; i < len(v); i++ {
		if isVowel(v[i]) {
			vowels++
		}
	}
	last, mid, before := v[len(v)-1], v[len(v)-2], v[len(v)-3]
	return vowels == 1 && isVowel(mid) && !isVowel(last) && !isVowel(before) && strings.IndexByte("wxy", last) < 0
}
