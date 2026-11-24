package cluster

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/vilanobeachflorida/racksail/internal/system"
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
	// shortened are the accounts whose records were kept short, by TTL.
	shortened []shortened
	// fail is what pointing records elsewhere fails with, if anything.
	fail error
}

type shortened struct {
	account store.ID
	ttl     uint32
}

type repoint struct {
	account  store.ID
	from, to []netip.Addr
}

var _ capabilities.DNSMoves = (*movingDNS)(nil)

func (d *movingDNS) LowerTTLs(ctx context.Context, rd store.Reader, account store.ID, ttl uint32) ([]changeset.Change, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.shortened = append(d.shortened, shortened{account: account, ttl: ttl})
	return nil, nil
}

// short returns the accounts whose records were kept short since the last
// call, each once, and the TTLs they were kept at.
func (d *movingDNS) short() map[store.ID]uint32 {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[store.ID]uint32{}
	for _, s := range d.shortened {
		out[s.account] = s.ttl
	}
	d.shortened = nil
	return out
}

func (d *movingDNS) Repoint(ctx context.Context, rd store.Reader, account store.ID, from, to []netip.Addr) ([]changeset.Change, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail != nil {
		return nil, d.fail
	}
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

// moveAccount moves an account to a server of the cluster, the panel's own
// for "", cutting over as soon as its files are copied.
func moveAccount(t *testing.T, e *modulestest.Env, account, to store.ID) {
	t.Helper()
	e.MustApply(t, changeset.Request{Title: "Move an account", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, MoveSpec{Account: account, To: to, Cutover: CutoverAuto}),
	}}})
	e.Settle(t)
	moves, _, err := Move.List(t.Context(), e.Store, store.Query{Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	for _, mv := range moves {
		if mv.Spec.Account == account && mv.Spec.To == to {
			if mv.Status.Stage != StageCutOver {
				t.Fatalf("the move of %s stopped at %q: %s", account, mv.Status.Stage, mv.Status.Error)
			}
			return
		}
	}
	t.Fatalf("no move of %s", account)
}

// repointOf is the last time a move or failover pointed an account's
// records elsewhere.
func repointOf(t *testing.T, dns *movingDNS, account store.ID) repoint {
	t.Helper()
	got := dns.moves()
	for i := len(got) - 1; i >= 0; i-- {
		if got[i].account == account {
			return got[i]
		}
	}
	t.Fatalf("the records of %s weren't pointed anywhere: %+v", account, got)
	return repoint{}
}

// An account moving off the standby that took it over points its records
// away from the pair's failover address, which they point at there; one
// of the panel's own moving onto the standby gets the standby's addresses.
func TestMoveRepointsFromTheFailoverAddress(t *testing.T) {
	ctx := t.Context()
	floating, provider := store.NewID(floatingKind.Info().Prefix), store.NewID("nfprov")
	address := netip.MustParseAddr("203.0.113.40")
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{ID: floating, IP: address, Prefix: 32, Interface: "eth0", Role: capabilities.AddressReserved})
	dns := &movingDNS{DNS: capabilitiestest.NewDNS("example.com")}
	e, m, web2, _ := clusterOfTwoWith(t, []capabilities.Provision{capabilities.Addresses.Provide(addrs)}, []capabilities.Provision{capabilities.DNS.Provide(dns)})
	scope, _ := accountWithPage(t, e, "# v1\n")
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: floating, Kind: floatingKind.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, pageSpec{Name: address.String()})})
	}); err != nil {
		t.Fatal(err)
	}
	addrs.Failover(floating, provider)
	id := pairOf(t, e, m, web2, FailoverSpec{Method: FailoverFloatingIP, Address: floating, Provider: provider})
	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	// An account opened on the panel's own server once the standby serves.
	other, _ := accountWithPage(t, e, "# other\n")

	moveAccount(t, e, scope.ID, "")
	if got := repointOf(t, dns, scope.ID); !slices.Contains(got.from, address) {
		t.Errorf("moving off the standby pointed the records from %v, without the failover address %s they point at", got.from, address)
	}
	moveAccount(t, e, other.ID, web2)
	if got, want := repointOf(t, dns, other.ID), m.serverAddrs(ctx, web2); !slices.Equal(got.to, want) {
		t.Errorf("moving onto the standby pointed the records at %v, want its own %v", got.to, want)
	}
}

