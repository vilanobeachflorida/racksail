package cluster

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// pairOf pairs the panel's server with web2, paused so the test's copies
// are its own, and makes the first copy.
func pairOf(t *testing.T, e *modulestest.Env, m *Module, web2 store.ID, failover FailoverSpec) store.ID {
	t.Helper()
	ctx := t.Context()
	e.MustApply(t, changeset.Request{Title: "Pair the panel's server with web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Standby.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, StandbySpec{Name: "panel-standby", Standby: web2, Paused: true, Failover: failover}),
	}}})
	pairs, _, err := Standby.List(ctx, e.Store, store.Query{Limit: 1})
	if err != nil || len(pairs) != 1 {
		t.Fatalf("pairs = %v, %v", pairs, err)
	}
	if err := m.copyStandby(ctx, pairs[0].ID, nil); err != nil {
		t.Fatal(err)
	}
	return pairs[0].ID
}

// Failing over by floating IP routes the pair's failover address through
// the provider account that reaches the standby, places it there and has
// the standby take it over, all through network.addresses; failing back
// routes it through the account that routed it before and has the primary
// take it back.
func TestFailoverByFloatingIP(t *testing.T) {
	ctx := t.Context()
	addrs := capabilitiestest.NewAddresses()
	e, m, web2, _ := clusterOfTwoWith(t, []capabilities.Provision{capabilities.Addresses.Provide(addrs)}, nil)
	scope, _ := accountWithPage(t, e, "# v1\n")
	floating := store.NewID(floatingKind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: floating, Kind: floatingKind.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, pageSpec{Name: "203.0.113.40"})})
	}); err != nil {
		t.Fatal(err)
	}
	primaryAccount, standbyAccount := store.NewID("nfprov"), store.NewID("nfprov")
	addrs.Failover(floating, primaryAccount)
	id := pairOf(t, e, m, web2, FailoverSpec{Method: FailoverFloatingIP, Address: floating, Provider: standbyAccount})

	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"route " + string(floating) + " " + string(standbyAccount), "take-over " + string(floating)}
	if got := addrs.FailoverMoves(); !slices.Equal(got, want) {
		t.Errorf("failing over moved the address with %q, want %q", got, want)
	}
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil || pair.Status.State != StateFailedOver || pair.Status.Provider != primaryAccount {
		t.Fatalf("after failing over: %+v, %v", pair.Status, err)
	}
	for _, rid := range []store.ID{floating, scope.ID} {
		if r, err := e.Store.Get(ctx, rid); err != nil || r.Server != web2 {
			t.Errorf("%s is on %q after failing over, %v", rid, r.Server, err)
		}
	}

	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	want = append(want, "route "+string(floating)+" "+string(primaryAccount), "take-over "+string(floating))
	if got := addrs.FailoverMoves(); !slices.Equal(got, want) {
		t.Errorf("failing back moved the address with %q, want %q", got, want)
	}
	if p, _, _ := addrs.FailoverProvider(ctx, e.Store, floating); p != primaryAccount {
		t.Errorf("after failing back the address is routed through %s, want %s", p, primaryAccount)
	}
	for _, rid := range []store.ID{floating, scope.ID} {
		if r, err := e.Store.Get(ctx, rid); err != nil || r.Server != "" {
			t.Errorf("%s is on %q after failing back, %v", rid, r.Server, err)
		}
	}
}

// The records of the accounts of a pair that fails over by floating IP
// point at its address, which follows them to the standby and back; the
// standby's own accounts point at the standby's addresses throughout.
func TestAccountAddressesFollowTheFailoverAddress(t *testing.T) {
	ctx := t.Context()
	floating := store.NewID(floatingKind.Info().Prefix)
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{ID: floating, IP: netip.MustParseAddr("203.0.113.40"), Prefix: 32, Interface: "eth0", Role: capabilities.AddressReserved})
	e, m, web2, _ := clusterOfTwoWith(t, []capabilities.Provision{capabilities.Addresses.Provide(addrs)}, nil)
	scope, _ := accountWithPage(t, e, "# v1\n")
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: floating, Kind: floatingKind.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, pageSpec{Name: "203.0.113.40"})})
	}); err != nil {
		t.Fatal(err)
	}
	addrs.Failover(floating, store.NewID("nfprov"))
	id := pairOf(t, e, m, web2, FailoverSpec{Method: FailoverFloatingIP, Address: floating, Provider: store.NewID("nfprov")})
	c := &servers{m: m}
	there := e.Account(t)
	if err := c.Moved(ctx, there.ID, web2); err != nil {
		t.Fatal(err)
	}
	pointsAt := func(account store.ID) string {
		t.Helper()
		list, ok, err := c.AccountAddresses(ctx, e.Store, account)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range list {
			out = append(out, a.String())
		}
		if !ok {
			return "the panel's"
		}
		return strings.Join(out, " ")
	}
	if got := pointsAt(there.ID); got != "10.0.0.12" {
		t.Errorf("an account on the standby points at %q while the primary serves", got)
	}

	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := pointsAt(scope.ID); got != "203.0.113.40" {
		t.Errorf("an account the standby took over points at %q", got)
	}
	// The standby's own account keeps its address, which stays the
	// standby's once the address moves back.
	if got := pointsAt(there.ID); got != "10.0.0.12" {
		t.Errorf("an account on the standby points at %q once the standby serves", got)
	}

	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := pointsAt(scope.ID); got != "the panel's" {
		t.Errorf("an account back on the panel's own server points at %q", got)
	}
	if got := pointsAt(there.ID); got != "10.0.0.12" {
		t.Errorf("an account on the standby points at %q once the primary serves again", got)
	}
}

