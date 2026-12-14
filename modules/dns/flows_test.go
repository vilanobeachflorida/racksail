package dns

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A consumer of dns.records, as the web module keeps a site's addresses.

type siteSpec struct {
	Domains []string `json:"domains" doc:"The site's domains"`
}

type siteStatus struct{ store.Status }

var siteKind = store.Define[siteSpec, siteStatus](store.KindInfo{
	Name: "shop.site", Prefix: "shopsite", Scope: store.ScopeAccount, Title: "Shop", Plural: "sites",
	Description: "A site of the tests' consumer module.",
})

type siteModule struct{ modules.Base }

func (siteModule) Kinds() []store.Kind { return []store.Kind{siteKind} }

func (siteModule) Hooks(svc *modules.Services) []hooks.Registration {
	ensure := func(ctx context.Context, c *hooks.Context) error {
		dns, err := capabilities.DNS.Get(svc.Capabilities)
		if err != nil {
			return nil
		}
		rd, _ := store.ReaderFrom(ctx)
		for _, i := range c.Changes {
			site := c.ChangeSet.Changes[i]
			owner := capabilities.Owner{ID: site.ID, Kind: site.Kind, Scope: site.Scope}
			var changes []changeset.Change
			if site.Op == changeset.OpDelete {
				if changes, err = dns.Release(ctx, rd, site.ID); err != nil {
					return err
				}
			} else {
				var spec siteSpec
				if err := json.Unmarshal(site.After, &spec); err != nil {
					return err
				}
				var want []capabilities.DNSRecord
				for _, d := range spec.Domains {
					want = append(want, capabilities.DNSRecord{Name: d, Type: capabilities.DNSA, Value: "203.0.113.80"})
				}
				plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{Owner: owner, Records: want})
				if err != nil {
					return err
				}
				changes = plan.Changes
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
		return nil
	}
	var out []hooks.Registration
	for _, op := range []string{"create", "update", "delete"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(siteKind.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: "module:shop",
			Failure: hooks.Block, OnModify: ensure,
		})
	}
	return out
}

var siteManifest = []byte(`id: shop
name: Shop
description: A consumer of DNS records in the DNS module's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {uses: [dns]}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 1, diskMB: 1}
upstream: []
`)

func TestRecordsCapability(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, network(), m, &siteModule{Base: modules.NewBase(siteManifest)})
	e.TurnOn(t, "dns")
	e.TurnOn(t, "shop")
	ctx := context.Background()
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})

	dns, err := capabilities.DNS.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	if z, ok, err := dns.Zone(ctx, e.Store, "deep.shop.example.com"); err != nil || !ok || z.Name != "example.com" || len(z.Nameservers) != 2 {
		t.Fatalf("the zone of deep.shop.example.com: %+v %v %v", z, ok, err)
	}
	site := store.NewID("shopsite")
	plan, err := dns.Ensure(ctx, e.Store, capabilities.DNSRecordsRequest{
		Owner: capabilities.Owner{ID: site, Kind: siteKind.Name(), Scope: scope},
		Records: []capabilities.DNSRecord{
			{Name: "shop.example.com", Type: capabilities.DNSA, Value: "203.0.113.80"},
			{Name: "www.example.com", Type: capabilities.DNSA, Value: "203.0.113.80"},
			{Name: "shop.example.org", Type: capabilities.DNSA, Value: "203.0.113.80"},
			{Name: "example.com", Type: capabilities.DNSA, Value: "203.0.113.10"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Manual) != 1 || plan.Manual[0].Name != "shop.example.org" {
		t.Errorf("records to make elsewhere: %+v", plan.Manual)
	}
	if len(plan.Conflicts) != 1 || plan.Conflicts[0].Record.Name != "www.example.com" || len(plan.Conflicts[0].With) != 1 {
		t.Errorf("conflicts: %+v", plan.Conflicts)
	}
	// The apex address a person added is there already, so only shop is
	// made.
	if len(plan.Changes) != 1 || plan.Changes[0].Op != changeset.OpCreate || plan.Changes[0].Labels[capabilities.OwnerLabel] != string(site) {
		t.Fatalf("changes: %+v", plan.Changes)
	}

	// Through the pipeline, as a site's own change.
	sc := changeset.Change{Op: changeset.OpCreate, Kind: siteKind.Name(), ID: store.NewID("shopsite"), Scope: scope, Spec: modulestest.JSON(t, siteSpec{Domains: []string{"shop.example.com", "blog.example.com"}})}
	e.MustApply(t, changeset.Request{Title: "Create the shop", Changes: []changeset.Change{sc}})
	file := readFile(t, e, zoneFilePath("example.com"))
	for _, want := range []string{"shop\t3600\tIN\tA\t203.0.113.80", "blog\t3600\tIN\tA\t203.0.113.80"} {
		if !strings.Contains(file, want) {
			t.Errorf("the site's record %q isn't published:\n%s", want, file)
		}
	}
	recs, err := dns.Records(ctx, e.Store, "shop.example.com")
	if err != nil || len(recs) != 1 || recs[0].Owner != sc.ID {
		t.Fatalf("the records at shop.example.com: %+v %v", recs, err)
	}

	sc.Op, sc.Spec = changeset.OpUpdate, modulestest.JSON(t, siteSpec{Domains: []string{"shop.example.com"}})
	e.MustApply(t, changeset.Request{Title: "Shorten the shop", Changes: []changeset.Change{sc}})
	if strings.Contains(readFile(t, e, zoneFilePath("example.com")), "blog\t") {
		t.Error("the record the site no longer asks for stays")
	}
	e.MustApply(t, changeset.Request{Title: "Delete the shop", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: sc.ID}}})
	file = readFile(t, e, zoneFilePath("example.com"))
	if strings.Contains(file, "shop\t") || !strings.Contains(file, "www\t3600\tIN\tCNAME") {
		t.Errorf("releasing the site took the wrong records:\n%s", file)
	}

	// With the DNS module off, the consumer goes ahead without records.
	e.TurnOff(t, "dns")
	if dns, err := capabilities.DNS.Get(e.Capabilities); err == nil || dns != nil {
		t.Error("dns.records is available with the module off")
	}
}

