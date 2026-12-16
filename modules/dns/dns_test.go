package dns

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// serverAddresses are the simulated server's addresses, as the network
// module would keep them.
func serverAddresses() *capabilitiestest.Addresses {
	return capabilitiestest.NewAddresses(
		capabilities.NetworkAddress{ID: store.NewID("ip"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared},
		capabilities.NetworkAddress{ID: store.NewID("ip"), IP: netip.MustParseAddr("2001:db8::10"), Prefix: 64, Interface: "eth0", Role: capabilities.AddressShared},
	)
}

// network stands in for the network module, which DNS requires.
func network() modules.Module {
	return modulestest.StandIn("network",
		capabilities.Addresses.Provide(serverAddresses()),
		capabilities.Firewall.Provide(capabilitiestest.NewFirewall()),
	)
}

// newEnv is a panel with the DNS module on, answering lookups from a.
func newEnv(t *testing.T, r Resolver) (*modulestest.Env, *Module) {
	t.Helper()
	m := New()
	if r != nil {
		m.UseResolver(r)
	}
	e := modulestest.New(t, modulestest.Options{}, network(), m)
	e.TurnOn(t, "dns")
	runQueue(t, e)
	return e, m
}

// runQueue works the reconcile queue in the background, as the panel
// does, for what the module asks to be reconciled again. It returns once
// the queue's first pass is done, so that pass can't reconcile, and
// change, what the test makes next.
func runQueue(t *testing.T, e *modulestest.Env) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(ctx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if st := e.Runner.Stats(); st.Resyncs > 0 && st.Queued == 0 && st.Running == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the reconcile queue didn't finish its first pass")
		}
	}
}

func zoneChange(t testing.TB, scope store.Scope, spec ZoneSpec) changeset.Change {
	return changeset.Change{Op: changeset.OpCreate, Kind: Zone.Name(), ID: store.NewID("zone"), Scope: scope, Spec: modulestest.JSON(t, spec)}
}

func recordChange(t testing.TB, scope store.Scope, spec RecordSpec) changeset.Change {
	return changeset.Change{Op: changeset.OpCreate, Kind: Record.Name(), Scope: scope, Spec: modulestest.JSON(t, spec)}
}

func readFile(t *testing.T, e *modulestest.Env, path string) string {
	t.Helper()
	data, err := e.Machine.Backend().Files.ReadFile(context.Background(), path, 0)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

func getZone(t *testing.T, e *modulestest.Env, id store.ID) *store.Object[ZoneSpec, ZoneStatus] {
	t.Helper()
	z, err := Zone.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func TestLifecycle(t *testing.T) {
	modulestest.Lifecycle(t, New(), modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			return []changeset.Change{zoneChange(t, e.Account(t), ZoneSpec{Name: "example.com"})}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			e.RequireUnit(t, knotUnit, "active")
			e.RequireUnit(t, unboundUnit, "active")
			if conf := readFile(t, e, KnotConfigFile); !strings.Contains(conf, "domain: example.com") {
				t.Errorf("knot.conf doesn't serve example.com:\n%s", conf)
			}
			if rc := readFile(t, e, ResolvConf); !strings.Contains(rc, "nameserver 127.0.0.1") {
				t.Errorf("the server doesn't ask the local resolver:\n%s", rc)
			}
		},
		Packages: []string{"knot", "unbound", "dns-root-data"},
	}, network())
}

