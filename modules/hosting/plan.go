package hosting

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// PlanSpec is a hosting plan: what an account on it may use, and what it
// turns on.
type PlanSpec struct {
	Name string `json:"name" minLength:"1" maxLength:"64" doc:"What the plan is called, as customers see it" example:"Starter"`
	// Code is how billing systems and the provisioning API refer to the
	// plan.
	Code        string `json:"code" pattern:"^[a-z0-9][a-z0-9-]{0,47}$" doc:"A short name billing systems refer to the plan by, unique among the plans of whoever sells it: lowercase letters, digits and hyphens" example:"starter"`
	Description string `json:"description,omitempty" maxLength:"500" doc:"What the plan is for, as customers see it"`
	// Resources become the limits of each account's slice.
	Resources PlanResources `json:"resources,omitzero" doc:"What all of an account's processes may use together, which the kernel enforces in the account's slice"`
	// Limits are by the name of the hosting.usage meter each caps. A meter
	// that isn't listed has no limit; zero allows none.
	Limits    map[string]int64 `json:"limits,omitempty" doc:"Limits by the name of the meter each caps, such as hosting.disk in bytes, web.sites or mail.sent per hour; a meter left out has no limit, and 0 allows none"`
	Backups   PlanBackups      `json:"backups,omitzero" doc:"How the accounts on the plan are backed up"`
	Shell     bool             `json:"shell,omitempty" doc:"Whether accounts on the plan get a shell in their sandbox, over SSH and in the web terminal"`
	Isolation Isolation        `json:"isolation,omitempty" enum:"sandbox,container,vm" doc:"How strongly what the accounts run is kept apart: sandboxed services, containers, or a system container or VM, and nothing of theirs on the server itself; sandbox when left out"`
	// DedicatedIP gives every account on the plan an IPv4 address of its
	// own, through the network module.
	DedicatedIP bool `json:"dedicatedIp,omitempty" doc:"Whether every account on the plan gets an IPv4 address of its own"`
	// Features are what the plan turns on, by name.
	Features  []string        `json:"features,omitempty" maxItems:"64" doc:"What the plan turns on, such as always-on sites, Git deploys or staging copies"`
	OverLimit OverLimitPolicy `json:"overLimit,omitzero" doc:"What happens when an account goes over one of the plan's limits"`
	// Retired plans keep their accounts but take no new ones.
	Retired bool `json:"retired,omitempty" doc:"Whether the plan is no longer offered: its accounts keep it, and no other account can be moved onto it"`
}

// PlanResources are what an account's processes may use together.
type PlanResources struct {
	CPU       int   `json:"cpu,omitempty" minimum:"0" maximum:"100000" doc:"CPU time, as a percentage of one CPU: 200 is two whole CPUs; no limit when left out"`
	CPUWeight int   `json:"cpuWeight,omitempty" minimum:"0" maximum:"10000" doc:"The account's share of CPU time when the CPUs are busy, from 1 to 10000, where 100 is the default"`
	Memory    int64 `json:"memory,omitempty" minimum:"0" doc:"Memory in bytes the account's processes can never use more of; they are slowed down and their memory reclaimed from 90% of it"`
	Processes int   `json:"processes,omitempty" minimum:"0" maximum:"4194304" doc:"How many processes and threads the account may run at once"`
	// DiskSpeed is the account's I/O weight.
	DiskSpeed int `json:"diskSpeed,omitempty" minimum:"0" maximum:"10000" doc:"The account's share of disk time when disks are busy, from 1 to 10000, where 100 is the default"`
}

// Isolation is how strongly accounts are kept apart.
type Isolation string

// Isolation levels, from the lightest.
const (
	IsolationSandbox   Isolation = "sandbox"
	IsolationContainer Isolation = "container"
	IsolationVM        Isolation = "vm"
)