// An account moving onto the primary of a pair that fails over by floating
// IP points its records at the pair's failover address, which a failover
// carries to the standby with the account.
func TestMoveOntoAPrimaryPointsAtItsFailoverAddress(t *testing.T) {
	ctx := t.Context()
	floating, provider := store.NewID(floatingKind.Info().Prefix), store.NewID("nfprov")
	address := netip.MustParseAddr("203.0.113.40")
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{ID: floating, IP: address, Prefix: 32, Interface: "eth0", Role: capabilities.AddressReserved})
	dns := &movingDNS{DNS: capabilitiestest.NewDNS("example.com")}
	e, m, web2, _ := clusterOfTwoWith(t, []capabilities.Provision{capabilities.Addresses.Provide(addrs)}, []capabilities.Provision{capabilities.DNS.Provide(dns)})
	scope, _ := accountWithPage(t, e, "# v1\n")
	// web2 is the primary of a paused pair and holds its failover address;
	// the pair's standby, a server of its own, doesn't take part.
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		if err := tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: floating, Kind: floatingKind.Name(), Scope: store.ServerScope(), Server: web2}, Spec: modulestest.JSON(t, pageSpec{Name: address.String()})}); err != nil {
			return err
		}
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: store.NewID(Standby.Info().Prefix), Kind: Standby.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, StandbySpec{Name: "web2-standby", Primary: web2, Standby: store.NewID(Server.Info().Prefix), Paused: true,
				Failover: FailoverSpec{Method: FailoverFloatingIP, Address: floating, Provider: provider}})})
	}); err != nil {
		t.Fatal(err)
	}

	moveAccount(t, e, scope.ID, web2)
	got := repointOf(t, dns, scope.ID)
	if len(got.to) == 0 || got.to[0] != address {
		t.Errorf("moving onto the primary pointed the records at %v, not first at the failover address %s", got.to, address)
	}
	if want := m.serverAddrs(ctx, web2); !slices.Equal(got.to[1:], want) {
		t.Errorf("after the failover address, the records may point at %v, want the server's own %v", got.to[1:], want)
	}
}

// Failing back takes what the accounts that failed over gained on the
// standby meanwhile, such as a page added there, and leaves an account
// that moved off the standby since where it runs, with what it has there.
func TestFailbackTakesWhatTheStandbyGained(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	scope, _ := accountWithPage(t, e, "# v1\n")
	moved, movedPage := accountWithPage(t, e, "# v1\n")
	panelFiles, standbyFiles := e.Machine.Backend().Files, machine.Backend().Files
	id := pairOf(t, e, m, web2, FailoverSpec{})
	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}

	// A page added to an account while the standby serves runs there.
	e.MustApply(t, changeset.Request{Title: "Add a page", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: pageKind.Name(), Scope: scope, Spec: modulestest.JSON(t, pageSpec{Name: "news"}),
	}}})
	pages, _, err := pageKind.List(ctx, e.Store, store.Query{Scope: &scope, Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	var added store.ID
	for _, p := range pages {
		if p.Spec.Name == "news" {
			added = p.ID
		}
	}
	if r, err := e.Store.Get(ctx, added); err != nil || r.Server != web2 {
		t.Fatalf("the page added while the standby serves runs on %q, %v", r.Server, err)
	}
	mkdirs(t, standbyFiles, pageDir(added), system.Owner{})
	write(t, standbyFiles, pageDir(added)+"/news.md", "# news\n", 0o644, system.Owner{})

	// The other account moves back to the panel's own server on its own,
	// and changes there.
	moveAccount(t, e, moved.ID, "")
	write(t, panelFiles, pageDir(movedPage)+"/home.md", "# v2\n", 0o644, system.Owner{})

	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Store.Get(ctx, added); err != nil || r.Server != "" {
		t.Errorf("the page added on the standby runs on %q after failing back, %v", r.Server, err)
	}
	if got := read(t, panelFiles, pageDir(added)+"/news.md"); got != "# news\n" {
		t.Errorf("the page added on the standby holds %q on the panel's server after failing back", got)
	}
	if got := read(t, panelFiles, pageDir(movedPage)+"/home.md"); got != "# v2\n" {
		t.Errorf("the account that moved back on its own holds %q after failing back", got)
	}
}

// A failback that stopped half way, once it ran the account on the
// primary again but before it put the account's files there, stays
// failing back; tried again, it takes that account along too, with what
// changed on the standby.
func TestFailbackTriedAgainTakesWhatItMoved(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	scope, page := accountWithPage(t, e, "# v1\n")
	panelFiles, standbyFiles := e.Machine.Backend().Files, machine.Backend().Files
	id := pairOf(t, e, m, web2, FailoverSpec{})
	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	write(t, standbyFiles, pageDir(page)+"/home.md", "# v2\n", 0o644, system.Owner{})

	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, rid := range pair.Status.Resources {
		if err := (&servers{m: m}).Moved(ctx, rid, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) { st.State, st.Error = StateFailingBack, "web2 didn't answer" }); err != nil {
		t.Fatal(err)
	}
	// It makes no copies meanwhile.
	if pair, err = Standby.Get(ctx, e.Store, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(t, changeset.Request{Title: "Copy the pair", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Standby.Name(), ID: id, Action: "copy", Revision: pair.Revision,
	}}}); !ErrStandbyState.Is(err) {
		t.Errorf("copying while a failback that stopped waits: %v", err)
	}
	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := read(t, panelFiles, pageDir(page)+"/home.md"); got != "# v2\n" {
		t.Errorf("the page holds %q on the panel's server once failing back was tried again", got)
	}
	if r, err := e.Store.Get(ctx, scope.ID); err != nil || r.Server != "" {
		t.Errorf("the account runs on %q once failing back was tried again, %v", r.Server, err)
	}
	if pair, err := Standby.Get(ctx, e.Store, id); err != nil || pair.Status.State != StateStandingBy || len(pair.Status.Resources) > 0 {
		t.Errorf("the pair is %+v once failing back was tried again, %v", pair.Status, err)
	}
}

