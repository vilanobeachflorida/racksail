package dns

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// testResellerSpec is what the module reads of the hosting module's
// resellers: their own names for the server's name servers.
type testResellerSpec struct {
	Name        string   `json:"name"`
	Nameservers []string `json:"nameservers,omitempty"`
}

type testResellerStatus struct {
	store.Status
}

// testReseller stands in for the hosting module's kind of resellers, which
// belong to themselves.
var testReseller = store.Define[testResellerSpec, testResellerStatus](store.KindInfo{
	Name: resellerKind, Prefix: "rsl", Scope: store.ScopeReseller, Title: "Reseller", Plural: "resellers",
	Description: "A reseller the tests make.",
})

// newResellerEnv is newEnv with resellers for accounts to belong to.
func newResellerEnv(t *testing.T) (*modulestest.Env, *Module) {
	t.Helper()
	m := New()
	e := modulestest.New(t, modulestest.Options{Kinds: []store.Kind{testReseller}}, network(), m)
	e.TurnOn(t, "dns")
	runQueue(t, e)
	return e, m
}

// newReseller makes a reseller with its own names for the name servers.
func newReseller(t *testing.T, e *modulestest.Env, names ...string) store.ID {
	t.Helper()
	id := store.NewID("rsl")
	e.MustApply(t, changeset.Request{Title: "Create the reseller", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: resellerKind, ID: id, Scope: store.ResellerScope(id),
		Spec: modulestest.JSON(t, testResellerSpec{Name: "Brightweb", Nameservers: names}),
	}}})
	return id
}

// renameNameservers changes a reseller's own names for the name servers,
// as the reseller's settings do.
func renameNameservers(t *testing.T, e *modulestest.Env, reseller store.ID, names ...string) {
	t.Helper()
	e.MustApply(t, changeset.Request{Title: "Change the reseller's name servers", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: resellerKind, ID: reseller,
		Spec: modulestest.JSON(t, testResellerSpec{Name: "Brightweb", Nameservers: names}),
	}}})
}

// customerOf makes an account of a reseller's.
func customerOf(t *testing.T, e *modulestest.Env, reseller store.ID) store.Scope {
	t.Helper()
	ctx := context.Background()
	id := store.NewID(account.Kind.Info().Prefix)
	spec := modulestest.JSON(t, account.AccountSpec{Slug: "c" + strings.ToLower(string(id[len(id)-8:])), Name: "Customer", Reseller: reseller})
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: account.Kind.Name(), Scope: store.AccountScope(id)}, Spec: spec})
	}); err != nil {
		t.Fatal(err)
	}
	return store.AccountScope(id)
}

