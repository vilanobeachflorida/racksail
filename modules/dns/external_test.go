package dns

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// fakeProvider is an outside DNS service, as an add-on provides one at
// provide.dns.
type fakeProvider struct {
	mu       sync.Mutex
	zones    map[string]map[string][]string
	settings []json.RawMessage
	sets     []hooks.DNSRecordSet
	fail     error
}

func newFakeProvider(zones ...string) *fakeProvider {
	p := &fakeProvider{zones: map[string]map[string][]string{}}
	for _, z := range zones {
		p.zones[z] = map[string][]string{}
	}
	return p
}

func setKey(name string, t capabilities.DNSRecordType) string { return name + " " + string(t) }

func (p *fakeProvider) Zones(ctx context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return nil, p.fail
	}
	var out []string
	for z := range p.zones {
		out = append(out, z)
	}
	sort.Strings(out)
	return out, nil
}

func (p *fakeProvider) Records(ctx context.Context, zone string) ([]capabilities.DNSRecord, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []capabilities.DNSRecord
	for key, values := range p.zones[zone] {
		name, t, _ := strings.Cut(key, " ")
		for _, v := range values {
			out = append(out, capabilities.DNSRecord{Name: name, Type: capabilities.DNSRecordType(t), Value: v, TTL: 300})
		}
	}
	return out, nil
}

func (p *fakeProvider) SetRecords(ctx context.Context, zone string, set hooks.DNSRecordSet) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := set.Validate(); err != nil {
		return err
	}
	p.sets = append(p.sets, set)
	if len(set.Values) == 0 {
		delete(p.zones[zone], setKey(set.Name, set.Type))
		return nil
	}
	p.zones[zone][setKey(set.Name, set.Type)] = slices.Clone(set.Values)
	return nil
}

func (p *fakeProvider) values(zone, name string, t capabilities.DNSRecordType) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := slices.Clone(p.zones[zone][setKey(name, t)])
	sort.Strings(v)
	return v
}