func TestZoneIsPublishedSignedAndRemoved(t *testing.T) {
	e, _ := newEnv(t, nil)
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})

	z := getZone(t, e, zc.ID)
	if z.Status.Phase != store.PhaseReady {
		t.Fatalf("the zone is %s: %s", z.Status.Phase, z.Status.Message)
	}
	file := readFile(t, e, zoneFilePath("example.com"))
	for _, want := range []string{"@\t3600\tIN\tA\t203.0.113.10", "@\t3600\tIN\tAAAA\t2001:db8::10", "www\t3600\tIN\tCNAME\texample.com."} {
		if !strings.Contains(file, want) {
			t.Errorf("the zone file lacks %q:\n%s", want, file)
		}
	}
	if s := z.Status.DNSSEC; s == nil || !s.Signed || len(s.DS) != 1 || len(s.Keys) != 2 {
		t.Fatalf("the zone isn't signed with a DS record: %+v", s)
	}
	if z.Status.Records != 3 || len(z.Status.Nameservers) != 2 {
		t.Errorf("status: %d records, name servers %v", z.Status.Records, z.Status.Nameservers)
	}

	rc := recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "mail", Type: TypeA, Value: "203.0.113.25"})
	e.MustApply(t, changeset.Request{Title: "Add mail", Changes: []changeset.Change{rc}})
	if file := readFile(t, e, zoneFilePath("example.com")); !strings.Contains(file, "mail\t3600\tIN\tA\t203.0.113.25") {
		t.Errorf("the new record isn't published:\n%s", file)
	}

	// A CNAME beside the address is refused before anything changes.
	_, err := e.Submit(t, changeset.Request{Title: "Clash", Changes: []changeset.Change{
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "mail", Type: TypeCNAME, Value: "example.com"}),
	}})
	if err == nil || !strings.Contains(err.Error(), "invalid") && !strings.Contains(err.Error(), "valid") {
		t.Errorf("a CNAME beside an address was let through: %v", err)
	}

	cs := e.MustApply(t, changeset.Request{Title: "Delete example.com", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Zone.Name(), ID: zc.ID}}})
	if len(cs.Changes) != 5 {
		t.Errorf("deleting the zone deleted %d resources, not the zone and its four records", len(cs.Changes))
	}
	if _, err := e.Machine.Backend().Files.Stat(context.Background(), zoneFilePath("example.com")); err == nil {
		t.Error("the zone's file is still there")
	}
	e.RequireUnit(t, knotUnit, "inactive")

	// Undo brings the zone and its records back.
	undo, err := e.Pipeline.Undo(context.Background(), changeset.UndoRequest{Actor: e.Admin, ChangeSet: cs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(context.Background(), undo.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if file := readFile(t, e, zoneFilePath("example.com")); !strings.Contains(file, "mail\t3600\tIN\tA\t203.0.113.25") {
		t.Errorf("undo didn't bring the records back:\n%s", file)
	}
	e.RequireUnit(t, knotUnit, "active")
}

// Only an undo brings records back before their zone: nobody can put
// records under a zone that never was, or under another account's
// deleted zone, which would keep its owner's undo from being taken.
func TestRecordsWaitOnlyForTheirOwnersZones(t *testing.T) {
	e, _ := newEnv(t, nil)
	alice, bob := e.Account(t), e.Account(t)
	zc := zoneChange(t, alice, ZoneSpec{Name: "alice.example"})
	e.MustApply(t, changeset.Request{Title: "Create alice.example", Changes: []changeset.Change{zc}})
	cs := e.MustApply(t, changeset.Request{Title: "Delete alice.example", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Zone.Name(), ID: zc.ID}}})
	e.Settle(t)

	for what, rc := range map[string]changeset.Change{
		"a record under another account's deleted zone": recordChange(t, bob, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeA, Value: "192.0.2.1"}),
		"a record under a zone that never was":          recordChange(t, bob, RecordSpec{Zone: store.NewID("zone"), Name: "www", Type: TypeA, Value: "192.0.2.1"}),
	} {
		_, err := e.Submit(t, changeset.Request{Title: "Wait", Changes: []changeset.Change{rc}})
		refused(t, err, what, "doesn't exist")
	}
	undo, err := e.Pipeline.Undo(context.Background(), changeset.UndoRequest{Actor: e.Admin, ChangeSet: cs.ID})
	if err != nil {
		t.Fatalf("undoing the deletion: %v", err)
	}
	if _, err := e.Queue.Wait(context.Background(), undo.Job); err != nil {
		t.Fatal(err)
	}
}

// sysRoot owns what the tests write as the system would have it.
var sysRoot = system.Owner{}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

// knotcCommand is knotc as the tests ask the simulated server.
func knotcCommand(args ...string) system.Command {
	return system.Command{Path: knotcPath, Args: args}
}