// A reseller sets its own names for the server's name servers in its
// settings, and its customers' zones name them, in their NS and SOA
// records and on their name servers tab, from then on.
func TestResellersNameTheirCustomersZones(t *testing.T) {
	e, _ := newResellerEnv(t)
	brightweb := newReseller(t, e, "ns1.brightweb.example", "ns2.brightweb.example")
	plain := newReseller(t, e)
	customer := zoneChange(t, customerOf(t, e, brightweb), ZoneSpec{Name: "customer1.example"})
	other := zoneChange(t, customerOf(t, e, plain), ZoneSpec{Name: "other.example"})
	own := zoneChange(t, e.Account(t), ZoneSpec{Name: "own.example"})
	e.MustApply(t, changeset.Request{Title: "Create the zones", Changes: []changeset.Change{customer, other, own}})

	names := func(id store.ID) []string { return getZone(t, e, id).Status.Nameservers }
	brand := []string{"ns1.brightweb.example", "ns2.brightweb.example"}
	if got := names(customer.ID); !slices.Equal(got, brand) {
		t.Errorf("the reseller's customer's zone names %v", got)
	}
	file := readFile(t, e, zoneFilePath("customer1.example"))
	for _, want := range []string{
		"@\t3600\tIN\tSOA\tns1.brightweb.example. hostmaster.brightweb.example. ",
		"@\t3600\tIN\tNS\tns1.brightweb.example.", "@\t3600\tIN\tNS\tns2.brightweb.example.",
	} {
		if !strings.Contains(file, want) {
			t.Errorf("the customer's zone file lacks %q:\n%s", want, file)
		}
	}
	if strings.Contains(file, "server.example") || strings.Contains(file, "racksail") {
		t.Errorf("the customer's zone names the server:\n%s", file)
	}
	// A reseller without names of its own, and the server's own customers,
	// name the server's name servers.
	for _, id := range []store.ID{other.ID, own.ID} {
		if got := names(id); slices.Equal(got, brand) || len(got) == 0 {
			t.Errorf("%s names %v", id, got)
		}
	}
	server := names(own.ID)

	// New names reach the customers' zones once the reseller's change is
	// applied, and nobody else's.
	renameNameservers(t, e, brightweb, "ns1.brightweb.example", "ns3.brightweb.example")
	renamed := []string{"ns1.brightweb.example", "ns3.brightweb.example"}
	waitFor(t, func() bool {
		z := getZone(t, e, customer.ID)
		return slices.Equal(z.Status.Nameservers, renamed) && z.Status.Phase == store.PhaseReady
	})
	if file := readFile(t, e, zoneFilePath("customer1.example")); !strings.Contains(file, "IN\tNS\tns3.brightweb.example.") || strings.Contains(file, "ns2.brightweb") {
		t.Errorf("the customer's zone wasn't published with the new names:\n%s", file)
	}
	if got := names(own.ID); !slices.Equal(got, server) {
		t.Errorf("the server's customer's zone names %v after the reseller's change", got)
	}

	// Without names of its own, the reseller's customers name the server's.
	renameNameservers(t, e, brightweb)
	waitFor(t, func() bool {
		z := getZone(t, e, customer.ID)
		return slices.Equal(z.Status.Nameservers, server) && z.Status.Phase == store.PhaseReady
	})
}

// Zones are published again for a change that reaches every zone, here a
// cluster secondary placed on another server, all of a server's together
// with the reconcile of one of them, rather than each with its own, which
// would write Knot DNS's configuration once for every zone.
func TestZonesElsewhereArePublishedTogether(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	const count = 12
	var changes []changeset.Change
	for i := range count {
		changes = append(changes, zoneChange(t, scope, ZoneSpec{Name: fmt.Sprintf("z%d.example", i)}))
	}
	e.MustApply(t, changeset.Request{Title: "Create the zones", Changes: changes})
	// The runner counts a reconcile once it has stored the status of what it
	// reconciled, so the count is read when the queue is done.
	idle := func() bool { st := e.Runner.Stats(); return st.Running == 0 && st.Queued == 0 }
	waitFor(t, idle)

	// The secondary as its reconcile on its own server leaves it, which has
	// the zones here published again.
	other := store.NewID("server")
	sec := &store.Resource{
		Meta: store.Meta{ID: store.NewID("secondary"), Kind: Secondary.Name(), Scope: store.ServerScope(), Server: other},
		Spec: modulestest.JSON(t, SecondarySpec{Title: "web2", Type: SecondaryCluster, Addresses: []string{"198.51.100.53"}, Nameservers: []string{"ns.web2.example"}}),
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, sec) }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, idle)
	before := e.Runner.Stats().Reconciles
	if err := m.republishElsewhere(ctx, e.Store, other, true, "Its secondaries changed."); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		for _, c := range changes {
			z := getZone(t, e, c.ID)
			if z.Status.Phase != store.PhaseReady || !slices.Contains(z.Status.Nameservers, "ns.web2.example") {
				return false
			}
		}
		return true
	})
	waitFor(t, idle)
	if got := e.Runner.Stats().Reconciles - before; got != 1 {
		t.Errorf("publishing %d zones again took %d reconciles", count, got)
	}
	for _, c := range changes {
		name := getZone(t, e, c.ID).Spec.Name
		if file := readFile(t, e, zoneFilePath(name)); !strings.Contains(file, "IN\tNS\tns.web2.example.") {
			t.Errorf("%s wasn't published with the secondary:\n%s", name, file)
		}
	}
	if conf := readFile(t, e, KnotConfigFile); !strings.Contains(conf, "catalog-role: generate") {
		t.Errorf("knot.conf doesn't generate the catalog the secondary reads:\n%s", conf)
	}
}

