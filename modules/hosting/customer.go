package hosting

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// State is where an account is in its life as a customer.
type State string

// States of an account.
const (
	// StateActive accounts run as their plan allows.
	StateActive State = "active"
	// StateSuspended accounts keep their data, but their sites show the
	// suspension page, their processes are frozen and their own people
	// can't change anything.
	StateSuspended State = "suspended"
	// StateTerminated accounts are suspended until their data is removed
	// for good, once their retention ends.
	StateTerminated State = "terminated"
)

// SuspensionReason is why an account was suspended.
type SuspensionReason string

// Reasons for a suspension.
const (
	ReasonBilling   SuspensionReason = "billing"
	ReasonOverLimit SuspensionReason = "over_limit"
	ReasonAbuse     SuspensionReason = "abuse"
	ReasonRequested SuspensionReason = "requested"
	ReasonOther     SuspensionReason = "other"
)

var suspensionReasons = []SuspensionReason{ReasonBilling, ReasonOverLimit, ReasonAbuse, ReasonRequested, ReasonOther}

// CustomerSpec is an account's hosting: the plan it is on, where it is
// in its life as a customer, who hears about it and where its billing
// system keeps it.
type CustomerSpec struct {
	Plan store.ID `json:"plan" doc:"The plan the account is on"`
	// State is set by the suspend, unsuspend, terminate and reinstate
	// actions.
	State       State        `json:"state,omitempty" enum:"active,suspended,terminated" doc:"Where the account is in its life as a customer; the suspend, unsuspend, terminate and reinstate actions set it. active when left out"`
	Suspension  *Suspension  `json:"suspension,omitempty" doc:"Why the account is suspended, while it is"`
	Termination *Termination `json:"termination,omitempty" doc:"How long a terminated account's data is kept before it is removed for good"`
	// Throttle is set while the account is slowed down.
	Throttle *Throttle `json:"throttle,omitempty" doc:"Why the account is slowed down, while it is"`
	Contact  Contact   `json:"contact,omitzero" doc:"Who customer emails go to; the account's own people when left out"`
	// Overrides replace the plan's limits for this account.
	Overrides map[string]int64 `json:"overrides,omitempty" doc:"Limits that differ from the plan's for this account, by the name of the meter each caps; 0 allows none"`
	Billing   BillingRef       `json:"billing,omitzero" doc:"Where a billing system keeps the account, as it said when it opened it"`
	Note      string           `json:"note,omitempty" maxLength:"1000" doc:"Notes for the people who run the server and resellers"`
}

// Suspension is why an account is suspended.
type Suspension struct {
	Reason SuspensionReason `json:"reason" enum:"billing,over_limit,abuse,requested,other" doc:"Why the account is suspended: an unpaid bill, a limit it went over, abuse, the customer's own request, or something else"`
	// Message is what visitors of the account's sites and the customer
	// read.
	Message string `json:"message,omitempty" maxLength:"500" doc:"What the customer is told, and visitors of the account's sites read on the suspension page"`
	// Automatic suspensions are lifted by the panel itself once the
	// account is back under its limits.
	Automatic bool `json:"automatic,omitempty" doc:"Whether Racksail suspended the account for going over a limit, and lifts the suspension once it is back under"`
	// Meter is the limit an automatic suspension is about.
	Meter string `json:"meter,omitempty" doc:"The meter whose limit the account went over"`
}

// Termination is how long a terminated account's data is kept.
type Termination struct {
	// RetentionDays count from when the termination was applied.
	RetentionDays int    `json:"retentionDays" minimum:"0" maximum:"3650" doc:"How many days the account's data is kept, suspended, before the account is removed for good"`
	Reason        string `json:"reason,omitempty" maxLength:"500" doc:"Why the account was terminated"`
}

