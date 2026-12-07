package hooks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// BillingProvider is what provide.billing providers implement: a billing
// system the hosting module keeps informed about the accounts it bills,
// such as an account suspended for going over a limit, a plan changed in
// the panel, or each month's usage for metered billing. Billing systems
// that open and close accounts call the hosting module's provisioning API
// instead; this is the other way round.
type BillingProvider interface {
	// Notify tells the billing system what happened to an account it
	// bills. A notice may come again after a failure; its ID stays the
	// same, so the billing system can drop repeats.
	Notify(ctx context.Context, n BillingNotice) error
}

// BillingNotice is what happened to an account, for its billing system.
type BillingNotice struct {
	// ID is the same every time the notice is sent, such as the ID of the
	// event it is about.
	ID string `json:"id" doc:"The same every time the notice is sent, so repeats can be dropped"`
	// Event is the hosting module's event, such as
	// hosting.customer.suspended, or hosting.usage.monthly for a month's
	// usage.
	Event   string         `json:"event" doc:"What happened, as the hosting module's event type" example:"hosting.customer.suspended"`
	Time    time.Time      `json:"time" doc:"When it happened"`
	Account BillingAccount `json:"account" doc:"The account it happened to"`
	// Plan is the code of the plan the account is on.
	Plan string `json:"plan,omitempty" doc:"The code of the plan the account is on" example:"starter"`
	// Reason says why, such as over_limit for a suspension.
	Reason string `json:"reason,omitempty" doc:"Why it happened, such as over_limit for a suspension"`
	// Usage is the account's usage: what a month's report covers, or what
	// went over a limit.
	Usage []BillingUsage `json:"usage,omitempty" doc:"The account's usage, by meter"`
	// Period is the month a usage report covers.
	Period *BillingPeriod `json:"period,omitempty" doc:"The month a usage report covers"`
}

// BillingAccount names an account the way both sides know it.
type BillingAccount struct {
	ID   store.ID `json:"id" doc:"The account's ID in Racksail"`
	Slug string   `json:"slug" doc:"The account's short name" example:"acme"`
	// Customer and Service are the billing system's own references, as
	// they were given when the account was opened.
	Customer string `json:"customer,omitempty" doc:"The billing system's reference of the customer"`
	Service  string `json:"service,omitempty" doc:"The billing system's reference of the service the account is"`
}

// BillingUsage is an account's usage on one meter.
type BillingUsage struct {
	Meter string `json:"meter" doc:"The meter, such as hosting.bandwidth" example:"hosting.bandwidth"`
	Unit  string `json:"unit" enum:"count,bytes,bytes-per-month,per-hour" doc:"What the meter counts in"`
	Value int64  `json:"value" doc:"The usage, in the meter's unit; for a month's report, the highest it reached"`
	// Limit is the plan's limit, zero when there is none.
	Limit int64 `json:"limit,omitempty" doc:"The plan's limit; left out when there is none"`
}

// BillingPeriod is a stretch of time a report covers.
type BillingPeriod struct {
	Start time.Time `json:"start" doc:"When it starts"`
	End   time.Time `json:"end" doc:"When it ends, not included"`
}

var billingEventPattern = lazyregexp.New(`^hosting(\.[a-z][a-z0-9_]*){2}$`)

// Validate checks a notice before it goes to a billing system.
func (n BillingNotice) Validate() error {
	var errs []error
	if n.ID == "" {
		errs = append(errs, errors.New("a billing notice needs an ID"))
	}
	if !billingEventPattern.MatchString(n.Event) {
		errs = append(errs, fmt.Errorf("%q isn't one of the hosting module's events", n.Event))
	}
	if !n.Account.ID.Valid() || n.Account.Slug == "" {
		errs = append(errs, errors.New("a billing notice needs the account's ID and short name"))
	}
	if n.Period != nil && !n.Period.End.After(n.Period.Start) {
		errs = append(errs, errors.New("a billing period ends after it starts"))
	}
	return errors.Join(errs...)
}

// The method of provide.billing, as add-ons answer it at
// POST /provide/billing/<method>.
const (
	// MethodBillingNotify takes a BillingNotice and answers with nothing.
	MethodBillingNotify = "notify"
)

// RemoteBillingProvider returns a Caller, as an add-on's provider opens
// to, as a BillingProvider speaking the method above. Notices are checked
// before they go out.
func RemoteBillingProvider(c auth.Caller) BillingProvider { return remoteBilling{c} }

type remoteBilling struct{ c auth.Caller }

func (r remoteBilling) Notify(ctx context.Context, n BillingNotice) error {
	if err := n.Validate(); err != nil {
		return err
	}
	return r.c.Call(ctx, MethodBillingNotify, n, &struct{}{})
}
