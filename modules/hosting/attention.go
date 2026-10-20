package hosting

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// InboxSources implements modules.InboxProvider: accounts over a limit,
// terminated accounts about to be removed, and billing systems that can't
// be told what happens.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.use(svc)
	return []inbox.Registration{
		{Name: "hosting.accounts", Source: inbox.SourceFunc(m.accountItems)},
		{Name: "hosting.billing", Source: inbox.SourceFunc(m.billingItems)},
	}
}

// accountItems are the accounts that need someone's attention.
func (m *Module) accountItems(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
	svc := m.services()
	if svc == nil {
		return nil, nil
	}
	subs, err := m.visibleCustomers(ctx, q)
	if err != nil {
		return nil, err
	}
	var out []inbox.Item
	for _, sub := range subs {
		name := string(sub.Scope.ID)
		if acct, err := account.Kind.Get(ctx, svc.Store, sub.Scope.ID); err == nil {
			name = acct.Spec.Name
		}
		meta := sub.Meta
		for _, l := range sub.Status.Usage {
			if l.Level != LevelOver {
				continue
			}
			since := q.Now
			if l.Since != nil {
				since = *l.Since
			}
			out = append(out, inbox.Item{
				ID: "hosting.over_limit/" + string(sub.ID) + "/" + l.Meter, Category: inbox.CategoryAlert, Severity: events.SeverityWarning,
				// meter names the limit for the panel's words, which select
				// on it without the dots, and what as its module calls it.
				Code: "over_limit", Params: map[string]string{"account": name, "what": l.Title, "meter": strings.ReplaceAll(l.Meter, ".", "_")},
				Title: fmt.Sprintf("%s is over its %s limit", name, l.Title), Message: "Raise the limit, move the account to a bigger plan, or ask the customer to free some up.",
				Time: since, Subject: sub.ID, Kind: Customer.Name(), Scope: sub.Scope, Version: since.Format(time.RFC3339),
				Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the account's hosting", Target: string(sub.ID)}},
				Access:  inbox.Access{Resource: &meta},
			})
		}
		if sub.Spec.effectiveState() == StateTerminated && sub.Status.RemoveAt != nil && sub.Status.RemoveAt.Before(q.Now.Add(3*24*time.Hour)) {
			at := *sub.Status.RemoveAt
			out = append(out, inbox.Item{
				ID: "hosting.removing/" + string(sub.ID), Category: inbox.CategoryAlert, Severity: events.SeverityNotice,
				Code: "removing", Params: map[string]string{"account": name, "date": at.Format(time.RFC3339)},
				Title: fmt.Sprintf("%s is removed for good soon", name), Message: "Its data retention ends; reinstate it before then to keep it.",
				Time: at, Subject: sub.ID, Kind: Customer.Name(), Scope: sub.Scope, Version: at.Format(time.RFC3339),
				Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the account's hosting", Target: string(sub.ID)}},
				Access:  inbox.Access{Resource: &meta},
			})
		}
	}
	return out, nil
}

// visibleCustomers lists the customers in the scopes a query
// reaches.
func (m *Module) visibleCustomers(ctx context.Context, q inbox.Query) ([]*store.Object[CustomerSpec, CustomerStatus], error) {
	svc := m.services()
	query := store.Query{Kind: Customer.Name()}
	if !q.All {
		if len(q.Scopes) == 0 {
			return nil, nil
		}
		query.Scopes = q.Scopes
	}
	all, err := listAll(ctx, svc.Store, query)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Object[CustomerSpec, CustomerStatus], 0, len(all))
	for _, r := range all {
		sub, err := Customer.Decode(r)
		if err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, nil
}

// billingItems are billing connections whose last notice failed.
func (m *Module) billingItems(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
	svc := m.services()
	if svc == nil {
		return nil, nil
	}
	query := store.Query{Kind: Billing.Name()}
	if !q.All {
		var scopes []store.Scope
		for _, s := range q.Scopes {
			if s.Level != store.ScopeAccount {
				scopes = append(scopes, s)
			}
		}
		if len(scopes) == 0 {
			return nil, nil
		}
		query.Scopes = scopes
	}
	all, err := listAll(ctx, svc.Store, query)
	if err != nil {
		return nil, err
	}
	var out []inbox.Item
	for _, r := range all {
		b, err := Billing.Decode(r)
		if err != nil {
			return nil, err
		}
		if b.Spec.Disabled || b.Status.LastError == "" {
			continue
		}
		meta := b.Meta
		out = append(out, inbox.Item{
			ID: "hosting.billing_failing/" + string(b.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
			Code: "billing_failing", Params: map[string]string{"provider": b.Spec.Provider, "reason": b.Status.LastError},
			Title: fmt.Sprintf("%s can't be told what happens to its accounts", b.Spec.Provider), Message: b.Status.LastError,
			Time: q.Now, Subject: b.ID, Kind: Billing.Name(), Scope: b.Scope, Version: fmt.Sprintf("%d/%d", b.Status.Pending, b.Status.Failed),
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the billing connection", Target: string(b.ID)}},
			Access:  inbox.Access{Resource: &meta},
		})
	}
	return out, nil
}

// HealthChecks implements modules.HealthProvider: the usage checks keep
// running while accounts have hosting.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{{Name: "usage", Check: m.checkUsageLoop}}
}

