package hosting

import (
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Events beyond those of the module's kinds, which webhooks, automations
// and billing systems follow.
const (
	EventUsageWarning   = "hosting.usage.warning"
	EventUsageExceeded  = "hosting.usage.exceeded"
	EventUsageRecovered = "hosting.usage.recovered"
	EventUsageMonthly   = "hosting.usage.monthly"
	EventAccountRemoved = "hosting.account.removed"
)

// UsageEvent is what a usage event says.
type UsageEvent struct {
	Account store.ID `json:"account" doc:"The account"`
	Slug    string   `json:"slug" doc:"The account's short name"`
	Meter   string   `json:"meter" doc:"The meter" example:"hosting.bandwidth"`
	Unit    string   `json:"unit" doc:"What the meter counts in"`
	Value   int64    `json:"value" doc:"The account's usage"`
	Limit   int64    `json:"limit" doc:"The limit"`
	Percent int      `json:"percent" doc:"The usage as a percentage of the limit"`
	// Action is what the plan says happens while the account stays over.
	Action OverLimitAction `json:"action,omitempty" doc:"What the plan says happens while the account stays over: notify, throttle or suspend"`
}

// MonthlyUsage is a month's usage of an account, for billing by usage.
type MonthlyUsage struct {
	Account store.ID         `json:"account" doc:"The account"`
	Slug    string           `json:"slug" doc:"The account's short name"`
	Plan    string           `json:"plan,omitempty" doc:"The code of the plan the account is on"`
	Period  string           `json:"period" doc:"The month, as YYYY-MM" example:"2026-09"`
	Peaks   map[string]int64 `json:"peaks" doc:"The highest usage of each meter in the month"`
	Limits  map[string]int64 `json:"limits,omitempty" doc:"The account's limits, by meter"`
	Billing BillingRef       `json:"billing,omitzero" doc:"Where the account's billing system keeps it"`
}

// AccountRemoved is what the removal of a terminated account says.
type AccountRemoved struct {
	Account store.ID   `json:"account" doc:"The account removed"`
	Slug    string     `json:"slug" doc:"Its short name"`
	Billing BillingRef `json:"billing,omitzero" doc:"Where its billing system kept it"`
}

// usageAbout says which limit the usage events of an account's customer
// record are about, as the account can be over more than one.
var usageAbout = []string{"meter"}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventUsageWarning, Description: "An account is close to one of its plan's limits.", Severity: events.SeverityNotice, Data: UsageEvent{}},
		{Name: EventUsageExceeded, Description: "An account went over one of its plan's limits.", Severity: events.SeverityWarning, Data: UsageEvent{}, About: usageAbout},
		{Name: EventUsageRecovered, Description: "An account is back within one of its plan's limits.", Severity: events.SeverityInfo, Data: UsageEvent{}, Ends: []string{EventUsageExceeded}, About: usageAbout},
		{Name: EventUsageMonthly, Description: "An account's usage of the month that ended, for billing by usage.", Severity: events.SeverityInfo, Data: MonthlyUsage{}},
		{Name: EventAccountRemoved, Description: "A terminated account's data retention ended, and the account was removed for good.", Severity: events.SeverityNotice, Data: AccountRemoved{}},
	}
}

// The hook points the module adds beyond those of its kinds.
const (
	// PointUsageMeasured is notified after each account is measured.
	PointUsageMeasured = hooks.Point("hosting.usage.measured")
	// PointAccountRemove is checked before a terminated account whose
	// retention ended is removed; a hook that refuses holds it back.
	PointAccountRemove = hooks.Point("hosting.account.remove")
)

// Measured is what hosting.usage.measured hooks get.
type Measured struct {
	Account store.ID         `json:"account"`
	Slug    string           `json:"slug"`
	Values  map[string]int64 `json:"values"`
	Limits  map[string]int64 `json:"limits,omitempty"`
	At      time.Time        `json:"at"`
}

// Removal is what hosting.account.remove hooks get.
type Removal struct {
	Account  store.ID   `json:"account"`
	Slug     string     `json:"slug"`
	Billing  BillingRef `json:"billing,omitzero"`
	RemoveAt time.Time  `json:"removeAt"`
}
