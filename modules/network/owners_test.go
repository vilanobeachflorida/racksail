package network

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What network.addresses, network.bridges and network.firewall change for
// a resource is for that resource, so its owner may have it made; any other
// change of the server's network is the server admins' alone.
func TestChangesMadeForOthers(t *testing.T) {
	gone := time.Now()
	deleted := func(m store.Meta) store.Meta { m.DeletedAt = &gone; return m }
	addr := func(role capabilities.AddressRole, owner store.ID) *store.Object[AddressSpec, AddressStatus] {
		return &store.Object[AddressSpec, AddressStatus]{Spec: AddressSpec{Address: "203.0.113.20", Prefix: 24, Interface: "enp1s0", Role: role, Owner: owner}}
	}
	site := store.ID("site_1")
	addresses := []struct {
		name      string
		old, next *store.Object[AddressSpec, AddressStatus]
		want      []store.ID
	}{
		{"dedicated", addr(capabilities.AddressDedicated, ""), addr(capabilities.AddressDedicated, site), []store.ID{site}},
		{"made its mail address", addr(capabilities.AddressDedicated, site), addr(capabilities.AddressMail, site), []store.ID{site}},
		{"freed", addr(capabilities.AddressDedicated, site), addr(capabilities.AddressDedicated, ""), []store.ID{site}},
		{"taken from another", addr(capabilities.AddressDedicated, "site_2"), addr(capabilities.AddressDedicated, site), nil},
		{"a shared address taken", addr(capabilities.AddressShared, ""), addr(capabilities.AddressDedicated, site), nil},
		{"created", nil, addr(capabilities.AddressDedicated, site), nil},
	}
	moved := addr(capabilities.AddressDedicated, site)
	moved.Spec.Interface = "enp2s0"
	addresses = append(addresses, struct {
		name      string
		old, next *store.Object[AddressSpec, AddressStatus]
		want      []store.ID
	}{"moved to another interface", addr(capabilities.AddressDedicated, ""), moved, nil})
	for _, c := range addresses {
		got, ok := addressOwners(c.next, c.old)
		if ok != (c.want != nil) || !slices.Equal(got, c.want) {
			t.Errorf("address %s: %v, %v; want %v", c.name, got, ok, c.want)
		}
	}

	vm, ct := store.ID("vm_1"), store.ID("ct_1")
	bridge := func(auto bool, users ...store.ID) *store.Object[BridgeSpec, BridgeStatus] {
		return &store.Object[BridgeSpec, BridgeStatus]{Spec: BridgeSpec{Name: "rsbr0", Mode: capabilities.BridgeNAT, Subnets: []string{"10.64.0.0/24"}, Auto: auto, Users: users}}
	}
	last := bridge(true, vm)
	last.Meta = deleted(last.Meta)
	renamed := bridge(true, vm, ct)
	renamed.Spec.Subnets = []string{"10.64.9.0/24"}
	bridges := []struct {
		name      string
		old, next *store.Object[BridgeSpec, BridgeStatus]
		want      []store.ID
	}{
		{"made for one", nil, bridge(true, vm), []store.ID{vm}},
		{"joined", bridge(true, vm), bridge(true, vm, ct), []store.ID{ct}},
		{"left", bridge(true, vm, ct), bridge(true, vm), []store.ID{ct}},
		{"gone with the last", bridge(true, vm), last, []store.ID{vm}},
		{"made by hand", nil, bridge(false, vm), nil},
		{"joined while its network changed", bridge(true, vm), renamed, nil},
		{"nothing changed", bridge(true, vm), bridge(true, vm), nil},
	}
	for _, c := range bridges {
		got, ok := bridgeOwners(c.next, c.old)
		if ok != (c.want != nil) || !slices.Equal(got, c.want) {
			t.Errorf("bridge %s: %v, %v; want %v", c.name, got, ok, c.want)
		}
	}

	opening := func(owner store.ID) *store.Resource {
		r, err := Opening.Encode(&store.Object[OpeningSpec, OpeningStatus]{Meta: store.Meta{ID: "netopen_1", Kind: Opening.Name(), Scope: store.ServerScope()}, Spec: OpeningSpec{Owner: owner, OwnerKind: "containers.app"}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if got, ok := Opening.ChangeOwners(opening("app_1"), nil); !ok || !slices.Equal(got, []store.ID{"app_1"}) {
		t.Errorf("an app's openings = %v, %v", got, ok)
	}
	if _, ok := Opening.ChangeOwners(opening("app_2"), opening("app_1")); ok {
		t.Error("openings handed to another resource were made for it")
	}
}

// An opening that stands only as made for its owner reaches only what is
// the owner's: a forward on its own addresses to its own bridge, and an
// opening on the shared addresses on a port nothing else uses.
func TestOwnersOpeningsReachOnlyWhatIsTheirs(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	acct, other, third, fourth := e.Account(t), e.Account(t), e.Account(t), e.Account(t)
	app := acct.ID
	e.MustApply(t, changeset.Request{Title: "Dedicate an address and a bridge", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: spec(t, AddressSpec{
			Address: "192.0.2.30", Prefix: 24, Interface: "enp9s0", External: true, Role: capabilities.AddressDedicated, Owner: acct.ID,
		})},
		{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: spec(t, AddressSpec{
			Address: "192.0.2.31", Prefix: 24, Interface: "enp9s0", External: true, Role: capabilities.AddressDedicated, Owner: third.ID,
		})},
		{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: spec(t, AddressSpec{
			Address: "192.0.2.53", Prefix: 24, Interface: "enp9s0", External: true, Role: capabilities.AddressNameserver,
		})},
		{Op: changeset.OpCreate, Kind: Bridge.Name(), Scope: store.ServerScope(), Spec: spec(t, BridgeSpec{
			Name: "rsbr7", Mode: capabilities.BridgeNAT, Subnets: []string{"10.77.0.0/24"}, Users: []store.ID{app},
		})},
		{Op: changeset.OpCreate, Kind: Opening.Name(), Scope: store.ServerScope(), Spec: spec(t, OpeningSpec{
			Owner: other.ID, OwnerKind: "accounts.account", Openings: []capabilities.FirewallOpening{{Name: "game", Protocol: "udp", Port: 27015, Description: "Game"}},
		})},
		{Op: changeset.OpCreate, Kind: Opening.Name(), Scope: store.ServerScope(), Spec: spec(t, OpeningSpec{
			Owner: fourth.ID, OwnerKind: "core.publication", Openings: []capabilities.FirewallOpening{{Name: "https", Protocol: "tcp", Port: 443, Description: "HTTPS"}},
		})},
	}})
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: acct}}}
	checkAs := func(actor *auth.Actor, kind string, op capabilities.FirewallOpening) error {
		return m.checkOwnersOpening(ctx, &hooks.Context{Actor: actor, Change: &changeset.ResourceChange{
			Op: changeset.OpCreate, Kind: Opening.Name(), ID: "netopen_x", Scope: store.ServerScope(),
			After: spec(t, OpeningSpec{Owner: app, OwnerKind: kind, Openings: []capabilities.FirewallOpening{op}}),
		}})
	}
	check := func(actor *auth.Actor, op capabilities.FirewallOpening) error {
		return checkAs(actor, "accounts.account", op)
	}
	own, shared := netip.MustParseAddr("192.0.2.30"), netip.MustParseAddr("203.0.113.10")
	theirs, nameserver := netip.MustParseAddr("192.0.2.31"), netip.MustParseAddr("192.0.2.53")
	forward := func(to []netip.Addr, behind string) capabilities.FirewallOpening {
		return capabilities.FirewallOpening{Name: "https", Protocol: "tcp", Port: 443, To: to, Description: "HTTPS",
			Forward: &capabilities.PortForward{Address: netip.MustParseAddr(behind)}}
	}
	cases := []struct {
		name string
		op   capabilities.FirewallOpening
		want *i18n.Def
	}{
		{"a forward on every address", forward(nil, "10.77.0.50"), ErrOwnerForward},
		{"a forward on a shared address", forward([]netip.Addr{shared}, "10.77.0.50"), ErrOwnerForward},
		{"a forward on its own address to someone else's network", forward([]netip.Addr{own}, "10.64.0.50"), ErrOwnerForwardTarget},
		{"a forward on its own address to its bridge", forward([]netip.Addr{own}, "10.77.0.50"), nil},
		{"SSH on the shared addresses", capabilities.FirewallOpening{Name: "ssh", Protocol: "tcp", Port: 20, ToPort: 30, Description: "SSH"}, ErrOwnerPortTaken},
		{"the panel's port", capabilities.FirewallOpening{Name: "panel", Protocol: "tcp", Port: 8443, Description: "Panel"}, ErrOwnerPortTaken},
		{"another owner's port", capabilities.FirewallOpening{Name: "game", Protocol: "udp", Port: 27015, To: []netip.Addr{shared}, Description: "Game"}, ErrOwnerPortTaken},
		// To every address is to its own address, where the port is free.
		{"another owner's port, to every address", capabilities.FirewallOpening{Name: "game", Protocol: "udp", Port: 27015, Description: "Game"}, nil},
		{"a port on another account's address", capabilities.FirewallOpening{Name: "web", Protocol: "tcp", Port: 8080, To: []netip.Addr{theirs}, Description: "Web"}, ErrOwnerAddress},
		{"a port on the nameserver's address", capabilities.FirewallOpening{Name: "dns", Protocol: "udp", Port: 5353, To: []netip.Addr{nameserver}, Description: "DNS"}, ErrOwnerAddress},
		{"a port nothing uses", capabilities.FirewallOpening{Name: "minecraft", Protocol: "tcp", Port: 25565, Description: "Minecraft"}, nil},
		{"any port on its own address", capabilities.FirewallOpening{Name: "game", Protocol: "udp", Port: 27015, To: []netip.Addr{own}, Description: "Game"}, nil},
	}
	for _, c := range cases {
		err := check(owner, c.op)
		if (c.want == nil) != (err == nil) || (c.want != nil && !strings.Contains(fmt.Sprint(i18n.From(err).Fields), string(c.want.Code))) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	// The edge answers HTTPS for every publication, so another account's
	// publication takes nothing from this one's; an app of the account's
	// can't have the port there.
	https := capabilities.FirewallOpening{Name: "https", Protocol: "tcp", Port: 443, To: []netip.Addr{shared}, Description: "HTTPS"}
	if err := checkAs(owner, "core.publication", https); err != nil {
		t.Errorf("a publication's HTTPS beside another's: %v", err)
	}
	if err := check(owner, https); err == nil || !strings.Contains(fmt.Sprint(i18n.From(err).Fields), string(ErrOwnerPortTaken.Code)) {
		t.Errorf("an app's HTTPS where a publication has it: %v", err)
	}
	// A server admin makes any of them.
	if err := check(e.Admin, forward(nil, "10.64.0.50")); err != nil {
		t.Errorf("an admin's forward: %v", err)
	}
	// What is routed reaches every network the server does, so only a
	// server admin routes anything.
	route := func(actor *auth.Actor) error {
		return m.checkOwnersOpening(ctx, &hooks.Context{Actor: actor, Change: &changeset.ResourceChange{
			Op: changeset.OpCreate, Kind: Opening.Name(), ID: "netopen_x", Scope: store.ServerScope(),
			After: spec(t, OpeningSpec{Owner: app, OwnerKind: "accounts.account", Openings: []capabilities.FirewallOpening{}, Routes: []capabilities.FirewallRoute{{
				Interface: "wg9", Networks: []netip.Prefix{netip.MustParsePrefix("10.9.0.0/24")}, Description: "VPN",
			}}}),
		}})
	}
	if err := route(owner); err == nil || !strings.Contains(fmt.Sprint(i18n.From(err).Fields), string(i18n.ErrForbidden.Code)) {
		t.Errorf("an account's owner routed through the server: %v", err)
	}
	if err := route(e.Admin); err != nil {
		t.Errorf("an admin's route: %v", err)
	}
}

