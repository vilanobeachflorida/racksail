package hosting

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The hosting module keeps resellers, so it tells the authorizer which
// reseller each account belongs to: what the account says, and for an
// account a reseller is opening through the provisioning API, whose
// change the pipeline checks before the account is stored, the reseller
// opening it.

// ownership is the module's auth.Ownership.
type ownership struct {
	m *Module

	mu       sync.Mutex
	expected map[store.ID]expected
	now      func() time.Time
}

type expected struct {
	reseller store.ID
	until    time.Time
}

var (
	_ auth.Ownership     = (*ownership)(nil)
	_ auth.AccountLister = (*ownership)(nil)
)

func newOwnership(m *Module) *ownership {
	return &ownership{m: m, expected: map[store.ID]expected{}, now: time.Now}
}

// Ownership implements modules.OwnershipProvider.
func (m *Module) Ownership(svc *modules.Services) auth.Ownership {
	m.use(svc)
	return m.ownership
}

// ResellerOf implements auth.Ownership.
func (o *ownership) ResellerOf(ctx context.Context, acct store.ID) (store.ID, error) {
	svc := o.m.services()
	if svc != nil {
		obj, err := account.Kind.Get(ctx, svc.Store, acct)
		switch {
		case err == nil:
			return obj.Spec.Reseller, nil
		case !store.ErrNotFound.Is(err):
			return "", err
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if e, ok := o.expected[acct]; ok && o.now().Before(e.until) {
		return e.reseller, nil
	}
	return "", nil
}

// AccountsOf implements auth.AccountLister.
func (o *ownership) AccountsOf(ctx context.Context, reseller store.ID) ([]store.ID, error) {
	svc := o.m.services()
	if svc == nil {
		return nil, nil
	}
	list, err := listAll(ctx, svc.Store, store.Query{Kind: account.Kind.Name(), Index: map[string]string{"reseller": string(reseller)}})
	if err != nil {
		return nil, err
	}
	out := make([]store.ID, 0, len(list))
	for _, r := range list {
		out = append(out, r.ID)
	}
	return out, nil
}

// expect says an account is about to be opened for a reseller, after
// whoever opens it was found allowed to, until it is stored or ttl passes.
func (o *ownership) expect(acct, reseller store.ID, ttl time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	for id, e := range o.expected {
		if now.After(e.until) {
			delete(o.expected, id)
		}
	}
	o.expected[acct] = expected{reseller: reseller, until: now.Add(ttl)}
}

// PanelHosts implements modules.PanelHostProvider: resellers' own host
// names for the panel, where it wears the reseller's theme and goes by the
// reseller's name, and passkeys are made for them.
func (m *Module) PanelHosts(svc *modules.Services) auth.PanelHosts {
	m.use(svc)
	return panelHosts{m: m}
}

type panelHosts struct{ m *Module }

var _ auth.PanelHosts = panelHosts{}

// PanelHost implements auth.PanelHosts.
func (p panelHosts) PanelHost(ctx context.Context, host string) (auth.PanelHost, bool, error) {
	svc := p.m.services()
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	// The panel's own name is always the server's, whoever claims it.
	if svc == nil || host == "" || host == p.m.ownPanelHost() {
		return auth.PanelHost{}, false, nil
	}
	list, _, err := Reseller.List(ctx, svc.Store, store.Query{Index: map[string]string{"panelHostname": host}, Limit: 2})
	if err != nil {
		return auth.PanelHost{}, false, err
	}
	for _, r := range list {
		if !r.Deleted() && strings.EqualFold(r.Spec.Branding.PanelHostname, host) {
			return auth.PanelHost{Owner: r.Scope, Brand: r.Spec.Name}, true, nil
		}
	}
	return auth.PanelHost{}, false, nil
}

// Accounts implements modules.AccountProvider: an account's add-ons run in
// its slice, within the limits its plan gives it.
func (m *Module) Accounts(svc *modules.Services) addons.Accounts {
	m.use(svc)
	return placements{}
}

type placements struct{}

// AddonPlacement implements addons.Accounts.
func (placements) AddonPlacement(ctx context.Context, rd store.Reader, acct store.ID) (addons.Placement, error) {
	obj, err := account.Kind.Get(ctx, rd, acct)
	if err != nil {
		return addons.Placement{}, err
	}
	limits := obj.Spec.Limits
	if sub, err := customerOf(ctx, rd, acct); err == nil && sub != nil {
		if plan, err := Plan.Get(ctx, rd, sub.Spec.Plan); err == nil {
			limits = plan.Spec.Resources.AccountLimits()
		}
	}
	return addons.Placement{Slug: obj.Spec.Slug, Limits: account.SliceLimits(limits)}, nil
}