// waitFor waits a few seconds for what the reconcile queue does in the
// background.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("it didn't happen in time")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRecordsRoundTripThroughJSON(t *testing.T) {
	raw, err := json.Marshal(RecordSpec{Zone: "zone_x", Name: "@", Type: TypeMX, Value: "10 mail.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var back RecordSpec
	if err := json.Unmarshal(raw, &back); err != nil || back.Type != TypeMX {
		t.Fatalf("%s: %v", raw, err)
	}
}

// A change set replacing a record checks each change against the zone as
// the changes before it leave it, which is why the editor sends deletes
// first: the CNAME has to be gone before the address takes its name.
func TestReplacingARecordInOneChange(t *testing.T) {
	e, _ := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	recs, err := zoneRecords(ctx, e.Store, zc.ID)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(recs, func(r *store.Object[RecordSpec, RecordStatus]) bool { return r.Spec.Type == TypeCNAME })
	if i < 0 {
		t.Fatal("the zone has no CNAME")
	}
	remove := changeset.Change{Op: changeset.OpDelete, Kind: Record.Name(), ID: recs[i].ID}
	add := recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeA, Value: "203.0.113.80"})
	if _, err := e.Submit(t, changeset.Request{Title: "Add first", DryRun: true, Changes: []changeset.Change{add, remove}}); err == nil {
		t.Error("an address beside the CNAME it replaces was let through")
	}
	cs := e.MustApply(t, changeset.Request{Title: "Replace www", Changes: []changeset.Change{remove, add}})
	if file := readFile(t, e, zoneFilePath("example.com")); !strings.Contains(file, "www\t3600\tIN\tA\t203.0.113.80") || strings.Contains(file, "CNAME") {
		t.Errorf("www wasn't replaced:\n%s", file)
	}
	// Undoing it goes last change first, so the address is gone before the
	// CNAME comes back.
	undo, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: cs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(ctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if file := readFile(t, e, zoneFilePath("example.com")); !strings.Contains(file, "www\t3600\tIN\tCNAME\texample.com.") || strings.Contains(file, "203.0.113.80") {
		t.Errorf("the undo didn't bring the CNAME back:\n%s", file)
	}
}

// The files the operations render are in the agent's drift ledger: a zone's
// file edited by hand is drift on the zone, which a reconcile puts back, and
// a removed zone's file is forgotten.
func TestHandEditsAreDrift(t *testing.T) {
	e, _ := newEnv(t, nil)
	ctx := context.Background()
	zc := zoneChange(t, e.Account(t), ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	drift := func() []agent.Drift {
		t.Helper()
		report, err := agent.CheckDrift.Call(ctx, e.Agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return report.Drift
	}
	if d := drift(); len(d) != 0 {
		t.Fatalf("drift before anything changed: %+v", d)
	}
	file := zoneFilePath("example.com")
	written := readFile(t, e, file)
	if err := e.Machine.Backend().Files.WriteFile(ctx, file, []byte(written+"evil\t60\tIN\tA\t192.0.2.66\n"), 0o640, knotOwner); err != nil {
		t.Fatal(err)
	}
	if d := drift(); len(d) != 1 || d[0].Owner != zc.ID || d[0].Target != file {
		t.Fatalf("a hand edit of the zone's file: %+v", d)
	}
	if err := e.Runner.Reconcile(ctx, zc.ID, nil); err != nil {
		t.Fatal(err)
	}
	if readFile(t, e, file) != written {
		t.Error("the reconcile didn't put the zone's file back")
	}
	if d := drift(); len(d) != 0 {
		t.Errorf("drift once put back: %+v", d)
	}
	e.MustApply(t, changeset.Request{Title: "Delete example.com", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Zone.Name(), ID: zc.ID}}})
	if d := drift(); len(d) != 0 {
		t.Errorf("drift after the zone went: %+v", d)
	}
}

// A classless reverse zone's name is one label below the reverse zone of
// the /24 its block is in, and its block stays what it was.
func TestClasslessZonesAreChecked(t *testing.T) {
	e, _ := newEnv(t, nil)
	scope := store.ServerScope()
	for name, spec := range map[string]ZoneSpec{
		"a /25 without its block": {Name: "0-25.113.0.203.in-addr.arpa"},
		"a block of another /24":  {Name: "8-29.113.0.203.in-addr.arpa", Block: "198.51.100.8/29"},
		"a block that isn't one":  {Name: "8-29.113.0.203.in-addr.arpa", Block: "203.0.113.9/29"},
		"a whole /24 as a block":  {Name: "x.113.0.203.in-addr.arpa", Block: "203.0.113.0/24"},
	} {
		if _, err := e.Submit(t, changeset.Request{Title: name, DryRun: true, Changes: []changeset.Change{zoneChange(t, scope, spec)}}); err == nil {
			t.Errorf("%s was let through", name)
		}
	}
	zc := zoneChange(t, scope, ZoneSpec{Name: "8-15.113.0.203.in-addr.arpa", Block: "203.0.113.8/29"})
	e.MustApply(t, changeset.Request{Title: "Create the classless zone", Changes: []changeset.Change{zc}})
	z := getZone(t, e, zc.ID)
	z.Spec.Block = "203.0.113.16/29"
	if _, err := e.Submit(t, changeset.Request{Title: "Move it", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Zone.Name(), ID: zc.ID, Spec: modulestest.JSON(t, z.Spec)}}}); err == nil {
		t.Error("the zone's block was changed")
	}
	if recs, err := zoneRecords(context.Background(), e.Store, zc.ID); err != nil || len(recs) != 0 {
		t.Errorf("a reverse zone got default records: %d %v", len(recs), err)
	}
}