// provide registers the fake as the provider fakedns.
func provide(t *testing.T, e *modulestest.Env, p *fakeProvider) {
	t.Helper()
	err := e.Hooks.Registry.Register(hooks.Registration{
		Point: hooks.ProvideDNS, Kind: hooks.Provide, Owner: "addon:fakedns",
		Provider: &hooks.Provider{Name: "fakedns", Title: "Fake DNS", Open: func(ctx context.Context, settings json.RawMessage) (any, error) {
			p.mu.Lock()
			p.settings = append(p.settings, settings)
			p.mu.Unlock()
			return p, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestExternalZones(t *testing.T) {
	e, m := newEnv(t, nil)
	p := newFakeProvider("example.org")
	provide(t, e, p)
	scope := e.Account(t)
	conn := changeset.Change{Op: changeset.OpCreate, Kind: Connection.Name(), ID: store.NewID("dnsconn"), Scope: scope,
		Spec: modulestest.JSON(t, ConnectionSpec{Title: "My DNS", Provider: "fakedns", Settings: map[string]any{"account": "acme"}})}
	conn.Secrets = map[string]string{"secret": "api-token"}
	e.MustApply(t, changeset.Request{Title: "Connect", Changes: []changeset.Change{conn}})
	c, err := Connection.Get(context.Background(), e.Store, conn.ID)
	if err != nil || strings.Join(c.Status.Zones, ",") != "example.org" {
		t.Fatalf("the connection: %+v %v", c, err)
	}
	var settings map[string]any
	if err := json.Unmarshal(p.settings[0], &settings); err != nil || settings["secret"] != "api-token" || settings["account"] != "acme" {
		t.Errorf("the provider got the settings %s", p.settings[0])
	}

	zc := zoneChange(t, scope, ZoneSpec{Name: "example.org", Mode: ModeExternal, Connection: conn.ID})
	www := recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeA, Value: "198.51.100.7"})
	www.ID = store.NewID("rec")
	e.MustApply(t, changeset.Request{Title: "Keep example.org", Changes: []changeset.Change{zc, www,
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeA, Value: "198.51.100.8"}),
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeMX, Value: "10 mail.example.org"}),
	}})
	if got := p.values("example.org", "www.example.org", TypeA); strings.Join(got, ",") != "198.51.100.7,198.51.100.8" {
		t.Errorf("the provider has %v at www", got)
	}
	if got := p.values("example.org", "example.org", TypeMX); strings.Join(got, ",") != "10 mail.example.org" {
		t.Errorf("the provider has %v as MX", got)
	}
	if z := getZone(t, e, zc.ID); z.Status.Provider != "My DNS" || z.Status.Records != 3 || z.Status.DNSSEC != nil {
		t.Errorf("the external zone's status: %+v", z.Status)
	}
	if _, err := e.Machine.Backend().Files.Stat(context.Background(), zoneFilePath("example.org")); err == nil {
		t.Error("an external zone has a file on the server")
	}

	// Renaming a record clears its old set.
	r, err := Record.Get(context.Background(), e.Store, www.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.Spec.Name = "shop"
	e.MustApply(t, changeset.Request{Title: "Rename", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Record.Name(), ID: www.ID, Spec: modulestest.JSON(t, r.Spec)}}})
	if got := p.values("example.org", "www.example.org", TypeA); strings.Join(got, ",") != "198.51.100.8" {
		t.Errorf("www still has %v", got)
	}
	if got := p.values("example.org", "shop.example.org", TypeA); strings.Join(got, ",") != "198.51.100.7" {
		t.Errorf("shop has %v", got)
	}

	// What changed at the service is sent again.
	p.mu.Lock()
	p.zones["example.org"][setKey("www.example.org", TypeA)] = []string{"192.0.2.66"}
	p.mu.Unlock()
	e.MustApply(t, changeset.Request{Title: "Sync", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Zone.Name(), ID: zc.ID, Action: "sync"}}})
	if got := p.values("example.org", "www.example.org", TypeA); strings.Join(got, ",") != "198.51.100.8" {
		t.Errorf("syncing left %v at www", got)
	}

	// Certificates are proved through the service too.
	ch := &challenger{m: m}
	rec := edge.DNSRecord{Name: "_acme-challenge.shop", Type: "TXT", Value: "abcDEF123_-xyz"}
	if err := ch.PresentRecord(context.Background(), "example.org", rec); err != nil {
		t.Fatal(err)
	}
	if got := p.values("example.org", "_acme-challenge.shop.example.org", TypeTXT); strings.Join(got, ",") != "abcDEF123_-xyz" {
		t.Errorf("the challenge: %v", got)
	}
	if err := ch.CleanUpRecord(context.Background(), "example.org", rec); err != nil {
		t.Fatal(err)
	}
	if got := p.values("example.org", "_acme-challenge.shop.example.org", TypeTXT); len(got) != 0 {
		t.Errorf("the challenge stays: %v", got)
	}

	// The connection stays while the zone uses it, and deleting the zone
	// leaves the service's records alone.
	if _, err := e.Submit(t, changeset.Request{Title: "Disconnect", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Connection.Name(), ID: conn.ID}}}); !ErrConnectionInUse.Is(err) {
		t.Errorf("deleting a connection in use: %v", err)
	}
	e.MustApply(t, changeset.Request{Title: "Stop keeping example.org", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Zone.Name(), ID: zc.ID}}})
	if got := p.values("example.org", "example.org", TypeMX); len(got) != 1 {
		t.Errorf("deleting the zone here removed its records there: %v", got)
	}
	e.MustApply(t, changeset.Request{Title: "Disconnect", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Connection.Name(), ID: conn.ID}}})

	// A service that fails says so.
	p.fail = errors.New("the token was revoked")
	conn2 := changeset.Change{Op: changeset.OpCreate, Kind: Connection.Name(), ID: store.NewID("dnsconn"), Scope: scope,
		Spec: modulestest.JSON(t, ConnectionSpec{Title: "Broken", Provider: "fakedns"})}
	cs, err := e.Submit(t, changeset.Request{Title: "Connect", Changes: []changeset.Change{conn2}})
	if err != nil || cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "the token was revoked") {
		t.Errorf("a failing service: %+v %v", cs, err)
	}
}

