package capabilitiestest

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Plans is a fake of hosting.plans, where accounts are on the plans a test
// puts them on.
type Plans struct {
	// Err, when set, is what every call answers.
	Err error

	// Requests lists the accounts asked about, in order.
	Requests []store.ID

	mu sync.Mutex
	on map[store.ID]capabilities.AccountPlan
}

var _ capabilities.AccountPlans = (*Plans)(nil)

// NewPlans returns a fake where no account has hosting.
func NewPlans() *Plans {
	return &Plans{on: map[store.ID]capabilities.AccountPlan{}}
}

// Put puts an account on a plan.
func (p *Plans) Put(acct store.ID, plan capabilities.AccountPlan) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.on[acct] = clonePlan(plan)
}

// Remove takes an account's hosting away.
func (p *Plans) Remove(acct store.ID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.on, acct)
}

// Plan implements capabilities.AccountPlans.
func (p *Plans) Plan(_ context.Context, _ store.Reader, acct store.ID) (capabilities.AccountPlan, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Requests = append(p.Requests, acct)
	if p.Err != nil {
		return capabilities.AccountPlan{}, false, p.Err
	}
	plan, ok := p.on[acct]
	return clonePlan(plan), ok, nil
}

// clonePlan copies a plan, so callers changing what they got change
// nothing here.
func clonePlan(p capabilities.AccountPlan) capabilities.AccountPlan {
	p.Limits = maps.Clone(p.Limits)
	p.Features = slices.Clone(p.Features)
	return p
}