// A request for new zones asks only for the records of the zones that
// hold none of the owner's, as one made after the owner asked for them
// does, and leaves those it has in the others as they are, a shorter TTL a
// move gave them included.
func TestRecordsForNewZonesLeaveTheOwnersOthersAlone(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{}, network(), New(), &siteModule{Base: modules.NewBase(siteManifest)})
	e.TurnOn(t, "dns")
	e.TurnOn(t, "shop")
	ctx := context.Background()
	scope := e.Account(t)
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zoneChange(t, scope, ZoneSpec{Name: "example.com"})}})
	site := changeset.Change{Op: changeset.OpCreate, Kind: siteKind.Name(), ID: store.NewID("shopsite"), Scope: scope,
		Spec: modulestest.JSON(t, siteSpec{Domains: []string{"shop.example.com", "shop.example.net"}})}
	e.MustApply(t, changeset.Request{Title: "Create the shop", Changes: []changeset.Change{site}})
	owned, err := capabilities.OwnedBy(ctx, e.Store, Record.Name(), site.ID)
	if err != nil || len(owned) != 1 {
		t.Fatalf("the shop's records: %d, %v", len(owned), err)
	}
	short, err := Record.Decode(owned[0])
	if err != nil {
		t.Fatal(err)
	}
	short.Spec.TTL = 60
	e.MustApply(t, changeset.Request{Title: "Shorten the shop's TTL", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Record.Name(), ID: short.ID, Scope: scope, Spec: modulestest.JSON(t, short.Spec), Labels: short.Labels,
	}}})
	// Nothing tells the shop of the zone example.net.
	e.MustApply(t, changeset.Request{Title: "Create example.net", Changes: []changeset.Change{zoneChange(t, scope, ZoneSpec{Name: "example.net"})}})

	dns, err := capabilities.DNS.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	req := capabilities.DNSRecordsRequest{
		Owner: capabilities.Owner{ID: site.ID, Kind: siteKind.Name(), Scope: scope},
		Records: []capabilities.DNSRecord{
			{Name: "shop.example.com", Type: capabilities.DNSA, Value: "203.0.113.80"},
			{Name: "shop.example.net", Type: capabilities.DNSA, Value: "203.0.113.80"},
		},
	}
	if all, err := dns.Ensure(ctx, e.Store, req); err != nil || len(all.Changes) != 2 {
		t.Fatalf("asked for all of its records, the shop gets %+v, %v", all.Changes, err)
	}
	req.NewZones = true
	plan, err := dns.Ensure(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Op != changeset.OpCreate || plan.Changes[0].Labels[capabilities.OwnerLabel] != string(site.ID) {
		t.Fatalf("asked for the new zones' records, the shop gets %+v", plan.Changes)
	}
	var spec RecordSpec
	if err := json.Unmarshal(plan.Changes[0].Spec, &spec); err != nil || spec.Name != "shop" || spec.Value != "203.0.113.80" {
		t.Fatalf("the record made: %+v, %v", spec, err)
	}
	if z, err := Zone.Get(ctx, e.Store, spec.Zone); err != nil || z.Spec.Name != "example.net" {
		t.Fatalf("the record goes in %+v, %v", z, err)
	}
	e.MustApply(t, changeset.Request{Title: "Add the shop's records", Changes: plan.Changes})
	if again, err := dns.Ensure(ctx, e.Store, req); err != nil || len(again.Changes) != 0 {
		t.Errorf("asked again, the shop gets %+v, %v", again.Changes, err)
	}
	kept, err := Record.Get(ctx, e.Store, short.ID)
	if err != nil || kept.Spec.TTL != 60 {
		t.Errorf("the shorter TTL became %+v, %v", kept.Spec, err)
	}
}

// A request for new zones' records leaves out the zones made before the
// owner last asked, which had its records then or something standing in
// for them: a name a person pointed elsewhere since doesn't get the
// owner's address back beside theirs.
func TestRecordsForNewZonesLeaveOlderZonesAlone(t *testing.T) {
	e, _ := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	before := time.Now()
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{
		zc, recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeA, Value: "198.51.100.7"}),
	}})
	asked := time.Now()
	dns, err := capabilities.DNS.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	req := capabilities.DNSRecordsRequest{
		Owner:    capabilities.Owner{ID: store.NewID("shopsite"), Kind: siteKind.Name(), Scope: scope},
		Records:  []capabilities.DNSRecord{{Name: "example.com", Type: capabilities.DNSA, Value: "203.0.113.10"}},
		NewZones: true, Since: asked,
	}
	if plan, err := dns.Ensure(ctx, e.Store, req); err != nil || len(plan.Changes) != 0 {
		t.Errorf("a zone made before the owner asked gets %+v, %v", plan.Changes, err)
	}
	req.Since = before
	if plan, err := dns.Ensure(ctx, e.Store, req); err != nil || len(plan.Changes) != 1 {
		t.Errorf("a zone made since the owner asked gets %+v, %v", plan.Changes, err)
	}
}