// PlanBackups is a plan's backup policy, which the backups module follows
// for the accounts on the plan.
type PlanBackups struct {
	Frequency   string `json:"frequency,omitempty" enum:"none,hourly,daily,weekly" doc:"How often the accounts are backed up: never, every hour, every day or every week; daily when left out"`
	KeepHourly  int    `json:"keepHourly,omitempty" minimum:"0" maximum:"168" doc:"How many hourly backups are kept"`
	KeepDaily   int    `json:"keepDaily,omitempty" minimum:"0" maximum:"366" doc:"How many daily backups are kept"`
	KeepWeekly  int    `json:"keepWeekly,omitempty" minimum:"0" maximum:"260" doc:"How many weekly backups are kept"`
	KeepMonthly int    `json:"keepMonthly,omitempty" minimum:"0" maximum:"120" doc:"How many monthly backups are kept"`
}

// OverLimitAction is what happens to an account over a limit.
type OverLimitAction string

// Over-limit actions, from the mildest.
const (
	// ActionNotify tells the customer.
	ActionNotify OverLimitAction = "notify"
	// ActionThrottle slows the account down until it is back under.
	ActionThrottle OverLimitAction = "throttle"
	// ActionSuspend suspends the account until it is back under.
	ActionSuspend OverLimitAction = "suspend"
)

var overLimitActions = []OverLimitAction{ActionNotify, ActionThrottle, ActionSuspend}

// OverLimitPolicy is what happens when an account goes over a limit.
type OverLimitPolicy struct {
	// WarnPercent is when the customer is warned that a limit is near.
	WarnPercent int `json:"warnPercent,omitempty" minimum:"0" maximum:"100" doc:"Usage, as a percentage of a limit, from which the customer is warned that it is near; 80 when left out, and 100 warns only once the limit is reached"`
	// Action is taken once an account stays over a limit for GraceHours.
	Action     OverLimitAction `json:"action,omitempty" enum:"notify,throttle,suspend" doc:"What happens once an account stays over a limit for the grace period: the customer is told, the account is slowed down, or it is suspended; notify when left out. The customer is told in every case"`
	GraceHours int             `json:"graceHours,omitempty" minimum:"0" maximum:"720" doc:"How many hours an account may stay over a limit before the action is taken; at once when left out"`
	// Meters are actions for single meters that differ from Action.
	Meters   map[string]OverLimitAction `json:"meters,omitempty" doc:"Actions for single meters that differ from the plan's, such as suspend for hosting.bandwidth"`
	Throttle ThrottleSettings           `json:"throttle,omitzero" doc:"How far a throttled account is slowed down"`
}

// ThrottleSettings are what a throttled account gets.
type ThrottleSettings struct {
	CPU       int `json:"cpu,omitempty" minimum:"0" maximum:"100000" doc:"CPU time a throttled account gets, as a percentage of one CPU; 25 when left out"`
	DiskSpeed int `json:"diskSpeed,omitempty" minimum:"0" maximum:"10000" doc:"The share of disk time a throttled account gets, from 1 to 10000; 10 when left out"`
}

// PlanStatus is what the panel last saw of a plan.
type PlanStatus struct {
	store.Status
	// Accounts is how many accounts are on the plan.
	Accounts int `json:"accounts" doc:"How many accounts are on the plan"`
}

// Defaults of plans.
const (
	defaultWarnPercent     = 80
	defaultThrottleCPU     = 25
	defaultThrottleIO      = 10
	minAccountMemory       = 32 << 20
	minAccountProcesses    = 16
	defaultBackupFrequency = capabilities.BackupDaily
)

// warnPercent is the plan's warning threshold.
func (p OverLimitPolicy) warnPercent() int {
	if p.WarnPercent <= 0 {
		return defaultWarnPercent
	}
	return p.WarnPercent
}

// actionFor is what happens when an account stays over a meter's limit.
func (p OverLimitPolicy) actionFor(meter string) OverLimitAction {
	if a, ok := p.Meters[meter]; ok && a != "" {
		return a
	}
	if p.Action == "" {
		return ActionNotify
	}
	return p.Action
}

