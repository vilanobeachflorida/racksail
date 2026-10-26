package network

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// appSpec is what an app of the tests asks the network for.
type appSpec struct {
	Openings []capabilities.FirewallOpening `json:"openings,omitempty"`
	Bridge   capabilities.BridgeMode        `json:"bridge,omitempty"`
	Address  bool                           `json:"address,omitempty"`
}

var appKind = store.Define[appSpec, store.Status](store.KindInfo{
	Name: "apps.app", Prefix: "app", Scope: store.ScopeAccount, Title: "App", Plural: "apps",
	Description: "An app of an account that needs the server's network, for the tests of what is made for accounts.",
})

var appsManifest = []byte(`id: apps
name: Apps
description: Apps of accounts, for the network module's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {requires: [network]}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 1, diskMB: 1}
upstream: []
`)

// appsModule asks the network for what its apps need from its hooks, as
// the modules that serve accounts' apps, sites and VMs do. extra, when set,
// adds changes of its own, as a module that misbehaves would.
type appsModule struct {
	modules.Base
	mu    sync.Mutex
	extra func(ctx context.Context, rd store.Reader, app changeset.ResourceChange) []changeset.Change
	// keep leaves what an app had when it goes, as a module that is off
	// would.
	keep bool
}

func (a *appsModule) Kinds() []store.Kind { return []store.Kind{appKind} }