// A zone answers for a name as its name server does: with the records at
// it; for a name it has nothing at or below, with the wildcard of the
// closest name above it that it has, named as the name, or with nothing
// when that one has no wildcard; and not at all for a name in a part it
// delegates to other name servers.
func TestRecordsAnswerAsTheNameServer(t *testing.T) {
	e, _ := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	add := func(name string, typ RecordType, value string) changeset.Change {
		return recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: name, Type: typ, Value: value})
	}
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{
		zc,
		add("@", TypeA, "203.0.113.10"),
		add("*", TypeA, "203.0.113.80"),
		add("www", TypeCNAME, "example.com"),
		add("mail", TypeMX, "10 mx.example.com"),
		add("_acme.shop", TypeTXT, "token"),
		add("*.apps", TypeCNAME, "lb.example.net"),
		add("dev", TypeNS, "ns1.devhost.example.net"),
	}})
	dns, err := capabilities.DNS.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	addresses := []capabilities.DNSRecordType{capabilities.DNSA, capabilities.DNSAAAA, capabilities.DNSCNAME}
	answer := func(name string) string {
		t.Helper()
		list, ok, err := dns.Answer(ctx, e.Store, name, addresses...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !ok {
			return "elsewhere"
		}
		var out []string
		for _, r := range list {
			if r.Name != name {
				t.Errorf("%s answered for %s: %+v", name, r.Name, r)
			}
			out = append(out, string(r.Type)+" "+r.Value)
		}
		return strings.Join(out, ", ")
	}
	for name, want := range map[string]string{
		"example.com":     "A 203.0.113.10",
		"www.example.com": "CNAME example.com",
		// Covered by the wildcard.
		"blog.example.com":      "A 203.0.113.80",
		"deep.blog.example.com": "A 203.0.113.80",
		"x.apps.example.com":    "CNAME lb.example.net",
		// Names the zone has, which the wildcard doesn't answer for: one
		// with other records, and one with records only below it.
		"mail.example.com": "",
		"shop.example.com": "",
		// The closest name above it the zone has is shop, which has no
		// wildcard.
		"x.shop.example.com": "",
		// Delegated to other name servers, and a name no zone here serves.
		"dev.example.com":     "elsewhere",
		"app.dev.example.com": "elsewhere",
		"example.net":         "elsewhere",
	} {
		if got := answer(name); got != want {
			t.Errorf("%s answers %q, want %q", name, got, want)
		}
	}
	// Records lists only what is at the name.
	if recs, err := dns.Records(ctx, e.Store, "blog.example.com"); err != nil || len(recs) != 0 {
		t.Errorf("the records at blog.example.com: %+v %v", recs, err)
	}
}

func TestZoneKeysRollOver(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	first := getZone(t, e, zc.ID).Status.DNSSEC
	if first == nil || len(first.DS) != 1 || first.Waiting {
		t.Fatalf("a new zone's keys: %+v", first)
	}

	act := func(name string) *changeset.ChangeSet {
		return e.MustApply(t, changeset.Request{Title: name, Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Zone.Name(), ID: zc.ID, Action: name}}})
	}
	act("roll_ksk")
	rolling := getZone(t, e, zc.ID).Status.DNSSEC
	if !rolling.Waiting || len(rolling.WaitingDS) != 1 || !slices.Equal(rolling.DS, first.DS) {
		t.Fatalf("during a rollover: %+v", rolling)
	}
	items, err := m.inboxItems(ctx, inbox.Query{All: true})
	if err != nil || len(items) != 1 || items[0].Code != "ds_waiting" || items[0].Params["zone"] != "example.com" {
		t.Fatalf("the inbox: %+v %v", items, err)
	}
	act("confirm_ds")
	done := getZone(t, e, zc.ID).Status.DNSSEC
	if done.Waiting || !slices.Equal(done.DS, rolling.WaitingDS) {
		t.Fatalf("after the DS was confirmed: %+v", done)
	}
	if items, _ := m.inboxItems(ctx, inbox.Query{All: true}); len(items) != 0 {
		t.Errorf("the inbox still asks for the DS record: %+v", items)
	}
	// The events of the rollover are in the timeline, but none is an alert
	// of its own that would outlive the rollover in the inbox.
	if list, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{EventDSRequested.Name}}); err != nil || len(list) != 1 {
		t.Errorf("the timeline's ds_requested events: %+v %v", list, err)
	}
	alerts, err := inbox.Alerts{Events: e.Events}.Items(ctx, inbox.Query{All: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range alerts {
		if a.Subject == zc.ID {
			t.Errorf("the rollover left an alert in the inbox: %+v", a)
		}
	}
	act("roll_zsk")
	act("sign")
	act("notify")

	// Unsigned zones refuse key actions.
	z := getZone(t, e, zc.ID)
	z.Spec.DNSSEC.Disabled = true
	e.MustApply(t, changeset.Request{Title: "Unsign", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Zone.Name(), ID: zc.ID, Spec: modulestest.JSON(t, z.Spec)}}})
	if conf := readFile(t, e, KnotConfigFile); strings.Contains(conf, "dnssec-signing: on") {
		t.Error("the zone is still signed")
	}
	if _, err := e.Submit(t, changeset.Request{Title: "Roll", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Zone.Name(), ID: zc.ID, Action: "roll_ksk"}}}); !ErrUnsigned.Is(err) {
		t.Errorf("rolling the keys of an unsigned zone: %v", err)
	}
}