// A zone marked to be published again while its own reconcile runs, for a
// change that reconcile didn't see, is published again for it: here a
// reseller's new names for the name servers, which came once the zone's
// file was published with the old ones. The first zone carries the zones
// marked with it, so the second is published again only for its mark.
func TestZoneMarkedWhileItIsReconciledIsPublished(t *testing.T) {
	e, _ := newResellerEnv(t)
	brightweb := newReseller(t, e, "ns1.brightweb.example", "ns2.brightweb.example")
	scope := customerOf(t, e, brightweb)
	first, second := zoneChange(t, scope, ZoneSpec{Name: "one.example"}), zoneChange(t, scope, ZoneSpec{Name: "two.example"})
	e.MustApply(t, changeset.Request{Title: "Create the zones", Changes: []changeset.Change{first, second}})
	idle := func() bool { st := e.Runner.Stats(); return st.Running == 0 && st.Queued == 0 }
	waitFor(t, idle)

	// The second zone's reconcile reads its keys once its file is
	// published, and holds there until the reseller's change marked it.
	published, marked := make(chan struct{}), make(chan struct{})
	var once sync.Once
	done := make(chan error, 1)
	go func() {
		done <- e.Runner.Reconcile(context.Background(), second.ID, func(_ store.ID, _ int, s agent.Step) {
			if s.Op == ZoneKeys.Name() {
				once.Do(func() {
					close(published)
					<-marked
				})
			}
		})
	}()
	<-published
	renameNameservers(t, e, brightweb, "ns1.brightweb.example", "ns3.brightweb.example")
	waitFor(t, func() bool { return waiting(getZone(t, e, second.ID)) })
	close(marked)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	renamed := []string{"ns1.brightweb.example", "ns3.brightweb.example"}
	waitFor(t, func() bool {
		z := getZone(t, e, first.ID)
		return idle() && z.Status.Phase == store.PhaseReady && slices.Equal(z.Status.Nameservers, renamed)
	})
	if z := getZone(t, e, second.ID); z.Status.Phase != store.PhaseReady || !slices.Equal(z.Status.Nameservers, renamed) {
		t.Errorf("the zone marked while it was reconciled is %s, naming %v", z.Status.Phase, z.Status.Nameservers)
	}
	if file := readFile(t, e, zoneFilePath("two.example")); !strings.Contains(file, "IN\tNS\tns3.brightweb.example.") {
		t.Errorf("the zone marked while it was reconciled wasn't published with the new names:\n%s", file)
	}
}