// Throttle is why an account is slowed down.
type Throttle struct {
	// Automatic throttles are lifted by the panel itself once the account
	// is back under its limits.
	Automatic bool   `json:"automatic,omitempty" doc:"Whether Racksail slowed the account down for going over a limit, and lifts it once it is back under"`
	Meter     string `json:"meter,omitempty" doc:"The meter whose limit the account went over"`
	Reason    string `json:"reason,omitempty" maxLength:"500" doc:"Why the account is slowed down, in plain words"`
}

// Contact is who customer emails go to.
type Contact struct {
	Name  string `json:"name,omitempty" maxLength:"128" doc:"The customer's name, which emails greet" example:"Jo Doe"`
	Email string `json:"email,omitempty" maxLength:"254" doc:"Where customer emails go" example:"jo@example.com"`
	// Locale is the language of the customer's emails.
	Locale string `json:"locale,omitempty" doc:"The language of the customer's emails, such as de or pt-BR; English when left out" example:"en"`
}

// BillingRef is where a billing system keeps an account.
type BillingRef struct {
	System   string `json:"system,omitempty" maxLength:"64" doc:"The billing system, such as fossbilling" example:"fossbilling"`
	Customer string `json:"customer,omitempty" maxLength:"128" doc:"The billing system's reference of the customer" example:"1042"`
	Service  string `json:"service,omitempty" maxLength:"128" doc:"The billing system's reference of the service the account is" example:"7781"`
}

// CustomerStatus is what the panel last saw of an account's hosting.
type CustomerStatus struct {
	store.Status
	// State is the state applied on the server.
	State State       `json:"state,omitempty" enum:"active,suspended,terminated" doc:"The state applied on the server"`
	Plan  PlanSummary `json:"plan,omitzero" doc:"The plan, as the account's own people see it"`
	// Limits are the plan's with the account's overrides.
	Limits    map[string]int64 `json:"limits,omitempty" doc:"The limits that apply, by meter: the plan's with the account's overrides"`
	Resources PlanResources    `json:"resources,omitzero" doc:"What the account's slice gets"`
	// Since when the account is in its state, from when it was applied.
	SuspendedAt  *time.Time `json:"suspendedAt,omitempty" doc:"When the account was suspended or terminated"`
	TerminatedAt *time.Time `json:"terminatedAt,omitempty" doc:"When the account was terminated"`
	RemoveAt     *time.Time `json:"removeAt,omitempty" doc:"When a terminated account is removed for good"`
	ThrottledAt  *time.Time `json:"throttledAt,omitempty" doc:"When the account was slowed down"`
	Frozen       bool       `json:"frozen,omitempty" doc:"Whether the account's processes are frozen"`
	Throttled    bool       `json:"throttled,omitempty" doc:"Whether the account is slowed down"`
	Quota        Quota      `json:"quota,omitzero" doc:"How the account's disk space is limited"`
	// Usage is what the account uses of each meter, from the last time it
	// was measured.
	Usage   []UsageLine `json:"usage,omitempty" doc:"What the account uses of each meter, as last measured"`
	UsageAt *time.Time  `json:"usageAt,omitempty" doc:"When the usage was last measured"`
	// Hosts are the names that show the suspension page.
	Hosts []string `json:"hosts,omitempty" doc:"The names whose visitors see the suspension page"`
	// Ports are those the page is at for apps without a host name.
	Ports []int `json:"ports,omitempty" doc:"The ports of the server whose visitors see the suspension page, those of apps without a host name"`
	// Addresses are the IP addresses dedicated to the account.
	Addresses []string `json:"addresses,omitempty" doc:"The IP addresses dedicated to the account"`
}