// A pair fails over by floating IP only through an address a provider
// routes: one naming another address is refused, and one whose address no
// provider routes any more says so when it would fail over.
func TestFailoverByFloatingIPNeedsFailoverAddress(t *testing.T) {
	ctx := t.Context()
	addrs := capabilitiestest.NewAddresses()
	e, m, web2, _ := clusterOfTwoWith(t, []capabilities.Provision{capabilities.Addresses.Provide(addrs)}, nil)
	accountWithPage(t, e, "# v1\n")
	floating, provider := store.NewID(floatingKind.Info().Prefix), store.NewID("nfprov")
	failover := FailoverSpec{Method: FailoverFloatingIP, Address: floating, Provider: provider}
	if _, err := e.Submit(t, changeset.Request{Title: "Pair the panel's server with web2", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Standby.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, StandbySpec{Name: "panel-standby", Standby: web2, Paused: true, Failover: failover}),
	}}}); !ErrStandbyAddress.Is(err) {
		t.Errorf("a pair failing over to an address no provider routes: %v", err)
	}
	addrs.Failover(floating, store.NewID("nfprov"))
	id := pairOf(t, e, m, web2, failover)
	addrs.Failover(floating, "")
	if err := m.failover(ctx, id, nil); !ErrStandbyAddress.Is(err) {
		t.Fatalf("failing over to an address no provider routes any more: %v", err)
	}
	if got := addrs.FailoverMoves(); len(got) != 0 {
		t.Errorf("the address moved: %q", got)
	}
}

// movingDNS is dns.records with the account moves the cluster asks of it.
type movingDNS struct {
	*capabilitiestest.DNS
	mu        sync.Mutex
	repointed []repoint
}

type repoint struct {
	account  store.ID
	from, to []netip.Addr
}

var _ capabilities.DNSMoves = (*movingDNS)(nil)

func (d *movingDNS) LowerTTLs(ctx context.Context, rd store.Reader, account store.ID, ttl uint32) ([]changeset.Change, error) {
	return nil, nil
}

func (d *movingDNS) Repoint(ctx context.Context, rd store.Reader, account store.ID, from, to []netip.Addr) ([]changeset.Change, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.repointed = append(d.repointed, repoint{account: account, from: from, to: to})
	return nil, nil
}

func (d *movingDNS) moves() []repoint {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.repointed)
}

// Failing over by DNS points the records of the accounts that moved at
// the standby's addresses, and failing back at the primary's again.
func TestFailoverByDNS(t *testing.T) {
	ctx := t.Context()
	dns := &movingDNS{DNS: capabilitiestest.NewDNS("example.com")}
	e, m, web2, _ := clusterOfTwoWith(t, nil, []capabilities.Provision{capabilities.DNS.Provide(dns)})
	scope, _ := accountWithPage(t, e, "# v1\n")
	id := pairOf(t, e, m, web2, FailoverSpec{})
	panel, standby := m.serverAddrs(ctx, ""), m.serverAddrs(ctx, web2)
	if len(standby) == 0 {
		t.Fatal("web2 has no addresses to point records at")
	}

	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	got := dns.moves()
	if len(got) != 1 || got[0].account != scope.ID || !slices.Equal(got[0].from, panel) || !slices.Equal(got[0].to, standby) {
		t.Fatalf("failing over pointed records %+v, want %s's from %v to %v", got, scope.ID, panel, standby)
	}
	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	got = dns.moves()
	if len(got) != 2 || got[1].account != scope.ID || !slices.Equal(got[1].from, standby) || !slices.Equal(got[1].to, panel) {
		t.Fatalf("failing back pointed records %+v, want %s's from %v to %v", got, scope.ID, standby, panel)
	}
}
