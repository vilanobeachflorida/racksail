package web

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A site's records follow the addresses it is reached at: an address
// dedicated to its account points its names there, and once freed they go
// back to the shared address. Another account's site keeps its records.
func TestSitesFollowTheirAddresses(t *testing.T) {
	ctx := context.Background()
	dedicated := netip.MustParseAddr("203.0.113.20")
	e := newTestEnvWith(t, testEnvOptions{Zones: []string{"example.com"}, Addresses: []capabilities.NetworkAddress{
		{ID: "addr_free", IP: dedicated, Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
	}})
	ours := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic}, nil)
	theirScope, _ := e.account(t)
	e.scope = theirScope
	theirs := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.com"}}, Stack: StackStatic}, nil)
	pointsAt := func(site store.ID, name string) string {
		for _, r := range e.dns.Owned(site) {
			if r.Name == name && r.Type == capabilities.DNSA {
				return r.Value
			}
		}
		return ""
	}
	if got := pointsAt(ours.ID, "shop.example.com"); got != serverIP.String() {
		t.Fatalf("the shop points at %q", got)
	}
	assigned := func(a capabilities.AddressAssignment) {
		t.Helper()
		if err := e.Events.Publish(ctx, events.Event{Type: capabilities.AddressAssigned, Message: a.Address + " changed hands.", Data: modulestest.JSON(t, a)}); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	owner := capabilities.Owner{ID: ours.Scope.ID, Kind: "core.account", Scope: ours.Scope}
	if _, err := e.addrs.Assign(ctx, e.Store, capabilities.AddressRequest{Owner: owner, Address: dedicated}); err != nil {
		t.Fatal(err)
	}
	assigned(capabilities.AddressAssignment{Address: dedicated.String(), Role: string(capabilities.AddressDedicated), Owner: ours.Scope.ID})
	wait("the shop to point at its account's address", func() bool { return pointsAt(ours.ID, "shop.example.com") == dedicated.String() })
	if got := pointsAt(theirs.ID, "blog.example.com"); got != serverIP.String() {
		t.Errorf("the other account's blog points at %q", got)
	}

	if _, err := e.addrs.Release(ctx, e.Store, ours.Scope.ID); err != nil {
		t.Fatal(err)
	}
	assigned(capabilities.AddressAssignment{Address: dedicated.String(), Role: string(capabilities.AddressDedicated), Previous: ours.Scope.ID})
	wait("the shop to point at the shared address again", func() bool { return pointsAt(ours.ID, "shop.example.com") == serverIP.String() })
}

// A site is reconciled again once the address it is reached at changes
// even when its records can't be moved, as while the zones refuse changes:
// what it serves comes from the addresses it is reached at, not from its
// records.
func TestSitesFollowTheirAddressesWhenTheirRecordsCantMove(t *testing.T) {
	ctx := context.Background()
	dedicated := netip.MustParseAddr("203.0.113.20")
	e := newTestEnvWith(t, testEnvOptions{Zones: []string{"example.com"}, Addresses: []capabilities.NetworkAddress{
		{ID: "addr_free", IP: dedicated, Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
	}})
	site := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic}, nil)
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(run, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	wait := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	idle := func() bool {
		st := e.Runner.Stats()
		return st.Resyncs > 0 && st.Queued == 0 && st.Running == 0
	}
	wait("the first pass of the queue", func() bool {
		if !idle() {
			return false
		}
		time.Sleep(50 * time.Millisecond)
		return idle()
	})
	before := e.Runner.Stats().Reconciles

	// Set while nothing runs, and read by what the assignment sets off.
	e.dns.Err = errors.New("the zones refuse changes")
	owner := capabilities.Owner{ID: site.Scope.ID, Kind: "core.account", Scope: site.Scope}
	if _, err := e.addrs.Assign(ctx, e.Store, capabilities.AddressRequest{Owner: owner, Address: dedicated}); err != nil {
		t.Fatal(err)
	}
	if err := e.Events.Publish(ctx, events.Event{Type: capabilities.AddressAssigned, Message: dedicated.String() + " changed hands.",
		Data: modulestest.JSON(t, capabilities.AddressAssignment{Address: dedicated.String(), Role: string(capabilities.AddressDedicated), Owner: site.Scope.ID})}); err != nil {
		t.Fatal(err)
	}
	wait("the shop to be reconciled again", func() bool { return e.Runner.Stats().Reconciles > before })
	for _, r := range e.dns.Owned(site.ID) {
		if r.Type == capabilities.DNSA && r.Value == dedicated.String() {
			t.Errorf("the shop's records moved although the zones refused it: %+v", r)
		}
	}
}