// A zone's reconcile stores the status it worked out, unless the zone was
// marked to be published again while it ran: the mark stays, with what the
// reconcile found, and the zone is reconciled again, once.
func TestZoneStatusKeepsAMarkThatCameWhileItWasReconciled(t *testing.T) {
	ctx := context.Background()
	var merger reconcile.StatusMerger
	for _, rec := range New().Reconcilers() {
		if rec.Kind() != Zone.Name() {
			continue
		}
		mg, ok := rec.(reconcile.StatusMerger)
		if !ok {
			t.Fatal("the zones' reconciler doesn't merge their status")
		}
		merger = mg
	}
	if merger == nil {
		t.Fatal("no reconciler for zones")
	}
	obj := Zone.New(store.AccountScope(store.NewID("acct")), ZoneSpec{Name: "example.com"})
	obj.Generation = 2
	// What the reconcile returned: the zone published.
	applied := obj.Status
	applied.Phase, applied.ObservedGeneration = store.PhaseReady, 2
	applied.Records, applied.Nameservers = 3, []string{"ns1.example.net", "ns2.example.net"}
	merge := func() (ZoneStatus, bool) {
		t.Helper()
		stored, err := Zone.Encode(obj)
		if err != nil {
			t.Fatal(err)
		}
		raw, again, err := merger.MergeStatus(ctx, stored, modulestest.JSON(t, applied))
		if err != nil {
			t.Fatal(err)
		}
		var got ZoneStatus
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got, again
	}

	// The zone waited and its reconcile took that on.
	obj.Status.Phase, obj.Status.ObservedGeneration, obj.Status.Message = store.PhaseApplying, 2, "The name servers of its reseller changed."
	if got, again := merge(); again || got.Phase != store.PhaseReady || got.Message != "" || got.Records != 3 {
		t.Errorf("with nothing marked since: %+v, again %v", got, again)
	}

	// The zone was marked while it was reconciled.
	obj.Status.Phase = store.PhasePending
	got, again := merge()
	if !again || got.Phase != store.PhasePending || got.Message != obj.Status.Message {
		t.Errorf("the mark was lost: %+v, again %v", got, again)
	}
	if got.Records != 3 || !slices.Equal(got.Nameservers, applied.Nameservers) || got.ObservedGeneration != 2 {
		t.Errorf("what the reconcile found was lost: %+v", got)
	}

	// A reconcile that carried nothing out, as while the module is off,
	// returns the status it read, which waited already: the zone isn't
	// reconciled again for it, or it would be over and over.
	applied.Phase, applied.Message = store.PhasePending, "Its secondaries changed."
	if got, again := merge(); again || got.Phase != store.PhasePending || got.Message != obj.Status.Message {
		t.Errorf("with nothing carried out: %+v, again %v", got, again)
	}
}

// Zones that wait to be published again don't wait on one that can't be
// reconciled, as one whose transfer key is gone: the next look has another
// of them publish the rest, as it does for zones left waiting by a
// restart, and the broken one says why.
func TestWaitingZonesDontWaitOnABrokenOne(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	broken := zoneChange(t, scope, ZoneSpec{Name: "a.example", Transfers: ZoneTransfers{Addresses: []string{"192.0.2.53"}, TSIGName: "a-key"}})
	broken.Secrets = map[string]string{"tsigKey": "YWxpY2UtYWxpY2UtYWxpY2UtYWxpY2U="}
	changes := []changeset.Change{broken, zoneChange(t, scope, ZoneSpec{Name: "b.example"}), zoneChange(t, scope, ZoneSpec{Name: "c.example"})}
	e.MustApply(t, changeset.Request{Title: "Create the zones", Changes: changes})
	waitFor(t, func() bool { return e.Runner.Stats().Running == 0 && e.Runner.Stats().Queued == 0 })
	var zones []*store.Object[ZoneSpec, ZoneStatus]
	for _, c := range changes {
		zones = append(zones, getZone(t, e, c.ID))
	}
	if err := e.Services.Secrets.Delete(ctx, secrets.Ref(zones[0].Spec.TSIGKey)); err != nil {
		t.Fatal(err)
	}

	// The broken zone is the one queued to publish the others.
	m.republishZones(ctx, zones, "The name servers it names changed.")
	waitFor(t, func() bool { return getZone(t, e, zones[0].ID).Status.Phase == store.PhaseFailed })
	for _, z := range zones[1:] {
		if !waiting(getZone(t, e, z.ID)) {
			t.Fatalf("%s didn't wait for the broken zone", z.Spec.Name)
		}
	}
	m.carryOn(ctx, e.Store)
	waitFor(t, func() bool {
		for _, z := range zones[1:] {
			if z := getZone(t, e, z.ID); z.Status.Phase != store.PhaseReady || waiting(z) {
				return false
			}
		}
		return true
	})
	if st := getZone(t, e, zones[0].ID).Status; st.Phase != store.PhaseFailed || st.Message == "" {
		t.Errorf("the broken zone is %s: %q", st.Phase, st.Message)
	}
}