// errUsageStale says the usage checks stopped.
var errUsageStale = errors.New("the usage checks haven't run for three of their intervals, so limits aren't being enforced")

func (m *Module) checkUsageLoop(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	running := m.loop != nil
	m.mu.Unlock()
	if !running {
		return errors.New("the usage checks aren't running")
	}
	last := m.lastRound()
	interval := time.Duration(m.settings(ctx).usageInterval()) * time.Minute
	if last.IsZero() {
		// The first round waits for the panel to settle.
		return nil
	}
	if time.Since(last) > 3*interval+time.Minute {
		return errUsageStale
	}
	return nil
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{
			Kind:        Plan.Name(),
			Description: "Plans set what an account may use: resources become kernel limits of its slice, limits by meter cap disk space, bandwidth, sites, databases, mailboxes and more. Changing a plan changes every account on it.",
			Examples:    []string{"Create a Starter plan with 10 GB of disk, 3 sites and 10 mailboxes", "Give the Business plan a dedicated IP"},
		},
		{
			Kind:        Customer.Name(),
			Description: "An account's hosting: its plan, state and usage. Move an account to another plan by updating its plan; suspend, unsuspend, terminate and reinstate with the actions.",
			Examples:    []string{"Which accounts are over their disk limit?", "Move acme to the Business plan"},
		},
		{
			Kind: Customer.Name(), Action: ActionSuspendAccount,
			Description: "Suspending freezes the account's processes, shows the suspension page on its sites and emails the customer; data is kept. Give the reason: billing, over_limit, abuse, requested or other.",
			Examples:    []string{"Suspend acme for an unpaid invoice"},
		},
		{
			Kind: Customer.Name(), Action: ActionTerminateAccount,
			Description: "Terminating suspends the account and removes it, with all its data, once its retention days end; it can be reinstated until then.",
			Examples:    []string{"Close the account of acme and keep its data for 14 days"},
		},
		{
			Kind: Customer.Name(), Action: ActionThrottleAccount,
			Description: "Slowing down gives the account's slice the CPU time and disk share its plan sets for throttled accounts, until stop slowing down; Racksail also does it when an account stays over a limit whose plan says throttle.",
			Examples:    []string{"Slow acme down while we look into its CPU use"},
		},
		{
			Kind: Customer.Name(), Action: ActionReinstateAccount,
			Description: "Reinstating takes a termination back while the account's data is still kept, and the account is active again.",
			Examples:    []string{"Bring back the account acme we closed last week"},
		},
		{
			Kind:        Billing.Name(),
			Description: "A billing connection tells a billing system, through the add-on that connects it, what happens to the accounts it bills, and each month's usage when asked; billing systems open and close accounts through the provisioning API instead.",
			Examples:    []string{"Send our billing system each account's monthly usage"},
		},
		{
			Kind:        Reseller.Name(),
			Description: "Resellers sell plans of their own within an allocation, with their own customers, theme, panel host name, name servers and addresses. Only the server's admins change allocations and addresses.",
			Examples:    []string{"Add a reseller who may have 50 accounts and 500 GB of disk", "Give the reseller Brightweb the name servers ns1 and ns2.brightweb.example"},
		},
		{
			Kind: Notice.Name(), Action: ActionSendNotice,
			Description: "Notices email customers about incidents and maintenance: every customer, or those on some plans or accounts.",
			Examples:    []string{"Tell every customer about the maintenance on Sunday night"},
		},
		{
			Kind:        EmailTemplate.Name(),
			Description: "Customer emails in your own words, with variables such as {account} and {plan}, for one language or all.",
			Examples:    []string{"Write our own welcome email"},
		},
	}
}