func TestAliasRecordsAreFlattened(t *testing.T) {
	net := newFakeNet()
	net.setAddrs("lb.example.org", "198.51.100.7", "2001:db8:5::7", "10.0.0.7", "127.0.0.1", "100.64.0.7", "fe80::7")
	e, _ := newEnv(t, net)
	ctx := context.Background()
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com", Empty: true})
	rc := recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeALIAS, Value: "lb.example.org"})
	rc.ID = store.NewID("rec")
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc, rc}})
	e.Settle(t)
	waitFor(t, func() bool {
		return strings.Contains(readFile(t, e, zoneFilePath("example.com")), "@\t3600\tIN\tA\t198.51.100.7")
	})
	file := readFile(t, e, zoneFilePath("example.com"))
	if !strings.Contains(file, "@\t3600\tIN\tAAAA\t2001:db8:5::7") {
		t.Fatalf("the ALIAS isn't flattened:\n%s", file)
	}
	for _, internal := range []string{"10.0.0.7", "127.0.0.1", "100.64.0.7", "fe80::7"} {
		if strings.Contains(file, internal) {
			t.Errorf("the ALIAS serves %s, which only the server's network reaches:\n%s", internal, file)
		}
	}

	net.setAddrs("lb.example.org", "198.51.100.8")
	if err := e.Runner.Reconcile(ctx, rc.ID, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		return strings.Contains(readFile(t, e, zoneFilePath("example.com")), "@\t3600\tIN\tA\t198.51.100.8")
	})
	if z := getZone(t, e, zc.ID); z.Status.Conditions != nil {
		if c, ok := z.Status.Condition("Drifted"); ok && c.Status == store.ConditionTrue {
			t.Error("publishing the ALIAS's new addresses counted as drift")
		}
	}
}

func TestSecondariesAndTransfers(t *testing.T) {
	e, _ := newEnv(t, nil)
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{
		Name:      "example.com",
		Transfers: ZoneTransfers{Addresses: []string{"192.0.2.53", "192.0.2.0/28"}, Nameservers: []string{"ns.backup.example.net"}, TSIGName: "example-transfer"},
	})
	zc.Secrets = map[string]string{"tsigKey": "em9uZS1rZXktem9uZS1rZXktem9uZS1rZXk="}
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	sec := changeset.Change{Op: changeset.OpCreate, Kind: Secondary.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, SecondarySpec{
		Title: "Hurricane Electric", Type: SecondaryExternal, Addresses: []string{"216.218.133.2"},
		Nameservers: []string{"ns2.he.net", "ns3.he.net"}, TSIGName: "racksail-he",
	}), Secrets: map[string]string{"tsigKey": "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LTE="}}
	e.MustApply(t, changeset.Request{Title: "Add Hurricane Electric", Changes: []changeset.Change{sec}})

	conf := readFile(t, e, KnotConfigFile)
	for _, want := range []string{
		// Knot DNS signs with a key's ID, so it's the name the other side knows.
		"- id: example-transfer\n    algorithm: hmac-sha256\n    secret: em9uZS1rZXktem9uZS1rZXktem9uZS1rZXk=",
		"- id: racksail-he\n    algorithm: hmac-sha256\n    secret: c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LTE=",
		"address: [ 192.0.2.53, 192.0.2.0/28 ]", "address: [ 216.218.133.2@53 ]", "action: [ transfer ]",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("knot.conf lacks %q:\n%s", want, conf)
		}
	}
	file := readFile(t, e, zoneFilePath("example.com"))
	for _, want := range []string{"NS\tns.backup.example.net.", "NS\tns2.he.net.", "NS\tns3.he.net."} {
		if !strings.Contains(file, want) {
			t.Errorf("the zone's NS records lack %q:\n%s", want, file)
		}
	}
	// A cluster secondary belongs on a server of the cluster.
	_, err := e.Submit(t, changeset.Request{Title: "Cluster", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Secondary.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, SecondarySpec{Title: "web2", Type: SecondaryCluster, Addresses: []string{"198.51.100.53"}}),
	}}})
	if err == nil || !strings.Contains(err.Error(), "valid") {
		t.Errorf("a cluster secondary on this server was let through: %v", err)
	}
}