// A failback that stops before it ran anything on the primary again
// leaves the pair failed over, and accounts move meanwhile.
func TestFailbackStoppedEarlyLeavesThePairFailedOver(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwo(t)
	accountWithPage(t, e, "# v1\n")
	id := pairOf(t, e, m, web2, FailoverSpec{})
	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	// web2 is no longer a joined server the panel reaches.
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, web2)
		if err != nil {
			return err
		}
		var st ServerStatus
		if err := json.Unmarshal(r.Status, &st); err != nil {
			return err
		}
		st.JoinedAt = nil
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, web2, raw)
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.failback(ctx, id, nil); !ErrServerOffline.Is(err) {
		t.Fatalf("failing back from a standby the panel doesn't reach: %v", err)
	}
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if pair.Status.State != StateFailedOver || pair.Status.Error == "" {
		t.Errorf("the pair is %s with %q after a failback that ran nothing", pair.Status.State, pair.Status.Error)
	}
	if name, err := pairInMotion(ctx, e.Store, web2); err != nil || name != "" {
		t.Errorf("accounts wait for %q, %v, after a failback that ran nothing", name, err)
	}
}

// A failover that stops once it ran the accounts on the standby stays
// failing over, since they run there, to be tried again.
func TestFailoverStoppedLateStaysFailingOver(t *testing.T) {
	ctx := t.Context()
	dns := &movingDNS{DNS: capabilitiestest.NewDNS("example.com"), fail: errors.New("the zone is locked")}
	e, m, web2, _ := clusterOfTwoWith(t, nil, []capabilities.Provision{capabilities.DNS.Provide(dns)})
	scope, _ := accountWithPage(t, e, "# v1\n")
	id := pairOf(t, e, m, web2, FailoverSpec{})
	if err := m.failover(ctx, id, nil); err == nil || !strings.Contains(err.Error(), "the zone is locked") {
		t.Fatalf("failing over while the records can't be pointed at the standby: %v", err)
	}
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if pair.Status.State != StateFailingOver || pair.Status.Error == "" || !slices.Contains(pair.Status.Resources, scope.ID) {
		t.Errorf("a failover that stopped once it ran the account on the standby left %+v", pair.Status)
	}
	if r, err := e.Store.Get(ctx, scope.ID); err != nil || r.Server != web2 {
		t.Errorf("the account runs on %q, %v", r.Server, err)
	}
}