// An address dedicated to an account's reseller is the account's own too,
// and one dedicated to another reseller isn't.
func TestOwnersOpeningsOnTheirResellersAddresses(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	reseller, otherReseller := store.NewID("rsl"), store.NewID("rsl")
	acct := store.NewID(account.Kind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		if err := tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: acct, Kind: account.Kind.Name(), Scope: store.AccountScope(acct)},
			Spec: modulestest.JSON(t, account.AccountSpec{Slug: "a" + strings.ToLower(string(acct[len(acct)-8:])), Name: "Customer", Reseller: reseller})}); err != nil {
			return err
		}
		for owner, ip := range map[store.ID]string{reseller: "192.0.2.40", otherReseller: "192.0.2.41"} {
			r, err := Address.Encode(&store.Object[AddressSpec, AddressStatus]{
				Meta: store.Meta{ID: store.NewID(Address.Info().Prefix), Kind: Address.Name(), Scope: store.ServerScope()},
				Spec: AddressSpec{Address: ip, Prefix: 24, Interface: "enp9s0", External: true, Role: capabilities.AddressDedicated, Owner: owner},
			})
			if err != nil {
				return err
			}
			if err := tx.Create(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(acct)}}}
	panel := func(on string) error {
		return m.checkOwnersOpening(ctx, &hooks.Context{Actor: owner, Change: &changeset.ResourceChange{
			Op: changeset.OpCreate, Kind: Opening.Name(), ID: "netopen_x", Scope: store.ServerScope(),
			After: spec(t, OpeningSpec{Owner: acct, OwnerKind: "accounts.account", Openings: []capabilities.FirewallOpening{
				{Name: "admin", Protocol: "tcp", Port: 8443, To: []netip.Addr{netip.MustParseAddr(on)}, Description: "Admin"},
			}}),
		}})
	}
	if err := panel("192.0.2.40"); err != nil {
		t.Errorf("the panel's port on the reseller's address: %v", err)
	}
	if err := panel("192.0.2.41"); err == nil || !strings.Contains(fmt.Sprint(i18n.From(err).Fields), string(ErrOwnerAddress.Code)) {
		t.Errorf("the panel's port on another reseller's address: %v", err)
	}
}