func TestResolverSettings(t *testing.T) {
	m := New()
	machine := sim.New(sim.Options{Hostname: "server.example.net"})
	if err := machine.Backend().Files.WriteFile(context.Background(), ResolvConf, []byte("nameserver 192.0.2.53\n"), 0o644, sysRoot); err != nil {
		t.Fatal(err)
	}
	e := modulestest.New(t, modulestest.Options{Machine: machine}, network(), m)
	e.TurnOn(t, "dns")
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	rc := readFile(t, e, ResolvConf)
	if !strings.HasPrefix(rc, resolvConfMark) || !strings.Contains(rc, "nameserver 127.0.0.1\nnameserver 192.0.2.53\n") {
		t.Fatalf("resolv.conf:\n%s", rc)
	}
	file := readFile(t, e, zoneFilePath("example.com"))
	if !strings.Contains(file, "NS\tns1.example.net.racksail.test.\n") {
		t.Errorf("the zone doesn't name the server's name servers:\n%s", file)
	}

	set := changeset.Change{Op: changeset.OpCreate, Kind: Settings.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, SettingsSpec{
		TTL: 600, Contact: "dns@example.net", Resolver: ResolverSettings{Disabled: true},
	})}
	e.MustApply(t, changeset.Request{Title: "Turn the resolver off", Changes: []changeset.Change{set}})
	e.RequireUnit(t, unboundUnit, "inactive")
	if rc := readFile(t, e, ResolvConf); rc != "nameserver 192.0.2.53\n" {
		t.Errorf("the server's resolver settings weren't put back:\n%s", rc)
	}
	if conf := readFile(t, e, KnotConfigFile); strings.Contains(conf, KnotLocal) {
		t.Error("Knot DNS still answers the local resolver")
	}
	file = readFile(t, e, zoneFilePath("example.com"))
	if !strings.Contains(file, "$TTL 600") || !strings.Contains(file, "dns.example.net.") {
		t.Errorf("the zone doesn't take the settings' TTL and contact:\n%s", file)
	}
	// The record editor shows the TTL records without one have.
	e.Settle(t)
	zones, err := allZones(context.Background(), e.Store)
	if err != nil {
		t.Fatal(err)
	}
	for _, z := range zones {
		if z.Status.TTL != 600 {
			t.Errorf("%s says its records have a TTL of %d", z.Spec.Name, z.Status.TTL)
		}
	}
}

func TestNameserverSets(t *testing.T) {
	e, _ := newResellerEnv(t)
	ctx := context.Background()
	reseller := store.NewID("rsl")
	acct := store.NewID("acct")
	write := func(r *store.Resource) {
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, r) }); err != nil {
			t.Fatal(err)
		}
	}
	write(&store.Resource{Meta: store.Meta{ID: reseller, Kind: resellerKind, Scope: store.ResellerScope(reseller)}, Spec: modulestest.JSON(t, testResellerSpec{
		Name: "Brand", Nameservers: []string{"ns1.brand.example", "NS2.Brand.Example."},
	})})
	write(&store.Resource{Meta: store.Meta{ID: acct, Kind: "core.account", Scope: store.AccountScope(acct)}, Spec: modulestest.JSON(t, map[string]any{"slug": "acme", "name": "Acme", "reseller": reseller})})
	write(&store.Resource{Meta: store.Meta{ID: store.NewID("nsset"), Kind: Nameservers.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, NameserversSpec{
		Hosts: []NameserverHost{{Name: "ns1.host.example"}, {Name: "ns2.host.example", Addresses: []string{"198.51.100.2"}}}, Contact: "dns@host.example",
	})})
	env := environment{addresses: []capabilities.NetworkAddress{
		{IP: mustAddr("203.0.113.10"), Role: capabilities.AddressNameserver},
		{IP: mustAddr("203.0.113.20"), Role: capabilities.AddressDedicated, Owner: reseller},
		{IP: mustAddr("203.0.113.30"), Role: capabilities.AddressShared},
	}}

	server, err := nameserversFor(ctx, e.Store, store.ServerScope(), nil, "example.com", env)
	if err != nil {
		t.Fatal(err)
	}
	if got := server.hosts; len(got) != 2 || got[0].Addresses[0] != "203.0.113.10" || got[1].Addresses[0] != "198.51.100.2" || server.contact != "dns@host.example" {
		t.Errorf("the server's name servers: %+v", server)
	}
	// A reseller's customers name the reseller's own names, at the name
	// servers' addresses, with hostmaster at their domain as the contact.
	vanity, err := nameserversFor(ctx, e.Store, store.AccountScope(acct), nil, "example.com", env)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(vanity.names(), " ") != "ns1.brand.example ns2.brand.example" || vanity.contact != "hostmaster@brand.example" ||
		!slices.Equal(vanity.hosts[1].Addresses, []string{"203.0.113.10"}) {
		t.Errorf("a reseller's customer's name servers: %+v", vanity)
	}
	// Without addresses for name servers, they are those the reseller is
	// reached at, as the hosting module gives the names in their records.
	dedicated := environment{addresses: env.addresses[1:]}
	vanity, err = nameserversFor(ctx, e.Store, store.AccountScope(acct), nil, "example.com", dedicated)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(vanity.hosts[0].Addresses, []string{"203.0.113.20"}) {
		t.Errorf("the reseller's name servers without addresses for name servers: %+v", vanity.hosts)
	}
	own, err := nameserversFor(ctx, e.Store, store.AccountScope(acct), []string{"ns2.host.example", "ns1.brand.example", "ns9.elsewhere.example"}, "example.com", env)
	if err != nil {
		t.Fatal(err)
	}
	if own.hosts[0].Addresses[0] != "198.51.100.2" || own.hosts[1].Addresses[0] != "203.0.113.10" || len(own.hosts[2].Addresses) != 0 {
		t.Errorf("a zone's own name servers: %+v", own.hosts)
	}
}

