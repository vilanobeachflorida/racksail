package hosting

import (
	"context"
	"encoding/json"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// siteSpec is a site, as far as the tests need one: a resource of an
// account that the edge serves at some names.
type siteSpec struct {
	Domain string `json:"domain" doc:"The site's name"`
}

type siteStatus struct {
	store.Status
}

// siteKind stands in for the web module's sites, whose count plans limit.
var siteKind = store.Define[siteSpec, siteStatus](store.KindInfo{
	Name: "web.site", Prefix: "tsite", Scope: store.ScopeAccount, Title: "Site", Plural: "sites", Description: "A site the tests make.",
})

// env is a panel with the hosting module on, the modules it works with
// standing in with fakes, a routing table and notifications.
type env struct {
	*modulestest.Env
	m      *Module
	usage  *capabilitiestest.Usage
	dns    *capabilitiestest.DNS
	addrs  *capabilitiestest.Addresses
	table  *edge.Table
	notify *notify.Service
}

// shared is the server's address that isn't anyone's.
var shared = capabilities.NetworkAddress{ID: store.NewID("ip"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	usage := capabilitiestest.NewUsage(
		capabilities.UsageMeter{Name: MeterSites, Title: "Sites", Unit: capabilities.UsageCount, Kind: siteKind.Name()},
		capabilities.UsageMeter{Name: MeterBandwidth, Title: "Bandwidth", Unit: capabilities.UsageBytesPerMonth},
	)
	dns := capabilitiestest.NewDNS("brightweb.example")
	addrs := capabilitiestest.NewAddresses(shared,
		capabilities.NetworkAddress{ID: store.NewID("ip"), IP: netip.MustParseAddr("203.0.113.20"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
		capabilities.NetworkAddress{ID: store.NewID("ip"), IP: netip.MustParseAddr("203.0.113.21"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
		capabilities.NetworkAddress{ID: store.NewID("ip"), IP: netip.MustParseAddr("203.0.113.53"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressNameserver},
	)
	m := New()
	e := modulestest.New(t, modulestest.Options{
		Kinds: []store.Kind{siteKind, identity.UserKind},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			return []reconcile.Reconciler{account.Reconciler(svc.Kinds)}
		},
	},
		modulestest.StandIn("web", capabilities.Usage.Provide(usage)),
		modulestest.StandIn("network", capabilities.Addresses.Provide(addrs)),
		modulestest.StandIn("dns", capabilities.DNS.Provide(dns)),
		modulestest.StandIn("databases"),
		modulestest.StandIn("mail"),
		modulestest.StandIn("ai"),
		m,
	)
	// Resellers' grants reach their customers as the panel wires it.
	e.Services.Authorizer.(*auth.RoleAuthorizer).SetOwnership(account.NewOwnership(e.Store, m.Ownership(e.Services)))
	table := edge.NewTable()
	e.Services.Edge = table
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	n, err := notify.NewSQL(ctx, db, notify.Options{Store: e.Store, Log: e.Events, Authorizer: e.Services.Authorizer})
	if err != nil {
		t.Fatal(err)
	}
	e.Services.Notify = n
	// The modules it works with are on, as they are on most servers that
	// sell hosting.
	for _, id := range []string{"hosting", "network", "dns"} {
		e.TurnOn(t, id)
	}
	return &env{Env: e, m: m, usage: usage, dns: dns, addrs: addrs, table: table, notify: n}
}

// plan creates a plan of the server's, or of a reseller's.
func (e *env) plan(t *testing.T, scope store.Scope, spec PlanSpec) store.ID {
	t.Helper()
	id := store.NewID(Plan.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a plan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Plan.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	return id
}

// account opens an account, as the core does, which gives it its Linux
// user, home and slice on the simulated server.
func (e *env) account(t *testing.T, slug string, reseller store.ID) store.ID {
	t.Helper()
	id := store.NewID(account.Kind.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Open " + slug, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: id, Scope: store.AccountScope(id),
		Spec: modulestest.JSON(t, account.AccountSpec{Slug: slug, Name: "Account " + slug, Reseller: reseller}),
	}}})
	return id
}

// customer puts an account on a plan.
func (e *env) customer(t *testing.T, acct, plan store.ID, contact string) store.ID {
	t.Helper()
	id := store.NewID(Customer.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Put an account on a plan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Customer.Name(), ID: id, Scope: store.AccountScope(acct),
		Spec: modulestest.JSON(t, CustomerSpec{Plan: plan, Contact: Contact{Name: "Jo", Email: contact}}),
	}}})
	return id
}

// action takes an action on a customer.
func (e *env) action(t *testing.T, id store.ID, name string, input any) *changeset.ChangeSet {
	t.Helper()
	var raw json.RawMessage
	if input != nil {
		raw = modulestest.JSON(t, input)
	}
	return e.MustApply(t, changeset.Request{Title: name, Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Customer.Name(), ID: id, Action: name, Input: raw,
	}}})
}

// get reads a customer.
func (e *env) get(t *testing.T, id store.ID) *store.Object[CustomerSpec, CustomerStatus] {
	t.Helper()
	obj, err := Customer.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// startSlice has something run in an account's slice, as its sites would.
func (e *env) startSlice(t *testing.T, slug string) {
	t.Helper()
	if _, err := agent.StartUnit.Call(context.Background(), e.Agent, agent.UnitInput{Name: system.AccountSlice(slug)}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
}

// unit reads a unit's state on the simulated server.
func (e *env) unit(t *testing.T, name string) system.UnitState {
	t.Helper()
	st, err := e.Machine.Backend().Units.Status(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// emails lists who was emailed, and about what, newest first.
func (e *env) emails(t *testing.T) []*notify.Notification {
	t.Helper()
	list, _, err := e.notify.Deliveries(context.Background(), notify.DeliveryFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// waitEmails waits for observe hooks to email what they email.
func (e *env) waitEmails(t *testing.T, n int) []*notify.Notification {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		list := e.emails(t)
		if len(list) >= n || time.Now().After(deadline) {
			return list
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// hasField reports whether err says a field is wrong, for the reason d
// gives.
func hasField(err error, path string, d *i18n.Def) bool {
	if err == nil {
		return false
	}
	for _, f := range i18n.From(err).Fields {
		if f.Path == path && f.Code == d.Code {
			return true
		}
	}
	return false
}

// person is someone with a grant on one scope, making changes.
func person(name string, role auth.Role, scope store.Scope) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: name, Source: auth.SourceAPI, Grants: []auth.Grant{{Role: role, Scope: scope}}}
}