// What a resource placed on another server of the cluster opens is that
// server's to open, which the cluster module does: this server's firewall
// leaves it out, and AllOpenings lists it with the rest, by owner.
func TestOpeningsOfAnotherServer(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	fw, err := capabilities.Firewall.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	here, there := e.Account(t).ID, store.NewID(account.Kind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: there, Kind: account.Kind.Name(), Scope: store.AccountScope(there), Server: store.NewID("srv")},
			Spec: modulestest.JSON(t, account.AccountSpec{Slug: "elsewhere", Name: "Elsewhere"})})
	}); err != nil {
		t.Fatal(err)
	}
	for owner, port := range map[store.ID]uint16{here: 25565, there: 25566} {
		changes, err := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{
			Owner:    capabilities.Owner{ID: owner, Kind: account.Kind.Name(), Scope: store.AccountScope(owner)},
			Openings: []capabilities.FirewallOpening{{Name: "game", Protocol: "tcp", Port: port, Description: "Game server"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		e.MustApply(t, changeset.Request{Title: "Open a game server's port", Changes: changes})
	}
	ruleset, err := e.Machine.Backend().Firewall.Ruleset(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ruleset), "25565") || strings.Contains(string(ruleset), "25566") {
		t.Errorf("the ruleset should open what runs here alone; it has:\n%s", ruleset)
	}
	all, err := fw.(capabilities.AllFirewallOpenings).AllOpenings(ctx, e.Store)
	if err != nil || len(all[here]) != 1 || len(all[there]) != 1 || all[there][0].Port != 25566 {
		t.Errorf("every opening = %+v, %v", all, err)
	}
}