// What a zone tells people to give its registrar, and what the delegation
// check and dns.records go by, follows the name servers and secondaries
// as soon as the change to them is applied, not at the next resync.
func TestZonesReportNewNameServersAtOnce(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	other := zoneChange(t, scope, ZoneSpec{Name: "example.org"})
	e.MustApply(t, changeset.Request{Title: "Create the zones", Changes: []changeset.Change{zc, other}})

	type want struct {
		names []string
		glue  []GlueHost
	}
	check := func(step string, w want) {
		t.Helper()
		z := getZone(t, e, zc.ID)
		if z.Status.Phase != store.PhaseReady || !slices.Equal(z.Status.Nameservers, w.names) || !sameGlue(z.Status.Glue, w.glue) {
			t.Errorf("%s: the zone is %s with name servers %v and host records %+v, want %v and %+v",
				step, z.Status.Phase, z.Status.Nameservers, z.Status.Glue, w.names, w.glue)
		}
		dns, err := capabilities.DNS.Get(e.Capabilities)
		if err != nil {
			t.Fatal(err)
		}
		if info, ok, err := dns.Zone(ctx, e.Store, "www.example.com"); err != nil || !ok || !slices.Equal(info.Nameservers, w.names) {
			t.Errorf("%s: dns.records names %v %v %v", step, info.Nameservers, ok, err)
		}
		if o := getZone(t, e, other.ID); !slices.Equal(o.Status.Nameservers, w.names) {
			t.Errorf("%s: example.org names %v", step, o.Status.Nameservers)
		}
	}

	set := changeset.Change{Op: changeset.OpCreate, Kind: Nameservers.Name(), ID: store.NewID("nsset"), Scope: store.ServerScope(), Spec: modulestest.JSON(t, NameserversSpec{
		Hosts: []NameserverHost{{Name: "ns1.example.com"}, {Name: "ns2.example.com", Addresses: []string{"198.51.100.53"}}},
	})}
	e.MustApply(t, changeset.Request{Title: "Name the server's name servers", Changes: []changeset.Change{set}})
	inside := []GlueHost{{Name: "ns1.example.com", Addresses: []string{"203.0.113.10", "2001:db8::10"}}, {Name: "ns2.example.com", Addresses: []string{"198.51.100.53"}}}
	check("new name servers", want{names: []string{"ns1.example.com", "ns2.example.com"}, glue: inside})
	if file := readFile(t, e, zoneFilePath("example.com")); !strings.Contains(file, "ns2\t3600\tIN\tA\t198.51.100.53") {
		t.Errorf("the name server's address isn't in its zone:\n%s", file)
	}
	// Name servers outside a zone need no host records of it.
	if o := getZone(t, e, other.ID); len(o.Status.Glue) != 0 {
		t.Errorf("example.org has host records %+v", o.Status.Glue)
	}

	sec := changeset.Change{Op: changeset.OpCreate, Kind: Secondary.Name(), ID: store.NewID("secondary"), Scope: store.ServerScope(), Spec: modulestest.JSON(t, SecondarySpec{
		Title: "Hurricane Electric", Type: SecondaryExternal, Addresses: []string{"216.218.133.2"}, Nameservers: []string{"ns2.he.net", "ns3.he.net"},
	})}
	e.MustApply(t, changeset.Request{Title: "Add Hurricane Electric", Changes: []changeset.Change{sec}})
	check("an outside secondary", want{names: []string{"ns1.example.com", "ns2.example.com", "ns2.he.net", "ns3.he.net"}, glue: inside})

	set.Op, set.Spec = changeset.OpUpdate, modulestest.JSON(t, NameserversSpec{
		Hosts: []NameserverHost{{Name: "ns1.example.com"}, {Name: "ns3.example.com", Addresses: []string{"198.51.100.54"}}},
	})
	e.MustApply(t, changeset.Request{Title: "Rename ns2", Changes: []changeset.Change{set}})
	moved := []GlueHost{inside[0], {Name: "ns3.example.com", Addresses: []string{"198.51.100.54"}}}
	check("a renamed name server", want{names: []string{"ns1.example.com", "ns3.example.com", "ns2.he.net", "ns3.he.net"}, glue: moved})

	z := getZone(t, e, zc.ID)
	findings, err := m.lintZone(ctx, e.Store, z, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Severity == SeverityError {
			t.Errorf("the linter finds %+v", f)
		}
	}

	e.MustApply(t, changeset.Request{Title: "Remove Hurricane Electric", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Secondary.Name(), ID: sec.ID}}})
	check("the secondary removed", want{names: []string{"ns1.example.com", "ns3.example.com"}, glue: moved})
	e.MustApply(t, changeset.Request{Title: "Forget the name servers", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Nameservers.Name(), ID: set.ID}}})
	if z := getZone(t, e, zc.ID); slices.Contains(z.Status.Nameservers, "ns1.example.com") || len(z.Status.Glue) != 0 {
		t.Errorf("without the server's name servers the zone still names %v with %+v", z.Status.Nameservers, z.Status.Glue)
	}
}

