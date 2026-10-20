package network

import (
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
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