func TestChallengesOnPrimaryZones(t *testing.T) {
	e, m := newEnv(t, nil)
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	ch := &challenger{m: m}
	rec := edge.DNSRecord{Name: "_acme-challenge", Type: "TXT", Value: "token-digest_123"}
	if err := ch.PresentRecord(context.Background(), "example.com", rec); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		out, err := e.Machine.Backend().Exec.Run(context.Background(), knotcCommand("zone-read", "example.com", "_acme-challenge.example.com.", "TXT"))
		if err != nil {
			t.Fatal(err)
		}
		return string(out.Stdout)
	}
	if !strings.Contains(read(), `"token-digest_123"`) {
		t.Errorf("the challenge isn't served: %s", read())
	}
	// A change of the zone's records loads its file again while the
	// certificate authority may still check: the challenge stays served.
	e.MustApply(t, changeset.Request{Title: "Add mail", Changes: []changeset.Change{
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "mail", Type: TypeA, Value: "203.0.113.25"}),
	}})
	if !strings.Contains(readFile(t, e, zoneFilePath("example.com")), "mail\t") {
		t.Fatal("the zone's file wasn't written again")
	}
	if !strings.Contains(read(), `"token-digest_123"`) {
		t.Errorf("loading the zone's file again dropped the challenge: %s", read())
	}
	// Presenting it again changes nothing; cleaning it up takes it away.
	if err := ch.PresentRecord(context.Background(), "example.com", rec); err != nil {
		t.Fatal(err)
	}
	if err := ch.CleanUpRecord(context.Background(), "example.com", rec); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(), "token-digest_123") {
		t.Errorf("the challenge stays: %s", read())
	}
	if _, err := e.Machine.Backend().Files.Stat(context.Background(), challengesFile("example.com")); err == nil {
		t.Error("the challenge is still kept for the next load")
	}
	records, _, err := e.Events.QueryAudit(context.Background(), events.Query{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range records {
		if r.Action == "dns.zone.challenge" && r.Subject == zc.ID {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d challenges were recorded in the audit log", n)
	}
	if err := ch.PresentRecord(context.Background(), "nowhere.example", rec); !ErrChallengeZone.Is(err) {
		t.Errorf("a challenge for a name no zone here serves: %v", err)
	}
}

func TestArchiveRoundTrip(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com", Transfers: ZoneTransfers{Addresses: []string{"192.0.2.53"}, TSIGName: "xfr"}})
	zc.Secrets = map[string]string{"tsigKey": "em9uZS1rZXktem9uZS1rZXktem9uZS1rZXk="}
	owned := recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "shop", Type: TypeA, Value: "203.0.113.80"})
	owned.Labels = map[string]string{capabilities.OwnerLabel: string(store.NewID("site"))}
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc, owned,
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeMX, Value: "10 mail.example.com"}),
	}})
	a := &archive{m: m}
	res, err := e.Store.Get(ctx, zc.ID)
	if err != nil {
		t.Fatal(err)
	}
	exp, err := a.Export(ctx, e.Store, res, "/var/lib/racksail/archive")
	if err != nil {
		t.Fatal(err)
	}
	item := exp.Items[0]
	if item.Type != capabilities.ItemDNSZone || item.Key != "dns_zone:example.com" || len(item.DNSZone.Records) != 1 {
		t.Fatalf("the item: %+v", item)
	}
	for _, r := range item.DNSZone.Records {
		if r.Name == "shop.example.com" || r.Owner != "" {
			t.Errorf("the archive has a record another module keeps: %+v", r)
		}
	}
	if len(exp.Secrets) != 1 || exp.Secrets[0].Name != "spec.tsigKey" || len(exp.Contents) != 1 {
		t.Errorf("secrets %+v, contents %+v", exp.Secrets, exp.Contents)
	}
	if _, err := agent.Execute(ctx, e.Agent, exp.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if file := readFile(t, e, "/var/lib/racksail/archive/data/dns/example.com.zone"); !strings.Contains(file, "MX\t10 mail.example.com.") {
		t.Errorf("the archive's zone file:\n%s", file)
	}

	other := e.Account(t)
	plan, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{
		Scope: other, Source: capabilities.ArchiveSource{Product: "racksail"}, Items: exp.Items,
		Resources: map[store.ID]capabilities.ArchivedResource{zc.ID: {Kind: Zone.Name(), ID: zc.ID, Spec: res.Spec}},
		Secrets:   exp.Secrets, Domains: map[string]string{"example.com": "example.net"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 2 || plan.IDs["dns_zone:example.com"] != plan.Changes[0].ID || plan.Changes[0].Secrets["tsigKey"] == "" {
		t.Fatalf("the import's plan: %+v", plan)
	}
	e.MustApply(t, changeset.Request{Title: "Import", Changes: plan.Changes})
	z := zoneNamed(t, e, "example.net")
	if z.Scope != other || z.Status.Records != 1 || z.Spec.Transfers.TSIGName != "xfr" {
		t.Errorf("the imported zone: %+v", z)
	}
	if again, err := a.Import(ctx, e.Store, capabilities.ArchiveImport{Scope: other, Source: capabilities.ArchiveSource{Product: "racksail"}, Items: exp.Items}); err != nil || len(again.Skipped) != 1 {
		t.Errorf("importing a zone this server has: %+v %v", again, err)
	}
}

func TestBackupsKeepTheKeys(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	zc := zoneChange(t, e.Account(t), ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	res, err := e.Store.Get(ctx, zc.ID)
	if err != nil {
		t.Fatal(err)
	}
	b := m.Backups()[0]
	dir := "/var/lib/racksail/backup"
	if err := e.Machine.Backend().Files.Mkdir(ctx, dir, 0o700, sysRoot); err != nil {
		t.Fatal(err)
	}
	dump, err := b.Dump(ctx, res, dir)
	if err != nil || len(dump) != 1 {
		t.Fatalf("dump: %v %v", dump, err)
	}
	if _, err := agent.Execute(ctx, e.Agent, dump, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if keys := readFile(t, e, dir+"/knot/example.com/keys.json"); !strings.Contains(keys, `"ksk":true`) {
		t.Errorf("the backup has no key-signing key: %s", keys)
	}
	// knotd, which runs as knot, wrote them in its own storage; the agent
	// carried them into the backup, which knot may not be able to reach.
	files := e.Machine.Backend().Files
	if info, err := files.Stat(ctx, dir+"/knot/example.com/keys.json"); err != nil || info.Owner != "root" {
		t.Errorf("the backup's keys: %+v %v", info, err)
	}
	restore, err := b.Restore(ctx, res, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, restore, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if left, err := files.ReadDir(ctx, keysDir+"/"+keysWork); err != nil || len(left) != 0 {
		t.Errorf("the copies made on the way stay: %v %v", left, err)
	}
}

// Turning DNS off stops Knot DNS but keeps the zones, and backups go on: a
// zone's keys are those Knot DNS wrote as it stopped, and a restore made
// meanwhile is what it signs with once DNS is on again.
func TestBackupsWhileDNSIsOff(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	files := e.Machine.Backend().Files
	zc := zoneChange(t, e.Account(t), ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	res, err := e.Store.Get(ctx, zc.ID)
	if err != nil {
		t.Fatal(err)
	}
	keys := func() string {
		t.Helper()
		out, err := ZoneKeys.Call(ctx, e.Agent, ZoneKeysInput{Zone: "example.com"}, agent.CallOptions{})
		if err != nil || len(out.Keys) == 0 {
			t.Fatalf("the zone's keys: %+v %v", out, err)
		}
		raw, _ := json.Marshal(out.Keys)
		return string(raw)
	}
	run := func(steps []agent.Step, err error) error {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		_, err = agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil)
		return err
	}
	b := m.Backups()[0]
	dir := "/var/lib/racksail/backup"
	if err := files.Mkdir(ctx, dir, 0o700, sysRoot); err != nil {
		t.Fatal(err)
	}
	if err := run(b.Dump(ctx, res, dir)); err != nil {
		t.Fatal(err)
	}
	before := keys()

	// The keys roll over after that backup.
	if _, err := ZoneControl.Call(ctx, e.Agent, ZoneControlInput{Zone: "example.com", Action: ControlRollZSK}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	rolled := keys()
	if rolled == before {
		t.Fatal("the keys didn't roll over")
	}

	e.TurnOff(t, "dns")
	e.RequireUnit(t, knotUnit, "inactive")
	off := "/var/lib/racksail/backup-off"
	if err := files.Mkdir(ctx, off, 0o700, sysRoot); err != nil {
		t.Fatal(err)
	}
	if err := run(b.Dump(ctx, res, off)); err != nil {
		t.Fatalf("a backup while DNS is off: %v", err)
	}
	if got, want := readFile(t, e, off+"/knot/example.com/keys.json"), readFile(t, e, keysPath(keysHeld, "example.com")+"/keys.json"); got != want {
		t.Errorf("the backup made while DNS is off has other keys than Knot DNS had:\n%s\n%s", got, want)
	}

	// Restoring the first backup while DNS is off waits for Knot DNS, and
	// a backup made meanwhile has the restored keys.
	if err := run(b.Restore(ctx, res, dir)); err != nil {
		t.Fatalf("a restore while DNS is off: %v", err)
	}
	if err := run(b.Dump(ctx, res, off)); err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, e, off+"/knot/example.com/keys.json"), readFile(t, e, dir+"/knot/example.com/keys.json"); got != want {
		t.Errorf("a backup after the restore has other keys:\n%s\n%s", got, want)
	}

	e.TurnOn(t, "dns")
	e.Settle(t)
	e.RequireUnit(t, knotUnit, "active")
	if got := keys(); got != before {
		t.Errorf("Knot DNS signs with other keys than the restored ones:\n%s\n%s", got, before)
	}
	if _, err := files.Stat(ctx, keysDir+"/"+keysHeld); err == nil {
		t.Error("the copies held while DNS was off stay once it is on")
	}
	if _, err := files.Stat(ctx, keysDir+"/"+keysPending); err == nil {
		t.Error("the restored keys stay once loaded")
	}

	// With DNS on, a backup is of the keys Knot DNS has now.
	if err := run(b.Dump(ctx, res, off)); err != nil {
		t.Fatal(err)
	}
}

func TestMonitoringTargets(t *testing.T) {
	e, m := newEnv(t, nil)
	ctx := context.Background()
	mon := &monitor{m: m}
	if targets, err := mon.Targets(ctx, e.Store); err != nil || len(targets) != 0 {
		t.Fatalf("targets with no zones: %v %v", targets, err)
	}
	zc := zoneChange(t, e.Account(t), ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	targets, err := mon.Targets(ctx, e.Store)
	if err != nil || len(targets) != 2 || targets[0].Units[0] != knotUnit || targets[1].Units[0] != unboundUnit {
		t.Fatalf("targets: %+v %v", targets, err)
	}
	samples, err := mon.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]float64{}
	for _, s := range samples {
		if err := s.Validate(); err != nil {
			t.Error(err)
		}
		names[s.Name] += s.Value
	}
	if names["racksail_dns_zones"] != 1 || names["racksail_dns_records"] != 3 || names["racksail_dns_zones_signed"] != 1 || names["racksail_dns_requests_total"] == 0 {
		t.Errorf("samples: %v", names)
	}
	for _, hc := range m.HealthChecks() {
		if err := hc.Check(ctx, e.Services); err != nil {
			t.Errorf("health check %s: %v", hc.Name, err)
		}
	}
}

// unknownAddresses is a network module that doesn't know the server's
// addresses yet.
type unknownAddresses struct{ capabilities.AddressAllocation }

func (unknownAddresses) Addresses(ctx context.Context, rd store.Reader, f capabilities.AddressFilter) ([]capabilities.NetworkAddress, error) {
	return nil, nil
}

func (unknownAddresses) For(ctx context.Context, rd store.Reader, owner capabilities.Owner) ([]capabilities.NetworkAddress, error) {
	return nil, nil
}

// Without the server's addresses, Knot DNS answers on every address and the
// local resolver doesn't run, so neither the health checks nor monitoring
// expect it; a stopped Knot DNS fails its check with what it is.
func TestHealthFollowsWhatRuns(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("network",
		capabilities.Addresses.Provide(unknownAddresses{}),
		capabilities.Firewall.Provide(capabilitiestest.NewFirewall()),
	), m)
	e.TurnOn(t, "dns")
	ctx := context.Background()
	zc := zoneChange(t, e.Account(t), ZoneSpec{Name: "example.com"})
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
	if conf := readFile(t, e, KnotConfigFile); !strings.Contains(conf, "listen: [ 0.0.0.0@53, ::@53 ]") {
		t.Errorf("Knot DNS doesn't answer on every address:\n%s", conf)
	}
	e.RequireUnit(t, unboundUnit, "inactive")
	targets, err := (&monitor{m: m}).Targets(ctx, e.Store)
	if err != nil || len(targets) != 1 || targets[0].Units[0] != knotUnit {
		t.Errorf("targets: %+v %v", targets, err)
	}
	checks := map[string]modules.HealthCheck{}
	for _, hc := range m.HealthChecks() {
		checks[hc.Name] = hc
		if err := hc.Check(ctx, e.Services); err != nil {
			t.Errorf("health check %s: %v", hc.Name, err)
		}
	}
	if err := e.Machine.Backend().Units.Stop(ctx, knotUnit); err != nil {
		t.Fatal(err)
	}
	if err := checks["knot"].Check(ctx, e.Services); !ErrServiceDown.Is(err) {
		t.Errorf("the check of a stopped Knot DNS: %v", err)
	}
}

// systemd-resolved has port 53 on two loopback addresses, so Knot DNS could
// not answer on every address beside it: it makes room while there are
// zones and the server's addresses aren't known, and has the port back
// after the last zone.
func TestKnotGetsPort53(t *testing.T) {
	const makesRoom = "/etc/systemd/resolved.conf.d/racksail-knot.conf"
	for _, c := range []struct {
		name      string
		addresses capabilities.AddressAllocation
		everyone  bool
	}{
		{"without known addresses", unknownAddresses{}, true},
		{"on the server's own addresses", capabilitiestest.NewAddresses(), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := New()
			e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("network",
				capabilities.Addresses.Provide(c.addresses),
				capabilities.Firewall.Provide(capabilitiestest.NewFirewall()),
			), m)
			e.TurnOn(t, "dns")
			zc := zoneChange(t, e.Account(t), ZoneSpec{Name: "example.com"})
			done := e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc}})
			if conf := readFile(t, e, KnotConfigFile); strings.Contains(conf, "0.0.0.0@53") != c.everyone {
				t.Fatalf("Knot DNS's configuration:\n%s", conf)
			}
			room := func() bool {
				_, err := e.Machine.Backend().Files.ReadFile(context.Background(), makesRoom, 0)
				return err == nil
			}
			if room() != c.everyone {
				t.Errorf("systemd-resolved makes room for Knot DNS: %v, want %v", !c.everyone, c.everyone)
			}
			e.MustApply(t, changeset.Request{Title: "Delete example.com", Changes: []changeset.Change{{
				Op: changeset.OpDelete, Kind: Zone.Name(), ID: done.Changes[0].ID,
			}}})
			if room() {
				t.Error("systemd-resolved doesn't have the port back after the last zone")
			}
		})
	}
}