// A cluster secondary copies every zone from this server through the
// catalog zone; the server it is placed on answers on its own addresses
// and runs no resolver of this server's.
func TestClusterSecondaryConfigs(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	other := store.NewID("server")
	sec := &store.Resource{
		Meta: store.Meta{ID: store.NewID("secondary"), Kind: Secondary.Name(), Scope: store.ServerScope(), Server: other},
		Spec: modulestest.JSON(t, SecondarySpec{Title: "web2", Type: SecondaryCluster, Addresses: []string{"198.51.100.53", "2001:db8:2::53"}}),
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, sec) }); err != nil {
		t.Fatal(err)
	}
	env, err := m.environment(ctx, e.Store, system.MachineFacts{Hostname: "server", FQDN: "server.example.net"})
	if err != nil {
		t.Fatal(err)
	}

	primary, _, err := m.knotConfig(ctx, e.Store, e.Services.Secrets, "", "", env)
	if err != nil {
		t.Fatal(err)
	}
	if err := primary.Validate(); err != nil {
		t.Fatal(err)
	}
	conf := string(primary.Render())
	for _, want := range []string{
		"listen: [ 2001:db8::10@53, 203.0.113.10@53, 127.0.0.1@5300 ]", "catalog-role: member", "catalog-role: generate",
		"address: [ 198.51.100.53, 2001:db8:2::53 ]", "parent: [ racksail-parent ]",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("this server's knot.conf lacks %q:\n%s", want, conf)
		}
	}

	secondary, _, err := m.knotConfig(ctx, e.Store, e.Services.Secrets, other, "", env)
	if err != nil {
		t.Fatal(err)
	}
	if err := secondary.Validate(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(secondary.Listen, []string{"198.51.100.53@53", "2001:db8:2::53@53"}) {
		t.Errorf("the secondary's server answers on %v", secondary.Listen)
	}
	conf = string(secondary.Render())
	for _, want := range []string{"catalog-role: interpret", "address: [ 203.0.113.10@53, 2001:db8::10@53 ]", "action: [ notify ]"} {
		if !strings.Contains(conf, want) {
			t.Errorf("the secondary's knot.conf lacks %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "domain: example.com") || strings.Contains(conf, KnotLocal) {
		t.Errorf("the secondary's server serves the zone as a primary or answers a resolver:\n%s", conf)
	}

	// A cluster secondary copies every zone, so it can't name some.
	_, err = e.Submit(t, changeset.Request{Title: "Narrow", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Secondary.Name(), Scope: store.ServerScope(), Server: other,
		Spec: modulestest.JSON(t, SecondarySpec{Title: "web3", Type: SecondaryCluster, Addresses: []string{"198.51.100.54"}, Zones: []store.ID{zc.ID}}),
	}}})
	if err == nil {
		t.Error("a cluster secondary of some zones was let through")
	}
}

// Every zone shares one knot.conf, so one account's settings mustn't keep
// another's zones from being served.
func TestOneZonesTransfersDontBreakTheOthers(t *testing.T) {
	e, _ := newEnv(t, nil)
	ctx := context.Background()
	alice, bob := e.Account(t), e.Account(t)
	az := zoneChange(t, alice, ZoneSpec{Name: "alice.example"})
	e.MustApply(t, changeset.Request{Title: "Create alice.example", Changes: []changeset.Change{az}})

	// A key Knot DNS can't take is refused at the change.
	bad := ZoneSpec{Name: "alice.example", Transfers: ZoneTransfers{Addresses: []string{"192.0.2.53"}, TSIGName: "alice-he-key"}}
	_, err := e.Submit(t, changeset.Request{Title: "Sign transfers", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Zone.Name(), ID: az.ID, Spec: modulestest.JSON(t, bad), Secrets: map[string]string{"tsigKey": "short"},
	}}})
	refused(t, err, "a key of five bytes", "16 bytes")

	// Long names, alike in their first 58 characters, each with a
	// transfer address, make valid IDs that don't collide.
	long := strings.Repeat("x", 52)
	for _, name := range []string{"shop-" + long + "1.alice.example", "shop-" + long + "2.alice.example"} {
		zc := zoneChange(t, alice, ZoneSpec{Name: name, Transfers: ZoneTransfers{Addresses: []string{"192.0.2.53"}}})
		e.MustApply(t, changeset.Request{Title: "Create " + name, Changes: []changeset.Change{zc}})
	}

	// Signed with the name the secondary service knows; another account
	// can't take the name with a key of its own.
	good := bad
	e.MustApply(t, changeset.Request{Title: "Sign transfers", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Zone.Name(), ID: az.ID, Spec: modulestest.JSON(t, good), Secrets: map[string]string{"tsigKey": "YWxpY2UtYWxpY2UtYWxpY2UtYWxpY2U="},
	}}})
	taken := zoneChange(t, bob, ZoneSpec{Name: "bob.example", Transfers: ZoneTransfers{Addresses: []string{"192.0.2.54"}, TSIGName: "alice-he-key"}})
	taken.Secrets = map[string]string{"tsigKey": "Ym9iLWJvYi1ib2ItYm9iLWJvYi1ib2I="}
	_, err = e.Submit(t, changeset.Request{Title: "Create bob.example", Changes: []changeset.Change{taken}})
	refused(t, err, "another account's key of the same name", "has a key of this name")

	// A zone whose key is gone, as when its secret was lost, fails alone.
	z := getZone(t, e, az.ID)
	z.Spec.TSIGKey = string(secrets.NewRef(az.ID, "tsig-key.lost"))
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, az.ID)
		if err != nil {
			return err
		}
		r.Spec = modulestest.JSON(t, z.Spec)
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	bz := zoneChange(t, bob, ZoneSpec{Name: "bob-two.example"})
	e.MustApply(t, changeset.Request{Title: "Create bob-two.example", Changes: []changeset.Change{bz}})
	conf := readFile(t, e, KnotConfigFile)
	for _, want := range []string{"domain: bob-two.example", "domain: alice.example", "domain: shop-" + long + "2.alice.example"} {
		if !strings.Contains(conf, want) {
			t.Errorf("knot.conf lacks %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "alice-he-key") {
		t.Errorf("the transfers of a zone whose key is gone are configured:\n%s", conf)
	}
	if err := e.Runner.Reconcile(ctx, az.ID, nil); err == nil {
		t.Error("the zone whose key is gone reconciled without a word")
	}
}

func TestKnotIDs(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range []string{
		"example.com", "Example_Com", "*.wild.example", strings.Repeat("a", 250), strings.Repeat("a", 249) + "b", "sec_01j9zzzzzzzzzzzzzzzzzzzz", "",
	} {
		for _, prefix := range []string{"zone", "secondary", "from-primary"} {
			id := knotID(prefix, name)
			if !knotIDPattern.MatchString(id+"-16") || seen[id] {
				t.Errorf("knotID(%q, %q) = %q", prefix, name, id)
			}
			seen[id] = true
		}
	}
	if !validKeyName("he_key.example") || validKeyName("key.") || validKeyName("a..b") || validKeyName("Key") {
		t.Error("key names")
	}
}

// Zones may share a key name with one key; changing the key of one of
// them is refused rather than leaving the other's transfers unconfigured.
func TestZonesShareAKeyNameWithOneKey(t *testing.T) {
	e, _ := newEnv(t, nil)
	scope := e.Account(t)
	key := map[string]string{"tsigKey": "c2hhcmVkLXNoYXJlZC1zaGFyZWQtc2hhcmVk"}
	transfers := ZoneTransfers{Addresses: []string{"216.218.133.2"}, TSIGName: "shared-key"}
	a := zoneChange(t, scope, ZoneSpec{Name: "a.example", Transfers: transfers})
	a.Secrets = key
	b := zoneChange(t, scope, ZoneSpec{Name: "b.example", Transfers: transfers})
	b.Secrets = key
	e.MustApply(t, changeset.Request{Title: "Create a.example", Changes: []changeset.Change{a}})
	e.MustApply(t, changeset.Request{Title: "Create b.example", Changes: []changeset.Change{b}})
	if conf := readFile(t, e, KnotConfigFile); strings.Count(conf, "- id: shared-key") != 1 || strings.Count(conf, "key: shared-key") != 4 {
		t.Errorf("the shared key isn't declared once and used by both zones:\n%s", conf)
	}
	_, err := e.Submit(t, changeset.Request{Title: "Change a's key", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Zone.Name(), ID: a.ID, Spec: modulestest.JSON(t, ZoneSpec{Name: "a.example", Transfers: transfers}),
		Secrets: map[string]string{"tsigKey": "b3RoZXItb3RoZXItb3RoZXItb3RoZXItb3RoZXI="},
	}}})
	refused(t, err, "another key under a name another zone uses", "has a key of this name")
}