func (a *appsModule) Hooks(svc *modules.Services) []hooks.Registration {
	need := func(ctx context.Context, c *hooks.Context) error {
		rd, _ := store.ReaderFrom(ctx)
		for _, i := range c.Changes {
			app := c.ChangeSet.Changes[i]
			owner := capabilities.Owner{ID: app.ID, Kind: app.Kind, Scope: app.Scope}
			var spec appSpec
			if err := json.Unmarshal(app.After, &spec); err != nil {
				return err
			}
			var changes []changeset.Change
			if len(spec.Openings) > 0 {
				fw, _ := capabilities.Firewall.Get(svc.Capabilities)
				open, err := fw.Open(ctx, rd, capabilities.OpeningsRequest{Owner: owner, Openings: spec.Openings})
				if err != nil {
					return err
				}
				changes = append(changes, open...)
			}
			if spec.Bridge != "" {
				bridges, _ := capabilities.Bridges.Get(svc.Capabilities)
				plan, err := bridges.Ensure(ctx, rd, capabilities.BridgeRequest{Owner: owner, Mode: spec.Bridge})
				if err != nil {
					return err
				}
				changes = append(changes, plan.Changes...)
			}
			if spec.Address {
				addrs, _ := capabilities.Addresses.Get(svc.Capabilities)
				plan, err := addrs.Assign(ctx, rd, capabilities.AddressRequest{Owner: owner, Family: 4})
				if err != nil {
					return err
				}
				changes = append(changes, plan.Changes...)
			}
			a.mu.Lock()
			extra := a.extra
			a.mu.Unlock()
			if extra != nil {
				changes = append(changes, extra(ctx, rd, app)...)
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
		return nil
	}
	gone := func(ctx context.Context, c *hooks.Context) error {
		a.mu.Lock()
		keep := a.keep
		a.mu.Unlock()
		if keep {
			return nil
		}
		rd, _ := store.ReaderFrom(ctx)
		fw, _ := capabilities.Firewall.Get(svc.Capabilities)
		bridges, _ := capabilities.Bridges.Get(svc.Capabilities)
		addrs, _ := capabilities.Addresses.Get(svc.Capabilities)
		for _, i := range c.Changes {
			id := c.ChangeSet.Changes[i].ID
			for _, release := range []func(context.Context, store.Reader, store.ID) ([]changeset.Change, error){fw.Close, bridges.Release, addrs.Release} {
				changes, err := release(ctx, rd, id)
				if err != nil {
					return err
				}
				if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
					return err
				}
			}
		}
		return nil
	}
	reg := func(op string, fn func(context.Context, *hooks.Context) error) hooks.Registration {
		return hooks.Registration{Point: hooks.KindPoint(appKind.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: "module:apps", Failure: hooks.Block, OnModify: fn}
	}
	return []hooks.Registration{reg("create", need), reg("update", need), reg("delete", gone)}
}

func (a *appsModule) misbehave(fn func(ctx context.Context, rd store.Reader, app changeset.ResourceChange) []changeset.Change) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.extra = fn
}

// An account's own apps get what they need from the server's network
// through the module's hooks, and nothing that is another account's or the
// server's own: no port on another account's address, no seat on another
// account's bridge, no address dedicated to someone else, and nothing of
// what was made for another account's apps changed or removed.
func TestAccountsReachOnlyWhatIsTheirs(t *testing.T) {
	apps := &appsModule{Base: modules.NewBase(appsManifest)}
	e, _ := started(t, modulestest.Options{}, apps)
	e.TurnOn(t, "apps")
	ctx := context.Background()
	for _, ip := range []string{"192.0.2.40", "192.0.2.41", "192.0.2.42"} {
		e.MustApply(t, changeset.Request{Title: "A free address", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(),
			Spec: spec(t, AddressSpec{Address: ip, Prefix: 24, Interface: "enp9s0", External: true, Role: capabilities.AddressDedicated}),
		}}})
	}
	ownerOf := func(scope store.Scope) *auth.Actor {
		return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Source: auth.SourceUI, Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
	}
	ours, theirs := e.Account(t), e.Account(t)
	us, them := ownerOf(ours), ownerOf(theirs)
	newApp := func(scope store.Scope, s appSpec) changeset.Change {
		return changeset.Change{Op: changeset.OpCreate, Kind: appKind.Name(), Scope: scope, Spec: spec(t, s)}
	}
	apply := func(actor *auth.Actor, change changeset.Change) *changeset.ChangeSet {
		t.Helper()
		cs, err := e.Pipeline.Submit(ctx, changeset.Request{Actor: actor, Changes: []changeset.Change{change}})
		if err != nil {
			t.Fatal(err)
		}
		e.Settle(t)
		cs, _ = e.Pipeline.Get(ctx, cs.ID)
		if cs.State != changeset.StateApplied {
			t.Fatalf("%s = %s: %s", cs.Title, cs.State, cs.Error)
		}
		return cs
	}
	game := capabilities.FirewallOpening{Name: "game", Protocol: "udp", Port: 27015, Description: "Game"}

	// The other account's app, with its opening, NAT bridge and address.
	theirApp := apply(them, newApp(theirs, appSpec{Openings: []capabilities.FirewallOpening{game}, Bridge: capabilities.BridgeNAT, Address: true})).Changes[0].ID
	theirAddress := addressOwnedBy(t, e, theirApp)
	theirOpening, _ := openingOf(ctx, e.Store, theirApp)
	theirBridge := bridgeWith(t, e, theirApp)
	if theirAddress == nil || theirOpening == nil || theirBridge == nil {
		t.Fatalf("their app's address %v, opening %v and bridge %v", theirAddress, theirOpening, theirBridge)
	}

	// Ours gets the same, of its own: the port is free on its own address,
	// and its bridge isn't theirs.
	ourApp := apply(us, newApp(ours, appSpec{Openings: []capabilities.FirewallOpening{game}, Bridge: capabilities.BridgeNAT, Address: true})).Changes[0].ID
	ourAddress, ourBridge := addressOwnedBy(t, e, ourApp), bridgeWith(t, e, ourApp)
	if ourAddress == nil || ourAddress.ID == theirAddress.ID || ourBridge == nil || ourBridge.ID == theirBridge.ID {
		t.Fatalf("our app's address %v and bridge %v", ourAddress, ourBridge)
	}
	if o, _ := openingOf(ctx, e.Store, ourApp); o == nil {
		t.Fatal("our app has no opening")
	}

	refused := func(name string, s appSpec, extra func(ctx context.Context, rd store.Reader, app changeset.ResourceChange) []changeset.Change, want *i18n.Def) {
		t.Helper()
		apps.misbehave(extra)
		defer apps.misbehave(nil)
		_, err := e.Pipeline.Submit(ctx, changeset.Request{Actor: us, Changes: []changeset.Change{newApp(ours, s)}})
		if err == nil || (!want.Is(err) && !strings.Contains(fieldCodes(err), string(want.Code))) {
			t.Errorf("%s = %v, want %s", name, err, want.Code)
		}
	}
	theirIP := netip.MustParseAddr(theirAddress.Spec.Address)
	refused("a port on their address", appSpec{Openings: []capabilities.FirewallOpening{{Name: "web", Protocol: "tcp", Port: 8080, To: []netip.Addr{theirIP}, Description: "Web"}}}, nil, ErrOwnerAddress)
	joinTheirs := func(ctx context.Context, rd store.Reader, app changeset.ResourceChange) []changeset.Change {
		b, _ := Bridge.Get(ctx, rd, theirBridge.ID)
		s := b.Spec
		s.Users = append(slices.Clone(s.Users), app.ID)
		return []changeset.Change{{Op: changeset.OpUpdate, Kind: Bridge.Name(), ID: b.ID, Spec: spec(t, s)}}
	}
	refused("a seat on their bridge", appSpec{}, joinTheirs, ErrOwnerBridge)
	moveTheirs := func(ctx context.Context, rd store.Reader, app changeset.ResourceChange) []changeset.Change {
		s := theirAddress.Spec
		s.Owner = app.ID
		return []changeset.Change{{Op: changeset.OpUpdate, Kind: Address.Name(), ID: theirAddress.ID, Spec: spec(t, s)}}
	}
	refused("their address taken", appSpec{}, moveTheirs, i18n.ErrForbidden)
	freeTheirs := func(ctx context.Context, rd store.Reader, app changeset.ResourceChange) []changeset.Change {
		s := theirAddress.Spec
		s.Owner = ""
		return []changeset.Change{{Op: changeset.OpUpdate, Kind: Address.Name(), ID: theirAddress.ID, Spec: spec(t, s)}}
	}
	refused("their address freed", appSpec{}, freeTheirs, i18n.ErrForbidden)
	closeTheirs := func(ctx context.Context, rd store.Reader, app changeset.ResourceChange) []changeset.Change {
		return []changeset.Change{{Op: changeset.OpDelete, Kind: Opening.Name(), ID: theirOpening.ID}}
	}
	refused("their opening closed", appSpec{}, closeTheirs, i18n.ErrForbidden)
	widenTheirs := func(ctx context.Context, rd store.Reader, app changeset.ResourceChange) []changeset.Change {
		s := theirOpening.Spec
		s.Openings = append(slices.Clone(s.Openings), capabilities.FirewallOpening{Name: "ssh", Protocol: "tcp", Port: 2222, Description: "SSH"})
		return []changeset.Change{{Op: changeset.OpUpdate, Kind: Opening.Name(), ID: theirOpening.ID, Spec: spec(t, s)}}
	}
	refused("their opening widened", appSpec{}, widenTheirs, i18n.ErrForbidden)
	// Asked for in a request, the server's network is the admins' alone.
	_, err := e.Pipeline.Submit(ctx, changeset.Request{Actor: us, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Opening.Name(), Scope: store.ServerScope(),
		Spec: spec(t, OpeningSpec{Owner: ourApp, OwnerKind: appKind.Name(), Openings: []capabilities.FirewallOpening{{Name: "x", Protocol: "tcp", Port: 9999, Description: "X"}}}),
	}}})
	if !errors.Is(err, i18n.ErrForbidden) {
		t.Errorf("an opening asked for directly = %v", err)
	}
	if a := addressOwnedBy(t, e, theirApp); a == nil || a.ID != theirAddress.ID {
		t.Errorf("their address after all that = %+v", a)
	}

	// The address counts against the account's plan.
	u := &usage{}
	if got, err := u.Usage(ctx, e.Store, ours.ID); err != nil || len(got) != 1 || got[0].Value != 1 {
		t.Errorf("our dedicated addresses = %+v, %v", got, err)
	}

	// Removing our app takes back what was made for it, and theirs keeps
	// what it has.
	apply(us, changeset.Change{Op: changeset.OpDelete, Kind: appKind.Name(), ID: ourApp})
	if addressOwnedBy(t, e, ourApp) != nil || bridgeWith(t, e, ourApp) != nil {
		t.Error("our app's address or bridge stayed after it")
	}
	if o, _ := openingOf(ctx, e.Store, ourApp); o != nil {
		t.Error("our app's opening stayed after it")
	}
	if addressOwnedBy(t, e, theirApp) == nil || bridgeWith(t, e, theirApp) == nil {
		t.Error("their app lost what it has")
	}
}