// PlanSummary is what an account's own people see of its plan, since the
// plan itself belongs to whoever sells it.
type PlanSummary struct {
	ID          store.ID    `json:"id,omitempty" doc:"The plan's ID"`
	Name        string      `json:"name,omitempty" doc:"What the plan is called"`
	Code        string      `json:"code,omitempty" doc:"The plan's code"`
	Features    []string    `json:"features,omitempty" doc:"What the plan turns on"`
	Shell       bool        `json:"shell,omitempty" doc:"Whether the plan gives shell access"`
	Isolation   Isolation   `json:"isolation,omitempty" enum:"sandbox,container,vm" doc:"How strongly the account is kept apart from others"`
	DedicatedIP bool        `json:"dedicatedIp,omitempty" doc:"Whether the plan gives the account an IPv4 address of its own"`
	Backups     PlanBackups `json:"backups,omitzero" doc:"How the account is backed up"`
}

// Quota is how an account's disk space is limited.
type Quota struct {
	LimitBytes int64 `json:"limitBytes,omitempty" doc:"The disk space the account may use, in bytes; none when left out"`
	// Enforced says the kernel enforces it, as a Btrfs quota of the
	// account's subvolume; otherwise the usage checks do.
	Enforced bool   `json:"enforced,omitempty" doc:"Whether the file system enforces the limit, rather than the usage checks alone"`
	Note     string `json:"note,omitempty" doc:"Why the file system doesn't enforce the limit"`
	// Reason is Note as a code the screens translate.
	Reason QuotaReason `json:"reason,omitempty" enum:"no_files,not_btrfs,not_own_subvolume" doc:"Why the file system doesn't enforce the limit, as a code: the account has no files yet, they aren't on Btrfs, or they aren't a subvolume of their own"`
}

// Level is how close usage is to a limit.
type Level string

// Usage levels.
const (
	LevelOK      Level = "ok"
	LevelWarning Level = "warning"
	LevelOver    Level = "over"
)

// UsageLine is an account's usage of one meter.
type UsageLine struct {
	Meter string `json:"meter" doc:"The meter" example:"web.sites"`
	Title string `json:"title" doc:"What the meter measures" example:"Sites"`
	Unit  string `json:"unit" enum:"count,bytes,bytes-per-month,per-hour" doc:"What the meter counts in"`
	Value int64  `json:"value" doc:"The account's usage, in the meter's unit"`
	// Limit is nil when the meter has none.
	Limit   *int64 `json:"limit,omitempty" doc:"The limit, in the meter's unit; left out when there is none"`
	Percent int    `json:"percent,omitempty" doc:"The usage as a percentage of the limit"`
	Level   Level  `json:"level" enum:"ok,warning,over" doc:"ok, warning when the limit is near, or over"`
	// Since is when the usage reached its level.
	Since *time.Time `json:"since,omitempty" doc:"Since when the usage is at its level"`
}

// Actions of customers.
const (
	ActionSuspendAccount   = "suspend"
	ActionUnsuspendAccount = "unsuspend"
	ActionTerminateAccount = "terminate"
	ActionReinstateAccount = "reinstate"
	ActionThrottleAccount  = "throttle"
	ActionUnthrottle       = "unthrottle"
	ActionNotifyCustomer   = "notify"
)

// SuspendInput says why an account is suspended.
type SuspendInput struct {
	Reason  SuspensionReason `json:"reason" enum:"billing,over_limit,abuse,requested,other" doc:"Why the account is suspended"`
	Message string           `json:"message,omitempty" maxLength:"500" doc:"What the customer is told, and visitors of the account's sites read"`
	// Meter makes an over-limit suspension one Racksail lifts itself once
	// the account is back under that meter's limit.
	Meter string `json:"meter,omitempty" doc:"For a suspension for going over a limit, the meter whose limit it is; Racksail lifts such a suspension once the account is back under it"`
}

// TerminateInput says how long a terminated account's data is kept.
type TerminateInput struct {
	RetentionDays int    `json:"retentionDays,omitempty" minimum:"0" maximum:"3650" doc:"How many days the data is kept before the account is removed for good; the module's setting, 30 days unless changed, when left out"`
	Reason        string `json:"reason,omitempty" maxLength:"500" doc:"Why the account is terminated"`
}