// The catalog zone's name is Racksail's own: a zone of an account under it
// would have every knot.conf with a cluster secondary list it twice, and
// Knot DNS would serve none of the server's zones.
func TestTheCatalogsNameIsNoAccountsZone(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	alice, bob := e.Account(t), e.Account(t)
	az := zoneChange(t, alice, ZoneSpec{Name: "alice.example"})
	e.MustApply(t, changeset.Request{Title: "Create alice.example", Actor: owner(alice), Changes: []changeset.Change{az}})
	sec := &store.Resource{
		Meta: store.Meta{ID: store.NewID("secondary"), Kind: Secondary.Name(), Scope: store.ServerScope(), Server: store.NewID("server")},
		Spec: modulestest.JSON(t, SecondarySpec{Title: "web2", Type: SecondaryCluster, Addresses: []string{"198.51.100.53"}}),
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, sec) }); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{CatalogZone, "racksail.invalid", "printer.localhost", "shop.onion"} {
		_, err := e.Submit(t, changeset.Request{Title: "Create " + name, Actor: owner(alice), DryRun: true,
			Changes: []changeset.Change{zoneChange(t, alice, ZoneSpec{Name: name})}})
		refused(t, err, name, "could never answer")
	}

	// A zone of that name kept from before stays out of knot.conf, and the
	// other accounts' zones are still served.
	kept := &store.Resource{
		Meta: store.Meta{ID: store.NewID("zone"), Kind: Zone.Name(), Scope: alice},
		Spec: modulestest.JSON(t, ZoneSpec{Name: CatalogZone}),
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, kept) }); err != nil {
		t.Fatal(err)
	}
	bz := zoneChange(t, bob, ZoneSpec{Name: "bob.example"})
	e.MustApply(t, changeset.Request{Title: "Create bob.example", Actor: owner(bob), Changes: []changeset.Change{bz}})
	conf := readFile(t, e, KnotConfigFile)
	if strings.Count(conf, "domain: "+CatalogZone) != 1 || !strings.Contains(conf, "domain: bob.example") || !strings.Contains(conf, "domain: alice.example") {
		t.Errorf("knot.conf with a zone named as the catalog:\n%s", conf)
	}
	env, err := m.environment(ctx, e.Store, system.MachineFacts{Hostname: "server", FQDN: "server.example.net"})
	if err != nil {
		t.Fatal(err)
	}
	c, problems, err := m.knotConfig(ctx, e.Store, e.Services.Secrets, "", "", env)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("knot.conf with a zone named as the catalog: %v", err)
	}
	refused(t, problems[kept.ID], "the zone named as the catalog", "could never answer")
}