// What was made for an app goes when the app does, even when the module
// that asked for it didn't take it back.
func TestWhatWasMadeGoesWithItsOwner(t *testing.T) {
	apps := &appsModule{Base: modules.NewBase(appsManifest)}
	e, _ := started(t, modulestest.Options{}, apps)
	e.TurnOn(t, "apps")
	ctx := context.Background()
	e.MustApply(t, changeset.Request{Title: "A free address", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(),
		Spec: spec(t, AddressSpec{Address: "192.0.2.40", Prefix: 24, Interface: "enp9s0", External: true, Role: capabilities.AddressDedicated}),
	}}})
	acct := e.Account(t)
	app := e.MustApply(t, changeset.Request{Title: "An app", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: appKind.Name(), Scope: acct,
		Spec: spec(t, appSpec{Openings: []capabilities.FirewallOpening{{Name: "game", Protocol: "udp", Port: 27015, Description: "Game"}}, Bridge: capabilities.BridgeIsolated, Address: true}),
	}}}).Changes[0].ID
	if addressOwnedBy(t, e, app) == nil || bridgeWith(t, e, app) == nil {
		t.Fatal("the app got nothing")
	}
	apps.mu.Lock()
	apps.keep = true
	apps.mu.Unlock()
	e.MustApply(t, changeset.Request{Title: "Remove the app", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: appKind.Name(), ID: app}}})
	waitFor(t, "what the app had to be released", func() bool {
		o, _ := openingOf(ctx, e.Store, app)
		return o == nil && addressOwnedBy(t, e, app) == nil && bridgeWith(t, e, app) == nil
	})
	e.Settle(t)
	if a := addressOf(t, e, "192.0.2.40"); a.Spec.Owner != "" || a.Spec.Role != capabilities.AddressDedicated {
		t.Errorf("the address after the app went = %+v", a.Spec)
	}
	list, _ := listAll(ctx, e.Store, Bridge)
	if len(list) != 0 {
		t.Errorf("the bridge made for the app stayed: %+v", list)
	}
}

func addressOwnedBy(t *testing.T, e *modulestest.Env, owner store.ID) *store.Object[AddressSpec, AddressStatus] {
	t.Helper()
	list, err := listAll(context.Background(), e.Store, Address)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.Spec.Owner == owner {
			return a
		}
	}
	return nil
}

func bridgeWith(t *testing.T, e *modulestest.Env, user store.ID) *store.Object[BridgeSpec, BridgeStatus] {
	t.Helper()
	list, err := listAll(context.Background(), e.Store, Bridge)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range list {
		if slices.Contains(b.Spec.Users, user) {
			return b
		}
	}
	return nil
}

// fieldCodes lists the field errors of an error and of every error it
// wraps, as a hook's refusal wraps the validation error it found.
func fieldCodes(err error) string {
	var out []string
	for ; err != nil; err = errors.Unwrap(err) {
		if e, ok := err.(*i18n.Error); ok {
			out = append(out, fmt.Sprint(e.Fields))
		}
	}
	return strings.Join(out, " ")
}