// ThrottleInput says why an account is slowed down.
type ThrottleInput struct {
	Reason string `json:"reason,omitempty" maxLength:"500" doc:"Why the account is slowed down"`
	// Meter makes the throttle one Racksail lifts itself once the account
	// is back under that meter's limit.
	Meter string `json:"meter,omitempty" doc:"The meter whose limit the account went over; Racksail lifts such a throttle once the account is back under it"`
}

// Customer emails a person can send again with the notify action.
const (
	EmailWelcome = "welcome"
	EmailMessage = "message"
)

// NotifyInput is an email to send the customer.
type NotifyInput struct {
	Template string `json:"template" enum:"welcome,message" doc:"welcome sends the welcome email again; message sends the subject and body given"`
	Subject  string `json:"subject,omitempty" maxLength:"200" doc:"The subject of a message"`
	Body     string `json:"body,omitempty" maxLength:"10000" doc:"The text of a message"`
}

// NotifyOutput says where the email went.
type NotifyOutput struct {
	Recipients []string `json:"recipients" doc:"The addresses the email was sent to"`
}

// Errors of customers.
var (
	ErrNotSeller      = i18n.Define("hosting.not_seller", http.StatusForbidden, "Only the account's reseller or the server's admins change its hosting.")
	ErrPlanNotOffered = i18n.Define("hosting.plan_not_offered", http.StatusUnprocessableEntity,
		"{plan} isn't a plan this account can be on: {reason, select, missing {there is no such plan} deleting {it is being deleted} "+
			"reseller_plan {it is a reseller's plan, and the account is the server's own customer} not_sold {the account's reseller doesn't sell it} "+
			"retired {it is retired} other {{reason}}}.")
	// ErrWrongState's state is the account's, active, suspended or
	// terminated, or throttled or full_speed for how fast it runs, and its
	// action is the lifecycle action asked for.
	ErrWrongState = i18n.Define("hosting.wrong_state", http.StatusConflict,
		"The account is {state, select, active {active} suspended {suspended} terminated {terminated} throttled {slowed down} full_speed {at full speed} other {{state}}}, "+
			"so it can't be {action, select, suspend {suspended} unsuspend {unsuspended} terminate {terminated} reinstate {reinstated} "+
			"throttle {slowed down} unthrottle {sped up again} other {{action}}}.")
	// ErrAllocation's what is accounts or meter. A meter is named by its
	// meter and title, as meterSelect says, and its limit and total are
	// numbers in its unit, which says how they are written: count,
	// per_hour or bytes, a size with its binary unit beside it, as
	// limitSymbol and totalSymbol.
	ErrAllocation = i18n.Define("hosting.allocation_full", http.StatusUnprocessableEntity,
		"{reseller} may have up to {what, select, accounts {{limit, plural, one {# account} other {# accounts}}} "+
			"other {{unit, select, bytes {{limit, number} {limitSymbol}} per_hour {{limit, number}/h} other {{limit, number}}} of "+meterSelect("title")+"}} "+
			"across its customers, and this would make it {what, select, accounts {{total, number}} "+
			"other {{unit, select, bytes {{total, number} {totalSymbol}} per_hour {{total, number}/h} other {{total, number}}}}}.")
	// ErrLimitReached names the meter by its meter and what, as
	// meterSelect says.
	ErrLimitReached = i18n.Define("hosting.limit_reached", http.StatusUnprocessableEntity,
		"The account's plan allows {limit} of "+meterSelect("what")+", and it has {count}. Choose a bigger plan or remove one first.")
	// ErrAccountReadOnly's state is suspended or terminated.
	ErrAccountReadOnly = i18n.Define("hosting.account_suspended", http.StatusConflict,
		"The account {account} is {state, select, suspended {suspended} terminated {terminated} other {{state}}}, so only its reseller or the server's admins can change it.")
	ErrNoRecipients = i18n.Define("hosting.no_recipients", http.StatusUnprocessableEntity, "The account has no contact email and none of its people has an email address, so there is nobody to write to.")
)

