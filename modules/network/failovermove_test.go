package network

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The cluster moves a failover address through network.addresses: it
// learns the provider account that routes it, routes it through another
// account, and has the server it is placed on take it over, which the
// provider is asked to do.
func TestAddressFailover(t *testing.T) {
	ctx := context.Background()
	name := ProviderHetznerCloud
	fake := &fakeProvider{list: providerListings[name]}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	m := testModule()
	m.endpoints = map[string]string{name: srv.URL}
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestestDNS())), m)
	waitFor(t, "the module to set up", func() bool {
		s, _ := singleton(context.Background(), e.Store, Settings)
		return s != nil
	})
	e.Settle(t)
	move := providerMoves[name]
	first, second := store.NewID(FailoverProvider.Info().Prefix), store.NewID(FailoverProvider.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Connect", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: FailoverProvider.Name(), ID: first, Scope: store.ServerScope(),
			Spec: spec(t, FailoverProviderSpec{Provider: name, Name: "Primary", Server: move[0]}), Secrets: map[string]string{"token": "the-token"}},
		{Op: changeset.OpCreate, Kind: FailoverProvider.Name(), ID: second, Scope: store.ServerScope(),
			Spec: spec(t, FailoverProviderSpec{Provider: name, Name: "Standby", Server: move[0]}), Secrets: map[string]string{"token": "the-token"}},
		{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: spec(t, AddressSpec{
			Address: "203.0.113.40", Prefix: 32, Interface: "enp1s0", External: true, Role: capabilities.AddressDedicated, Failover: &FailoverSpec{Provider: first},
		})},
		{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: spec(t, AddressSpec{
			Address: "203.0.113.41", Prefix: 32, Interface: "enp1s0", External: true, Role: capabilities.AddressDedicated,
		})},
	}})
	got, err := capabilities.Addresses.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	fo, ok := got.(capabilities.AddressFailover)
	if !ok {
		t.Fatal("network.addresses doesn't move failover addresses")
	}
	floating, plain := addressOf(t, e, "203.0.113.40"), addressOf(t, e, "203.0.113.41")

	if p, ok, err := fo.FailoverProvider(ctx, e.Store, floating.ID); err != nil || !ok || p != first {
		t.Errorf("FailoverProvider = %s, %v, %v; want %s", p, ok, err, first)
	}
	if _, ok, err := fo.FailoverProvider(ctx, e.Store, plain.ID); err != nil || ok {
		t.Errorf("an address without a provider has one: %v, %v", ok, err)
	}
	if changes, err := fo.Route(ctx, e.Store, floating.ID, first); err != nil || len(changes) != 0 {
		t.Errorf("routing through the account that routes it already = %v, %v", changes, err)
	}
	if _, err := fo.Route(ctx, e.Store, floating.ID, store.NewID(FailoverProvider.Info().Prefix)); err == nil {
		t.Error("routed through a provider account that isn't there")
	}
	if _, err := fo.TakeOver(ctx, e.Store, plain.ID); !ErrNotFailover.Is(err) {
		t.Errorf("taking over an address without a provider: %v", err)
	}

	changes, err := fo.Route(ctx, e.Store, floating.ID, second)
	if err != nil {
		t.Fatal(err)
	}
	takeOver, err := fo.TakeOver(ctx, e.Store, floating.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Route through the standby's account", Changes: changes})
	e.MustApply(t, changeset.Request{Title: "Take the address over", Changes: takeOver})
	if p, _, _ := fo.FailoverProvider(ctx, e.Store, floating.ID); p != second {
		t.Errorf("the address is routed through %s, want %s", p, second)
	}
	if req, _ := fake.last(); req != move[1] {
		t.Errorf("the provider was asked %s, want %s", req, move[1])
	}
	if here := addressOf(t, e, "203.0.113.40").Status.RoutedHere; here == nil || !*here {
		t.Error("the address isn't marked as routed here")
	}
}