// throttle is how far a throttled account is slowed down, as the policy
// sets it.
func (p OverLimitPolicy) throttle() ThrottleSettings {
	t := p.Throttle
	if t.CPU <= 0 {
		t.CPU = defaultThrottleCPU
	}
	if t.DiskSpeed <= 0 {
		t.DiskSpeed = defaultThrottleIO
	}
	return t
}

// slowedDown is what an account on the plan gets while it is throttled:
// the plan's throttle, but never more than the plan gives it anyway, since
// the throttle's drop-in takes the place of the slice's own limits.
func (p PlanSpec) slowedDown() ThrottleSettings {
	t := p.OverLimit.throttle()
	if r := p.Resources.CPU; r > 0 && r < t.CPU {
		t.CPU = r
	}
	if r := p.Resources.DiskSpeed; r > 0 && r < t.DiskSpeed {
		t.DiskSpeed = r
	}
	return t
}

// AccountLimits are the limits of the slice of an account on the plan.
func (r PlanResources) AccountLimits() account.AccountLimits {
	l := account.AccountLimits{CPU: r.CPU, CPUWeight: r.CPUWeight, IOWeight: r.DiskSpeed, Tasks: r.Processes}
	if r.Memory > 0 {
		l.MemoryMax = r.Memory
		l.MemoryHigh = r.Memory / 10 * 9
	}
	return l
}

// Errors of plans.
var (
	ErrPlanInUse     = i18n.Define("hosting.plan_in_use", http.StatusConflict, "{plan} is the plan of {count, plural, one {# account} other {# accounts}}. Move them to another plan first.")
	ErrPlanCodeTaken = i18n.Define("hosting.plan_code_taken", http.StatusConflict, "{value} is already the code of another plan.")
	// ErrOutsideAllocation's what is cpu, memory, processes or meter, and
	// asked is none for no limit. Memory's limit and asked are numbers of
	// the binary units limitSymbol and askedSymbol, such as GiB, and a
	// meter is named and its amounts are written as ErrAllocation's are.
	ErrOutsideAllocation = i18n.Define("hosting.outside_allocation", http.StatusUnprocessableEntity,
		"{reseller} may sell up to {what, select, cpu {{limit}% of a CPU} memory {{limit, number} {limitSymbol} of memory} "+
			"processes {{limit, plural, one {# process} other {# processes}}} "+
			"other {{unit, select, bytes {{limit, number} {limitSymbol}} per_hour {{limit, number}/h} other {{limit, number}}} of "+meterSelect("title")+"}}, "+
			"and this asks for {asked, select, none {no limit} other {{what, select, cpu {{asked}% of a CPU} memory {{asked, number} {askedSymbol}} "+
			"processes {{asked, plural, one {# process} other {# processes}}} "+
			"other {{unit, select, bytes {{asked, number} {askedSymbol}} per_hour {{asked, number}/h} other {{asked, number}}}}}}}.")
)

