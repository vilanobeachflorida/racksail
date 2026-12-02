package addon

import (
	"context"
	"encoding/json"
	"time"
)

// BillingNotice is what happened to an account a billing system bills,
// as the hosting module tells it: an account opened, suspended or moved
// to another plan, a limit reached, or a month's usage.
type BillingNotice struct {
	// ID is the same every time the notice is sent, so repeats can be
	// dropped.
	ID string `json:"id"`
	// Event is the hosting module's event, such as
	// hosting.customer.suspended, or hosting.usage.monthly for a month's
	// usage.
	Event   string         `json:"event"`
	Time    time.Time      `json:"time"`
	Account BillingAccount `json:"account"`
	// Plan is the code of the plan the account is on.
	Plan string `json:"plan,omitempty"`
	// Reason says why, such as over_limit for a suspension.
	Reason string         `json:"reason,omitempty"`
	Usage  []BillingUsage `json:"usage,omitempty"`
	// Period is the month a usage report covers.
	Period *BillingPeriod `json:"period,omitempty"`
}

// BillingAccount names an account the way both sides know it: Customer and
// Service are the billing system's own references, as it gave them when
// it opened the account.
type BillingAccount struct {
	ID       string `json:"id"`
	Slug     string `json:"slug"`
	Customer string `json:"customer,omitempty"`
	Service  string `json:"service,omitempty"`
}

// BillingUsage is an account's usage on one meter, such as
// hosting.bandwidth. Unit is count, bytes, bytes-per-month or per-hour,
// and Limit is the plan's, zero when there is none.
type BillingUsage struct {
	Meter string `json:"meter"`
	Unit  string `json:"unit"`
	Value int64  `json:"value"`
	Limit int64  `json:"limit,omitempty"`
}

// BillingPeriod is the stretch of time a report covers, End not included.
type BillingPeriod struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// BillingSystem is a billing system the hosting module keeps informed
// about the accounts it bills.
type BillingSystem interface {
	// Notify tells the billing system what happened to an account.
	Notify(ctx context.Context, n BillingNotice) error
}

// ProvideBilling provides the billing capability: the hosting module tells
// the billing system open returns what happens to the accounts it bills.
// A notice that fails comes again later with the same ID.
func (a *Addon) ProvideBilling(open func(ctx context.Context, settings json.RawMessage) (BillingSystem, error)) {
	a.Provide(CapabilityBilling, "notify", func(ctx context.Context, settings, input json.RawMessage) (any, error) {
		// The hosting module may tell more than this SDK knows of.
		var n BillingNotice
		if err := json.Unmarshal(input, &n); err != nil {
			return nil, Invalid("the notice can't be read: %v", err)
		}
		b, err := open(ctx, settings)
		if err != nil {
			return nil, err
		}
		return struct{}{}, b.Notify(ctx, n)
	})
}