// Failing over can make one last copy first, while the primary still
// answers, so the standby has what changed since the copy before; a
// failover tried again can't, since it may run accounts on the standby
// already.
func TestFailoverCopiesFirst(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	_, page := accountWithPage(t, e, "# v1\n")
	panelFiles, standbyFiles := e.Machine.Backend().Files, machine.Backend().Files
	id := pairOf(t, e, m, web2, FailoverSpec{})
	write(t, panelFiles, pageDir(page)+"/home.md", "# v2\n", 0o644, system.Owner{})

	failover := func(input string) error {
		pair, err := Standby.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		change := changeset.Change{Op: changeset.OpAction, Kind: Standby.Name(), ID: id, Action: "failover", Revision: pair.Revision}
		if input != "" {
			change.Input = json.RawMessage(input)
		}
		_, err = e.Submit(t, changeset.Request{Title: "Fail over", DryRun: true, Changes: []changeset.Change{change}})
		return err
	}
	for _, input := range []string{"", `{"copyFirst":true}`} {
		if err := failover(input); err != nil {
			t.Errorf("previewing a failover with %q: %v", input, err)
		}
	}
	if err := m.failoverWith(ctx, id, FailoverInput{CopyFirst: true}, nil); err != nil {
		t.Fatal(err)
	}
	if got := read(t, standbyFiles, pageDir(page)+"/home.md"); got != "# v2\n" {
		t.Errorf("the page holds %q on the standby after a failover that copied first", got)
	}

	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) { st.State, st.Error = StateFailingOver, "web2 didn't answer" }); err != nil {
		t.Fatal(err)
	}
	if err := failover(`{"copyFirst":true}`); !ErrStandbyCopyFirst.Is(err) {
		t.Errorf("previewing a failover tried again that copies first: %v", err)
	}
	if err := failover(`{}`); err != nil {
		t.Errorf("previewing a failover tried again: %v", err)
	}
}

// A pair can't be removed while it copies, fails over or fails back, which
// would delete the copies a failover puts in place, and can be once that
// is done.
func TestStandbyRemovalWaitsForItsWork(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwo(t)
	accountWithPage(t, e, "# v1\n")
	id := pairOf(t, e, m, web2, FailoverSpec{})
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	remove := func() error {
		_, err := e.Submit(t, changeset.Request{Title: "Remove the pair", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpDelete, Kind: Standby.Name(), ID: id, Revision: pair.Revision,
		}}})
		return err
	}
	release, err := m.busy(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := remove(); !ErrStandbyState.Is(err) {
		t.Errorf("removing a pair while it copies: %v", err)
	}
	release()
	if err := remove(); err != nil {
		t.Errorf("removing a pair once it is done: %v", err)
	}
}

// An account doesn't move while a standby pair of the server it is on, or
// of the one it would go to, fails over or back, which moves the accounts
// between the pair's servers itself; once a failover stops, it does.
func TestMoveWaitsForAFailover(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwo(t)
	scope, _ := accountWithPage(t, e, "# v1\n")
	id := pairOf(t, e, m, web2, FailoverSpec{})
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) { st.State = StateFailingOver }); err != nil {
		t.Fatal(err)
	}
	move := func() error {
		_, err := e.Submit(t, changeset.Request{Title: "Move the account to web2", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
			Spec: modulestest.JSON(t, MoveSpec{Account: scope.ID, To: web2}),
		}}})
		return err
	}
	if err := move(); !ErrMoveFailover.Is(err) {
		t.Errorf("moving an account while its server fails over: %v", err)
	}
	// A failover that failed waits to be tried again.
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) { st.Error = "web2 didn't answer" }); err != nil {
		t.Fatal(err)
	}
	if err := move(); err != nil {
		t.Errorf("moving an account once the failover failed: %v", err)
	}
	// A failback that stopped half way left the accounts on both servers
	// until it is tried again.
	if err := m.writeStandby(ctx, id, func(st *StandbyStatus) { st.State = StateFailingBack }); err != nil {
		t.Fatal(err)
	}
	if err := move(); !ErrMoveFailover.Is(err) {
		t.Errorf("moving an account while a failback that stopped waits: %v", err)
	}
}
