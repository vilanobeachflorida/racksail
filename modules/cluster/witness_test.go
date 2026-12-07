package cluster

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// A pair doesn't fail over on its own while its standby still reaches the
// websites of the primary, which only the panel lost, since both servers
// would then run the accounts: the pair says so, and fails over once the
// standby doesn't reach them either.
func TestAutomaticFailoverAsksTheStandby(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	primary := storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13", PublicAddresses: []string{"203.0.113.13"}}, true)
	long := time.Now().UTC().Add(-time.Hour)
	id := store.NewID(Standby.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: id, Kind: Standby.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, StandbySpec{Name: "web3-standby", Primary: primary, Standby: web2, Paused: true,
				Failover: FailoverSpec{Automatic: true}}),
			Status: modulestest.JSON(t, StandbyStatus{State: StateStandingBy, Copy: "copy", LastCopy: &long, Down: &long}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	pair := func() *store.Object[StandbySpec, StandbyStatus] {
		t.Helper()
		p, err := Standby.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	// web2 reaches web3's public address, though not its cluster address.
	machine.SetReachable("203.0.113.13:443", true, "")
	m.watchStandbys(ctx)
	e.Settle(t)
	p := pair()
	if p.Status.State != StateStandingBy || p.Status.Reached == nil || p.Status.Phase != store.PhaseDegraded ||
		!strings.Contains(p.Status.Message, "the standby reaches its websites") {
		t.Fatalf("a pair whose standby reaches the primary's websites shows %+v", p.Status)
	}
	reached := *p.Status.Reached
	m.watchStandbys(ctx)
	e.Settle(t)
	if p := pair(); p.Status.State != StateStandingBy || p.Status.Reached == nil || !p.Status.Reached.Equal(reached) {
		t.Fatalf("looking again shows %+v, want it standing by, reached since %s", p.Status, reached)
	}

	machine.SetReachable("203.0.113.13:443", false, "")
	machine.SetReachable("10.0.0.13:443", true, "")
	m.watchStandbys(ctx)
	e.Settle(t)
	if p := pair(); p.Status.State != StateFailedOver || p.Status.Reached != nil {
		t.Errorf("a pair whose standby doesn't reach the primary's websites either shows %+v", p.Status)
	}
}

// A pair whose standby can't tell whether the primary's websites answer
// holds its automatic failover too, and says why, rather than taking the
// error for a primary that is gone.
func TestAutomaticFailoverHoldsWhenTheStandbyCantTell(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwo(t)
	// The standby refuses to try a loopback address, as one that can't run
	// the check refuses the call.
	primary := storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13", PublicAddresses: []string{"127.0.0.1"}}, true)
	long := time.Now().UTC().Add(-time.Hour)
	id := store.NewID(Standby.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: id, Kind: Standby.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, StandbySpec{Name: "web3-standby", Primary: primary, Standby: web2, Paused: true,
				Failover: FailoverSpec{Automatic: true}}),
			Status: modulestest.JSON(t, StandbyStatus{State: StateStandingBy, Copy: "copy", LastCopy: &long, Down: &long}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	m.watchStandbys(ctx)
	e.Settle(t)
	p, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status.State != StateStandingBy || p.Status.Unchecked == "" || p.Status.Phase != store.PhaseDegraded ||
		!strings.Contains(p.Status.Message, "couldn't tell whether its websites answer") {
		t.Fatalf("a pair whose standby can't tell shows %+v, want it held and saying why", p.Status)
	}
	if err := m.standbysBehind(ctx, m.services()); err == nil || !strings.Contains(err.Error(), "couldn't tell whether its websites still answer") {
		t.Error("the health report doesn't say the pair holds its failover because the standby couldn't tell")
	}
}

// Reaching another server's websites tries ports 443 and 80 of each
// address and answers with the first that took the connection, in the
// order asked, and only for other servers' addresses.
func TestReachTriesTheWebsitesInOrder(t *testing.T) {
	ctx := t.Context()
	_, m, web2, machine := clusterOfTwo(t)
	c, err := m.agentOf(ctx, web2)
	if err != nil {
		t.Fatal(err)
	}
	first, second := netip.MustParseAddr("203.0.113.21"), netip.MustParseAddr("2001:db8::22")
	reach := func() string {
		t.Helper()
		res, err := Reach.Call(ctx, c, ReachInput{Addresses: []netip.Addr{first, second}}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Reached
	}
	if got := reach(); got != "" {
		t.Errorf("nothing answering reached %q", got)
	}
	machine.SetReachable("[2001:db8::22]:443", true, "")
	machine.SetReachable("203.0.113.21:80", true, "")
	if got := reach(); got != "203.0.113.21:80" {
		t.Errorf("reached %q, want the first address's port 80", got)
	}
	for _, in := range []ReachInput{
		{},
		{Addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
		{Addresses: []netip.Addr{netip.IPv6Unspecified()}},
		{Addresses: make([]netip.Addr, maxReach+1)},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("trying %v was let through", in.Addresses)
		}
	}
}

// standbyPairOf stores a standing-by pair of two servers that fails over
// on its own, its primary down for an hour.
func standbyPairOf(t *testing.T, e *modulestest.Env, primary, standby store.ID) store.ID {
	t.Helper()
	long := time.Now().UTC().Add(-time.Hour)
	id := store.NewID(Standby.Info().Prefix)
	if err := e.Store.Write(t.Context(), store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(t.Context(), &store.Resource{
			Meta: store.Meta{ID: id, Kind: Standby.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, StandbySpec{Name: "pair-" + string(id), Primary: primary, Standby: standby, Paused: true,
				Failover: FailoverSpec{Automatic: true}}),
			Status: modulestest.JSON(t, StandbyStatus{State: StateStandingBy, Copy: "copy", LastCopy: &long, Down: &long}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// Nor does a pair fail over on its own to a standby the panel doesn't
// reach either, as when the panel itself lost the network; and a failover
// that stops before it moves anything leaves the pair standing by, with
// why on it, to fail over again.
func TestFailoverNeedsTheStandby(t *testing.T) {
	ctx := t.Context()
	e, m, _, _ := clusterOfTwo(t)
	web3 := storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13"}, true)
	web4 := storeServer(t, e, ServerSpec{Name: "web4", Address: "10.0.0.14"}, true)
	unjoined := storeServer(t, e, ServerSpec{Name: "web5", Address: "10.0.0.15"}, false)
	offline, early := standbyPairOf(t, e, web3, web4), standbyPairOf(t, e, web4, unjoined)

	m.watchStandbys(ctx)
	e.Settle(t)
	p, err := Standby.Get(ctx, e.Store, offline)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status.State != StateStandingBy || p.Status.Error != "" {
		t.Errorf("a pair whose standby doesn't answer either shows %+v", p.Status)
	}

	if err := m.failover(ctx, early, nil); !ErrServerOffline.Is(err) {
		t.Fatalf("failing over to a server that never joined: %v", err)
	}
	if p, err = Standby.Get(ctx, e.Store, early); err != nil {
		t.Fatal(err)
	}
	if p.Status.State != StateStandingBy || !strings.Contains(p.Status.Error, "web5") || !canFailOver(p.Status) || !canCopy(p.Status) {
		t.Errorf("a failover that stopped before it moved anything left %+v", p.Status)
	}
}

// A failover on its own that fails before it moves anything leaves the
// pair standing by, and isn't tried again every minute, only once as long
// has gone by as the primary had to be down.
func TestFailedAutomaticFailoverWaitsToTryAgain(t *testing.T) {
	ctx := t.Context()
	// web2 runs the next major release, which the panel gives no work, so
	// the failover fails before it moves anything. The watch reaches web2
	// all the same, as an upgrade does, so web2 answers the check; the
	// failover's job doesn't, however soon it starts. Changing the release
	// the panel keeps for web2 around the watch instead would race that job,
	// which may start before the watch returns, and the reconcile that reads
	// web2's release again.
	next := fmt.Sprintf("v%d.0.0", parseVersion(updates.Build().Version).major+1)
	e, m, web2, _ := clusterOfTwoOn(t, next, modulestest.Options{}, nil, nil)
	s, err := Server.Get(ctx, e.Store, web2)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status.Skew != SkewUnsupported {
		t.Fatalf("web2 on %s stands %q to the panel, want %q", next, s.Status.Skew, SkewUnsupported)
	}
	web3 := storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13"}, true)
	id := standbyPairOf(t, e, web3, web2)
	watch := func() { m.watchStandbys(context.WithValue(ctx, upgradeCall{}, true)) }
	tries := func() int {
		t.Helper()
		e.Settle(t)
		list, _, err := e.Queue.List(ctx, jobs.Filter{Type: jobStandbyFailover, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	watch()
	if n := tries(); n != 1 {
		t.Fatalf("the pair tried to fail over %d times, want once", n)
	}
	p, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status.State != StateStandingBy || p.Status.Error == "" {
		t.Errorf("a failover on its own that failed early left %+v", p.Status)
	}
	watch()
	if n := tries(); n != 1 {
		t.Errorf("the pair tried again at once: %d tries", n)
	}
	// Once as long has gone by, it tries again.
	m.failedOverAlone.Store(id, time.Now().UTC().Add(-p.Spec.Failover.after()))
	watch()
	if n := tries(); n != 2 {
		t.Errorf("the pair tried %d times once the time went by, want twice", n)
	}
}