// Plan is hosting.plan.
var Plan = store.Define[PlanSpec, PlanStatus](store.KindInfo{
	Name: "hosting.plan", Prefix: "plan", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeReseller},
	Title: "Plan", Plural: "plans",
	Description: "A hosting plan: the CPU, memory, processes and disk speed an account's processes get, which become the kernel limits of its slice, " +
		"its disk space, bandwidth, sites, domains, databases, mailboxes, mail storage, sending rate and assistant budget, " +
		"its backup policy, shell access, isolation, a dedicated IP and the features it turns on, and what happens when an account goes over a limit. " +
		"The server's admins sell plans, and resellers sell plans of their own within their allocation.",
	Indexes: []store.Index{{Name: "code", Path: "code", Unique: true, PerScope: true, Conflict: ErrPlanCodeTaken}},
	// Changing a plan changes the limits of every account on it.
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "package", TitleField: "name", SubtitleField: "code",
		Columns: []store.Column{{Field: "spec.code"}, {Field: "status.accounts"}, {Field: "spec.retired", Format: "badge"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "Plan", Fields: []string{"name", "code", "description", "retired"}},
			{Name: "Resources", Fields: []string{"resources"}},
			{Name: "Limits", Fields: []string{"limits"}},
			{Name: "Features", Fields: []string{"features", "shell", "isolation", "dedicatedIp", "backups"}},
			{Name: "Over the limit", Fields: []string{"overLimit"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"name": {Order: 0}, "code": {Order: 1}, "description": {Order: 2, Widget: "textarea"}, "retired": {Order: 3, Widget: "toggle"},
			"shell": {Widget: "toggle"}, "dedicatedIp": {Widget: "toggle"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

func init() {
	// The validator reads the plans' customers, so it is set once the kind
	// exists.
	Plan.WithValidator(validatePlan)
}

var (
	meterNamePattern = lazyregexp.New(`^[a-z][a-z0-9]*\.[a-z][a-z0-9_]*$`)
	featurePattern   = lazyregexp.New(`^[a-z][a-z0-9-]{0,47}(\.[a-z][a-z0-9-]{0,47})?$`)
	codePattern      = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,47}$`)
)

// planFields checks what a plan says on its own, with paths under prefix.
func planFields(spec PlanSpec, prefix string) []i18n.FieldError {
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(prefix+path, i18n.ErrBadValue, "reason", reason))
	}
	if !codePattern.MatchString(spec.Code) {
		bad("code", "use up to 48 lowercase letters, digits and hyphens, starting with a letter or digit")
	}
	r := spec.Resources
	if r.Memory > 0 && r.Memory < minAccountMemory {
		bad("resources.memory", "an account needs at least 32 MiB")
	}
	if r.Processes > 0 && r.Processes < minAccountProcesses {
		bad("resources.processes", "an account needs room for at least 16 processes")
	}
	for _, meter := range slices.Sorted(maps.Keys(spec.Limits)) {
		switch {
		case !meterNamePattern.MatchString(meter):
			bad("limits."+meter, "name a meter as <module>.<meter>, such as web.sites")
		case spec.Limits[meter] < 0:
			bad("limits."+meter, "a limit can't be negative; leave the meter out for no limit")
		}
	}
	seen := map[string]bool{}
	for i, f := range spec.Features {
		switch {
		case !featurePattern.MatchString(f):
			bad(fmt.Sprintf("features[%d]", i), "name a feature in lowercase letters, digits and hyphens")
		case seen[f]:
			bad(fmt.Sprintf("features[%d]", i), "the plan has this feature already")
		}
		seen[f] = true
	}
	switch spec.Isolation {
	case "", IsolationSandbox, IsolationContainer, IsolationVM:
	default:
		bad("isolation", "use sandbox, container or vm")
	}
	switch spec.Backups.Frequency {
	case "", capabilities.BackupNone, capabilities.BackupHourly, capabilities.BackupDaily, capabilities.BackupWeekly:
	default:
		bad("backups.frequency", "use none, hourly, daily or weekly")
	}
	o := spec.OverLimit
	if o.Action != "" && !slices.Contains(overLimitActions, o.Action) {
		bad("overLimit.action", "use notify, throttle or suspend")
	}
	for _, meter := range slices.Sorted(maps.Keys(o.Meters)) {
		switch {
		case !meterNamePattern.MatchString(meter):
			bad("overLimit.meters."+meter, "name a meter as <module>.<meter>, such as hosting.bandwidth")
		case !slices.Contains(overLimitActions, o.Meters[meter]):
			bad("overLimit.meters."+meter, "use notify, throttle or suspend")
		}
	}
	// Slowing an account down never gives it more than the plan does.
	if t := o.Throttle.CPU; t > 0 && r.CPU > 0 && t > r.CPU {
		bad("overLimit.throttle.cpu", fmt.Sprintf("a slowed-down account can't get more CPU time than the plan gives it, %d%% of a CPU; use at most %d", r.CPU, r.CPU))
	}
	if t := o.Throttle.DiskSpeed; t > 0 && r.DiskSpeed > 0 && t > r.DiskSpeed {
		bad("overLimit.throttle.diskSpeed", fmt.Sprintf("a slowed-down account can't get a bigger disk share than the plan gives it, %d; use at most %d", r.DiskSpeed, r.DiskSpeed))
	}
	return fields
}

func validatePlan(ctx context.Context, obj, old *store.Object[PlanSpec, PlanStatus]) error {
	fields := planFields(obj.Spec, "spec.")
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	if obj.Scope.Level != store.ScopeReseller {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	if err := checkPlanAllocation(ctx, rd, obj.Scope.ID, obj.Spec); err != nil {
		return err
	}
	// A plan accounts are on already changes what they add up to.
	if old != nil {
		return checkPlanTotals(ctx, rd, obj.Scope.ID, obj.ID, obj.Spec)
	}
	return nil
}

// checkPlanAllocation keeps a reseller's plan within what the reseller may
// sell: no account on it gets more than the reseller's allocation, and
// every meter the allocation caps has a limit.
func checkPlanAllocation(ctx context.Context, rd store.Reader, reseller store.ID, spec PlanSpec) error {
	r, err := Reseller.Get(ctx, rd, reseller)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return nil
		}
		return err
	}
	a := r.Spec.Allocation
	var fields []i18n.FieldError
	over := func(path string, params ...any) {
		fields = append(fields, i18n.Field(path, ErrOutsideAllocation, append([]any{"reseller", r.Spec.Name}, params...)...))
	}
	res := spec.Resources
	if max := a.Resources; max.CPU > 0 && (res.CPU == 0 || res.CPU > max.CPU) {
		over("spec.resources.cpu", "what", "cpu", "limit", max.CPU, "asked", askedOrNone(res.CPU > 0, res.CPU))
	}
	if max := a.Resources; max.Memory > 0 && (res.Memory == 0 || res.Memory > max.Memory) {
		over("spec.resources.memory", slices.Concat([]any{"what", "memory"},
			amountParams("limit", capabilities.UsageBytes, max.Memory), askedParams(capabilities.UsageBytes, res.Memory, res.Memory > 0))...)
	}
	if max := a.Resources; max.Processes > 0 && (res.Processes == 0 || res.Processes > max.Processes) {
		over("spec.resources.processes", "what", "processes", "limit", max.Processes, "asked", askedOrNone(res.Processes > 0, res.Processes))
	}
	for _, meter := range slices.Sorted(maps.Keys(a.Limits)) {
		limit, ok := spec.Limits[meter]
		if !ok || limit > a.Limits[meter] {
			unit := newMeterSet().unit(meter)
			over("spec.limits."+meter, slices.Concat([]any{"what", "meter", "meter", meterKey(meter), "title", meterText(meter), "unit", unitWord(unit)},
				amountParams("limit", unit, a.Limits[meter]), askedParams(unit, limit, ok))...)
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// checkPlanTotals keeps what a reseller's customers' limits add up to
// within the reseller's allocation when one of its plans changes, unless
// the reseller may oversell.
func checkPlanTotals(ctx context.Context, rd store.Reader, reseller, plan store.ID, spec PlanSpec) error {
	r, err := Reseller.Get(ctx, rd, reseller)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return nil
		}
		return err
	}
	a := r.Spec.Allocation
	if a.Oversell || len(a.Limits) == 0 {
		return nil
	}
	_, totals, err := allocationTotals(ctx, rd, r, allocationChange{plan: plan, planSpec: &spec})
	if err != nil {
		return err
	}
	var fields []i18n.FieldError
	for _, meter := range slices.Sorted(maps.Keys(a.Limits)) {
		if totals[meter] > a.Limits[meter] {
			fields = append(fields, i18n.Field("spec.limits."+meter, ErrAllocation, allocationParams(r.Spec.Name, meter, a.Limits[meter], totals[meter])...))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// askedOrNone is an amount a plan asks for, or none when it asks for no
// limit, which messages put in words.
func askedOrNone(limited bool, amount any) any {
	if !limited {
		return "none"
	}
	return amount
}

// askedParams are the parameters that write what a limit asks for, as
// asked: none when it asks for no limit, which messages put in words, and
// otherwise the amount, as amountParams writes it.
func askedParams(unit capabilities.UsageUnit, v int64, limited bool) []any {
	if !limited {
		return []any{"asked", "none"}
	}
	return amountParams("asked", unit, v)
}

// amountParams are the parameters that write an amount of a unit under
// name: the number, which a message writes as its language writes
// numbers, and for a size, which is in the binary unit that suits it,
// that unit beside it under name+"Symbol", such as limitSymbol: GiB.
func amountParams(name string, unit capabilities.UsageUnit, v int64) []any {
	if unitWord(unit) == "bytes" {
		n, symbol := byteAmount(v)
		return []any{name, n, name + "Symbol", symbol}
	}
	return []any{name, v}
}

// unitWord is how messages write the amounts of a unit, which they choose
// with it: bytes for sizes, per_hour for rates and count for the rest.
func unitWord(unit capabilities.UsageUnit) string {
	switch unit {
	case capabilities.UsageBytes, capabilities.UsageBytesPerMonth:
		return "bytes"
	case capabilities.UsagePerHour:
		return "per_hour"
	}
	return "count"
}

// meterText names a meter as English messages say it.
func meterText(meter string) string {
	return meterWords(meter, newMeterSet().title(meter))(string(i18n.English))
}

// sortedLimits returns a plan's limits in a stable order, for messages and
// tests.
func sortedLimits(limits map[string]int64) []string {
	out := make([]string, 0, len(limits))
	for k := range limits {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// plans answers what the plan an account is on gives it, for the modules
// that offer what a plan decides beyond its limits.
type plans struct{ m *Module }

var _ capabilities.AccountPlans = plans{}

// Plan implements capabilities.AccountPlans: the plan the account's
// customer names, with the account's own limits in place of the plan's.
// An account whose plan is gone is held to none.
func (plans) Plan(ctx context.Context, rd store.Reader, acct store.ID) (capabilities.AccountPlan, bool, error) {
	sub, err := customerOf(ctx, rd, acct)
	if err != nil || sub == nil {
		return capabilities.AccountPlan{}, false, err
	}
	plan, err := Plan.Get(ctx, rd, sub.Spec.Plan)
	if err != nil {
		if store.ErrNotFound.Is(err) {
			return capabilities.AccountPlan{}, false, nil
		}
		return capabilities.AccountPlan{}, false, err
	}
	return accountPlan(plan, sub.Spec), true, nil
}

// accountPlan is what a plan gives an account on it.
func accountPlan(plan *store.Object[PlanSpec, PlanStatus], sub CustomerSpec) capabilities.AccountPlan {
	p := plan.Spec
	isolation := capabilities.PlanIsolation(p.Isolation)
	if isolation == "" {
		isolation = capabilities.IsolationSandbox
	}
	backups := capabilities.PlanBackups{
		Frequency: p.Backups.Frequency, KeepHourly: p.Backups.KeepHourly, KeepDaily: p.Backups.KeepDaily,
		KeepWeekly: p.Backups.KeepWeekly, KeepMonthly: p.Backups.KeepMonthly,
	}
	if backups.Frequency == "" {
		backups.Frequency = defaultBackupFrequency
	}
	return capabilities.AccountPlan{
		ID: plan.ID, Name: p.Name, Code: p.Code, Limits: sub.Limits(p), Shell: p.Shell, Isolation: isolation,
		DedicatedIP: p.DedicatedIP, Features: slices.Clone(p.Features), Backups: backups,
	}
}