// Customer is hosting.customer.
var Customer = store.Define[CustomerSpec, CustomerStatus](store.KindInfo{
	Name: "hosting.customer", Prefix: "cust", Scope: store.ScopeAccount, Singleton: true,
	Title: "Customer", Plural: "customers",
	Description: "An account as a hosting customer: the plan it is on, whose limits become the kernel limits of its slice, its disk quota and the limits of its sites, " +
		"databases and mail; where it is in its life as a customer, active, suspended or terminated; its usage of each limit; and who customer emails go to. " +
		"An account has one. Its reseller or the server's admins change it; the account's own people can see it.",
	Actions: []store.Action{
		{
			Name: ActionSuspendAccount, Title: "Suspend", Summary: "Suspend the account, keeping its data",
			Description: "Freezes the account's processes, shows the suspension page on its sites and apps, and keeps its own people from changing anything, " +
				"until the account is unsuspended. Its data and settings are kept. The customer is told by email.",
			Risk: store.RiskMedium, Reversible: true, Input: SuspendInput{},
		},
		{
			Name: ActionUnsuspendAccount, Title: "Unsuspend", Summary: "Lift the account's suspension",
			Description: "Thaws the account's processes and serves its sites again. The customer is told by email.",
			Risk:        store.RiskLow, Reversible: true,
		},
		{
			Name: ActionTerminateAccount, Title: "Terminate", Summary: "Close the account, removing it for good once its data retention ends",
			Description: "Suspends the account and keeps its data for the retention period, during which it can be reinstated. " +
				"Once the period ends, the account, everything that belongs to it and its files are removed for good. The customer is told by email.",
			Risk: store.RiskHigh, Destructive: true, Reversible: true, Input: TerminateInput{},
		},
		{
			Name: ActionReinstateAccount, Title: "Reinstate", Summary: "Take back a termination before the account is removed",
			Description: "Brings a terminated account back, active, as long as its data retention hasn't ended. The customer is told by email.",
			Risk:        store.RiskMedium, Reversible: true,
		},
		{
			Name: ActionThrottleAccount, Title: "Slow down", ChangeTitle: "Slow a customer down", Summary: "Slow the account down",
			Description: "Gives the account's processes the CPU time and disk share the plan sets for throttled accounts, until the throttle is lifted. " +
				"Racksail also does this on its own when an account stays over a limit whose plan says throttle.",
			Risk: store.RiskMedium, Reversible: true, Past: "throttled", Input: ThrottleInput{},
		},
		{
			Name: ActionUnthrottle, Title: "Stop slowing down", ChangeTitle: "Stop slowing a customer down", Summary: "Lift the account's throttle",
			Description: "Gives the account back what its plan allows.",
			Risk:        store.RiskLow, Reversible: true, Past: "unthrottled",
		},
		{
			Name: ActionNotifyCustomer, Title: "Email the customer", ChangeTitle: "Email a customer", Summary: "Send the customer an email",
			Description: "Sends the welcome email again, or a message, to the account's contact, or its own people when it has none, " +
				"in their language and signed with the brand of their reseller or the server.",
			Risk: store.RiskLow, Past: "notified", Input: NotifyInput{}, Output: NotifyOutput{},
		},
	},
	Indexes: []store.Index{
		{Name: "plan", Path: "plan"},
		{Name: "state", Path: "state"},
		{Name: "billingService", Path: "billing.service"},
	},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "id-card", TitleField: "contact.name", SubtitleField: "contact.email",
		Columns: []store.Column{
			{Field: "scope.id", Format: "link"}, {Field: "status.plan.name"}, {Field: "spec.state", Format: "badge"}, {Field: "status.phase", Format: "status"},
		},
		Groups: []store.FieldGroup{
			{Name: "Plan", Fields: []string{"plan", "overrides"}},
			{Name: "Customer", Fields: []string{"contact", "billing", "note"}},
			{Name: "State", Fields: []string{"state", "suspension", "termination", "throttle"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"plan":  {Order: 0, Widget: "resource", Kind: "hosting.plan"},
			"note":  {Widget: "textarea", Advanced: true},
			"state": {Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

func init() {
	// The validator reads other customers, so it is set once both exist.
	Customer.WithValidator(validateCustomer)
}

var (
	emailPattern  = lazyregexp.New(`^[^@\s<>()",;:]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)
	localePattern = lazyregexp.New(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
)

// effectiveState is the state a spec asks for.
func (s CustomerSpec) effectiveState() State {
	if s.State == "" {
		return StateActive
	}
	return s.State
}

// Limits returns the limits that apply to an account on plan: the plan's,
// with the account's overrides.
func (s CustomerSpec) Limits(plan PlanSpec) map[string]int64 {
	out := maps.Clone(plan.Limits)
	if out == nil {
		out = map[string]int64{}
	}
	maps.Copy(out, s.Overrides)
	return out
}

func validateCustomer(ctx context.Context, obj, old *store.Object[CustomerSpec, CustomerStatus]) error {
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	s := obj.Spec
	if !s.Plan.Valid() {
		bad("spec.plan", "name a plan by its ID")
	}
	switch s.effectiveState() {
	case StateActive:
		if s.Suspension != nil {
			bad("spec.suspension", "an active account has no suspension; suspend it with the suspend action")
		}
		if s.Termination != nil {
			bad("spec.termination", "an active account has no termination; terminate it with the terminate action")
		}
	case StateSuspended:
		if s.Suspension == nil {
			fields = append(fields, i18n.Field("spec.suspension", i18n.ErrRequired))
		}
		if s.Termination != nil {
			bad("spec.termination", "a suspended account has no termination")
		}
	case StateTerminated:
		if s.Termination == nil {
			fields = append(fields, i18n.Field("spec.termination", i18n.ErrRequired))
		}
	default:
		bad("spec.state", "use active, suspended or terminated")
	}
	if sus := s.Suspension; sus != nil && !slices.Contains(suspensionReasons, sus.Reason) {
		bad("spec.suspension.reason", "use billing, over_limit, abuse, requested or other")
	}
	if c := s.Contact; c.Email != "" && !emailPattern.MatchString(c.Email) {
		bad("spec.contact.email", "use an email address such as jo@example.com")
	}
	if c := s.Contact; c.Locale != "" && !localePattern.MatchString(c.Locale) {
		bad("spec.contact.locale", "use a language tag such as en, de or pt-BR")
	}
	for _, meter := range slices.Sorted(maps.Keys(s.Overrides)) {
		switch {
		case !meterNamePattern.MatchString(meter):
			bad("spec.overrides."+meter, "name a meter as <module>.<meter>, such as web.sites")
		case s.Overrides[meter] < 0:
			bad("spec.overrides."+meter, "a limit can't be negative")
		}
	}
	for path, v := range map[string]string{"spec.billing.system": s.Billing.System, "spec.billing.customer": s.Billing.Customer, "spec.billing.service": s.Billing.Service} {
		if strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			bad(path, "use printable characters only")
		}
	}
	if len(fields) > 0 {
		slices.SortFunc(fields, func(a, b i18n.FieldError) int { return strings.Compare(a.Path, b.Path) })
		return i18n.Invalid(fields...)
	}
	if err := checkSeller(ctx, obj.Scope.ID); err != nil {
		return err
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	acct, err := account.Kind.Get(ctx, rd, obj.Scope.ID)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return i18n.Invalid(i18n.Field("scope.id", i18n.ErrNotFound, "what", "Account "+string(obj.Scope.ID)))
		}
		return err
	}
	changedPlan := old == nil || old.Spec.Plan != s.Plan
	plan, err := Plan.Get(ctx, rd, s.Plan)
	switch {
	case store.ErrNotFound.Is(err):
		return i18n.Invalid(i18n.Field("spec.plan", ErrPlanNotOffered, "plan", string(s.Plan), "reason", "missing"))
	case err != nil:
		return err
	}
	seller := store.ServerScope()
	if acct.Spec.Reseller != "" {
		seller = store.ResellerScope(acct.Spec.Reseller)
	}
	switch {
	case plan.Deleted():
		return i18n.Invalid(i18n.Field("spec.plan", ErrPlanNotOffered, "plan", plan.Spec.Name, "reason", "deleting"))
	case plan.Scope != seller:
		reason := "reseller_plan"
		if seller.Level == store.ScopeReseller {
			reason = "not_sold"
		}
		return i18n.Invalid(i18n.Field("spec.plan", ErrPlanNotOffered, "plan", plan.Spec.Name, "reason", reason))
	case changedPlan && plan.Spec.Retired:
		return i18n.Invalid(i18n.Field("spec.plan", ErrPlanNotOffered, "plan", plan.Spec.Name, "reason", "retired"))
	}
	if acct.Spec.Reseller != "" && (changedPlan || !maps.Equal(s.Overrides, oldOverrides(old))) {
		return checkResellerAllocation(ctx, rd, acct.Spec.Reseller, obj.ID, s)
	}
	return nil
}

func oldOverrides(old *store.Object[CustomerSpec, CustomerStatus]) map[string]int64 {
	if old == nil {
		return nil
	}
	return old.Spec.Overrides
}

// checkSeller makes sure whoever changes an account's hosting may change
// the account itself: its reseller or the server's admins, never the
// account's own people, who would otherwise pick their own plan. It runs in
// the change pipeline, which gives the context the actor and the
// authorizer; without them there is nobody to check.
func checkSeller(ctx context.Context, acct store.ID) error {
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return nil
	}
	az, ok := auth.AuthorizerFrom(ctx)
	if !ok {
		return nil
	}
	if err := az.Authorize(ctx, actor, "core.account.update", auth.Target{Scope: store.AccountScope(acct)}); err != nil {
		return ErrNotSeller.New()
	}
	return nil
}

// checkResellerAllocation keeps a reseller's customers within the
// reseller's allocation: how many accounts it may have, and, unless it may
// oversell, the sum of their plans' limits on each meter it caps.
func checkResellerAllocation(ctx context.Context, rd store.Reader, reseller, self store.ID, spec CustomerSpec) error {
	r, err := Reseller.Get(ctx, rd, reseller)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return nil
		}
		return err
	}
	a := r.Spec.Allocation
	count, totals, err := allocationTotals(ctx, rd, r, allocationChange{customer: self, spec: &spec})
	if err != nil {
		return err
	}
	if a.Accounts > 0 && count > a.Accounts {
		return ErrAllocation.New("reseller", r.Spec.Name, "what", "accounts", "limit", a.Accounts, "total", count)
	}
	if a.Oversell {
		return nil
	}
	for _, meter := range slices.Sorted(maps.Keys(a.Limits)) {
		if totals[meter] > a.Limits[meter] {
			return ErrAllocation.New(allocationParams(r.Spec.Name, meter, a.Limits[meter], totals[meter])...)
		}
	}
	return nil
}

// allocationParams are ErrAllocation's parameters for a meter of a
// reseller's allocation that its customers would add up to more than:
// limit is the allocation's, and total what they would add up to.
func allocationParams(reseller, meter string, limit, total int64) []any {
	unit := newMeterSet().unit(meter)
	return slices.Concat([]any{"reseller", reseller, "what", "meter", "meter", meterKey(meter), "title", meterText(meter), "unit", unitWord(unit)},
		amountParams("limit", unit, limit), amountParams("total", unit, total))
}

// allocationChange is a change that moves what a reseller's customers add
// up to: a customer's new settings, or a plan's new limits. Neither set is
// the customers as they are.
type allocationChange struct {
	customer store.ID
	spec     *CustomerSpec
	plan     store.ID
	planSpec *PlanSpec
}

// allocationTotals counts a reseller's customers and adds up their limits
// on every meter its allocation caps, as a change would leave them.
func allocationTotals(ctx context.Context, rd store.Reader, r *store.Object[ResellerSpec, ResellerStatus], change allocationChange) (int, map[string]int64, error) {
	subs, err := resellerCustomers(ctx, rd, r.ID)
	if err != nil {
		return 0, nil, err
	}
	plans := map[store.ID]*PlanSpec{}
	planOf := func(id store.ID) (*PlanSpec, error) {
		if change.planSpec != nil && id == change.plan {
			return change.planSpec, nil
		}
		if p, ok := plans[id]; ok {
			return p, nil
		}
		p, err := Plan.Get(ctx, rd, id)
		switch {
		case store.ErrNotFound.Is(err):
			plans[id] = nil
			return nil, nil
		case err != nil:
			return nil, err
		}
		plans[id] = &p.Spec
		return &p.Spec, nil
	}
	count := 0
	totals := map[string]int64{}
	add := func(spec CustomerSpec) error {
		count++
		plan, err := planOf(spec.Plan)
		if err != nil || plan == nil {
			return err
		}
		limits := spec.Limits(*plan)
		for meter := range r.Spec.Allocation.Limits {
			totals[meter] += limits[meter]
		}
		return nil
	}
	if change.spec != nil {
		if err := add(*change.spec); err != nil {
			return 0, nil, err
		}
	}
	for _, sub := range subs {
		if change.spec != nil && sub.ID == change.customer {
			continue
		}
		if err := add(sub.Spec); err != nil {
			return 0, nil, err
		}
	}
	return count, totals, nil
}

// resellerCustomers lists the customers of a reseller's customers.
func resellerCustomers(ctx context.Context, rd store.Reader, reseller store.ID) ([]*store.Object[CustomerSpec, CustomerStatus], error) {
	accounts, err := listAll(ctx, rd, store.Query{Kind: account.Kind.Name(), Index: map[string]string{"reseller": string(reseller)}})
	if err != nil {
		return nil, err
	}
	var out []*store.Object[CustomerSpec, CustomerStatus]
	for _, a := range accounts {
		sub, err := customerOf(ctx, rd, a.ID)
		if err != nil {
			return nil, err
		}
		if sub != nil {
			out = append(out, sub)
		}
	}
	return out, nil
}

// customerOf returns an account's customer, or nil when it has
// none.
func customerOf(ctx context.Context, rd store.Reader, acct store.ID) (*store.Object[CustomerSpec, CustomerStatus], error) {
	scope := store.AccountScope(acct)
	list, _, err := Customer.List(ctx, rd, store.Query{Scope: &scope, Limit: 2})
	if err != nil {
		return nil, err
	}
	for _, sub := range list {
		if !sub.Deleted() {
			return sub, nil
		}
	}
	return nil, nil
}

// listAll reads every resource a query finds, leaving out those being
// deleted.
func listAll(ctx context.Context, rd store.Reader, q store.Query) ([]*store.Resource, error) {
	q.Limit = store.MaxLimit
	var out []*store.Resource
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if !r.Deleted() {
				out = append(out, r)
			}
		}
		if page.Next == "" {
			return out, nil
		}
		q.Cursor = page.Next
	}
}

// validEmail reports whether an address can be written to.
func validEmail(addr string) bool { return emailPattern.MatchString(addr) }

// summary is what the account's people see of a plan.
func summary(id store.ID, p PlanSpec) PlanSummary {
	return PlanSummary{
		ID: id, Name: p.Name, Code: p.Code, Features: slices.Clone(p.Features), Shell: p.Shell,
		Isolation: p.Isolation, DedicatedIP: p.DedicatedIP, Backups: p.Backups,
	}
}

// retentionEnd is when a terminated account is removed.
func retentionEnd(terminated time.Time, days int) time.Time {
	return terminated.Add(time.Duration(days) * 24 * time.Hour)
}
