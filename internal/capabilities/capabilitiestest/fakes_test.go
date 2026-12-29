package capabilitiestest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var ctx = context.Background()

func owner(kind string) capabilities.Owner {
	return capabilities.Owner{ID: store.NewID(strings.ReplaceAll(kind[strings.Index(kind, ".")+1:], "_", "")), Kind: kind, Scope: store.AccountScope(store.NewID("acct"))}
}

// Every fake can be provided as its capability.
func TestFakesProvide(t *testing.T) {
	r := capabilities.NewRegistry(capabilities.Options{})
	err := r.Add("fakes",
		capabilities.DNS.Provide(NewDNS()), capabilities.DNSNames.Provide(NewDNSNames()),
		capabilities.Databases.Provide(NewDatabases()), capabilities.Storage.Provide(NewStorage()),
		capabilities.Addresses.Provide(NewAddresses()), capabilities.Bridges.Provide(NewBridges()), capabilities.Firewall.Provide(NewFirewall()),
		capabilities.Edge.Provide(NewEdge()), capabilities.Certificates.Provide(NewCertificates()), capabilities.Mail.Provide(NewMail("127.0.0.1", 25)),
		capabilities.Data.Provide(NewData()), capabilities.Monitoring.Provide(NewMonitoring()), capabilities.Usage.Provide(NewUsage()),
		capabilities.Snapshots.Provide(NewSnapshots()), capabilities.Files.Provide(NewFiles()), capabilities.Archive.Provide(NewArchive(nil)),
		capabilities.Suspensions.Provide(NewSuspensions()), capabilities.Plans.Provide(NewPlans()),
		capabilities.Runtimes.Provide(NewRuntimes()), capabilities.VPN.Provide(NewVPN()), capabilities.Power.Provide(NewPower()),
		capabilities.SingleSignOn.Provide(NewSignOn("https://panel.example.com/api/v1/home/oidc")),
		capabilities.Servers.Provide(NewCluster(capabilities.ClusterServer{Name: "panel"}, nil)),
		capabilities.SiteReleases.Provide(NewSiteReleases()), capabilities.ReleaseChecks.Provide(NewReleaseChecks()),
		capabilities.PanelCopies.Provide(NewPanelCopies("", "")), capabilities.Restores.Provide(NewRestores()),
		capabilities.UnderWay.Provide(NewWorkUnderWay()),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(r.Provides("fakes")), len(capabilities.Known()); got != want {
		t.Errorf("the fakes provide %d of the %d capabilities", got, want)
	}
}

func TestDNS(t *testing.T) {
	d := NewDNS("example.com", "shop.example.com")
	site := owner("web.site")
	if z, ok, _ := d.Zone(ctx, nil, "www.shop.example.com"); !ok || z.Name != "shop.example.com" {
		t.Errorf("Zone = %+v, %v", z, ok)
	}
	if _, ok, _ := d.Zone(ctx, nil, "example.net"); ok {
		t.Error("a zone nobody serves was found")
	}
	d.AddRecord(capabilities.DNSRecord{Name: "blog.example.com", Type: capabilities.DNSA, Value: "198.51.100.1"})
	plan, err := d.Ensure(ctx, nil, capabilities.DNSRecordsRequest{Owner: site, Records: []capabilities.DNSRecord{
		{Name: "example.com", Type: capabilities.DNSA, Value: "203.0.113.10"},
		{Name: "blog.example.com", Type: capabilities.DNSCNAME, Value: "example.com"},
		{Name: "example.net", Type: capabilities.DNSA, Value: "203.0.113.10"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Manual) != 1 || plan.Manual[0].Name != "example.net" || len(plan.Conflicts) != 1 || len(plan.Zones) != 1 {
		t.Errorf("plan = %+v", plan)
	}
	if got := d.Owned(site.ID); len(got) != 1 || got[0].Owner != site.ID {
		t.Errorf("owned = %+v", got)
	}
	recs, _ := d.Records(ctx, nil, "example.com", capabilities.DNSA)
	if len(recs) != 1 {
		t.Errorf("records = %+v", recs)
	}
	// Answers take a wildcard's records for a name the zone has nothing at
	// or below, that of the closest name it has, and none for a name it
	// delegates; the zone below has its own.
	for _, r := range []capabilities.DNSRecord{
		{Name: "*.example.com", Type: capabilities.DNSA, Value: "198.51.100.9"},
		{Name: "a.mid.example.com", Type: capabilities.DNSTXT, Value: "there"},
		{Name: "dev.example.com", Type: capabilities.DNSNS, Value: "ns1.example.net"},
		{Name: "*.shop.example.com", Type: capabilities.DNSA, Value: "198.51.100.3"},
	} {
		d.AddRecord(r)
	}
	for name, want := range map[string]string{
		"example.com":          "203.0.113.10",
		"x.y.example.com":      "198.51.100.9",
		"x.mid.example.com":    "",
		"mid.example.com":      "",
		"www.shop.example.com": "198.51.100.3",
		"app.dev.example.com":  "elsewhere",
		"example.net":          "elsewhere",
	} {
		list, ok, err := d.Answer(ctx, nil, name, capabilities.DNSA)
		got := "elsewhere"
		if ok {
			got = ""
			for _, r := range list {
				if r.Name != name {
					t.Errorf("%s answered for %s", name, r.Name)
				}
				got += r.Value
			}
		}
		if err != nil || got != want {
			t.Errorf("Answer(%s) = %q, %v; want %q", name, got, err, want)
		}
	}
	checks, _ := d.Check(ctx, []capabilities.DNSRecord{{Name: "example.com", Type: capabilities.DNSA, Value: "203.0.113.10"}, {Name: "example.net", Type: capabilities.DNSA, Value: "203.0.113.10"}})
	if !checks[0].Found || checks[1].Found {
		t.Errorf("checks = %+v", checks)
	}
	d.Publish(capabilities.DNSRecord{Name: "example.net", Type: capabilities.DNSA, Value: "203.0.113.10"})
	if checks, _ := d.Check(ctx, plan.Manual); !checks[0].Found {
		t.Error("a record published elsewhere isn't found")
	}
	if _, err := d.Ensure(ctx, nil, capabilities.DNSRecordsRequest{Owner: site, Records: []capabilities.DNSRecord{{Name: "Example.com", Type: capabilities.DNSA, Value: "x"}}}); err == nil {
		t.Error("a bad record was taken")
	}
	if _, err := d.Release(ctx, nil, site.ID); err != nil || len(d.Owned(site.ID)) != 0 {
		t.Errorf("Release left %+v: %v", d.Owned(site.ID), err)
	}
	if n := len(d.Requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	d.Err = errors.New("down")
	if _, _, err := d.Zone(ctx, nil, "example.com"); err == nil {
		t.Error("Err wasn't answered")
	}
}

// A request for new zones' records puts them only in the zones made since
// the owner last asked that hold none of its records.
func TestDNSNewZones(t *testing.T) {
	d := NewDNS("example.com")
	site := owner("web.site")
	asked := time.Now()
	d.AddZone("example.net", store.ServerScope())
	req := capabilities.DNSRecordsRequest{Owner: site, NewZones: true, Since: asked, Records: []capabilities.DNSRecord{
		{Name: "example.com", Type: capabilities.DNSA, Value: "203.0.113.10"},
		{Name: "example.net", Type: capabilities.DNSA, Value: "203.0.113.10"},
	}}
	if _, err := d.Ensure(ctx, nil, req); err != nil {
		t.Fatal(err)
	}
	if got := d.Owned(site.ID); len(got) != 1 || got[0].Name != "example.net" {
		t.Errorf("owned = %+v", got)
	}
	req.Since = time.Time{}
	if _, err := d.Ensure(ctx, nil, req); err != nil {
		t.Fatal(err)
	}
	if got := d.Owned(site.ID); len(got) != 2 {
		t.Errorf("asked from the start, owned = %+v", got)
	}
}

func TestDatabases(t *testing.T) {
	d := NewDatabases()
	site := owner("web.site")
	plan, err := d.Provision(ctx, nil, capabilities.DatabaseRequest{Owner: site, Name: "wordpress", Family: capabilities.DatabaseMySQL})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Connection.Engine != capabilities.EngineMariaDB || plan.Connection.Socket == "" || plan.Connection.Password == "" {
		t.Errorf("connection = %+v", plan.Connection)
	}
	again, _ := d.Provision(ctx, nil, capabilities.DatabaseRequest{Owner: site, Name: "wordpress", Family: capabilities.DatabaseMySQL})
	if again.Database != plan.Database {
		t.Error("asking again made another database")
	}
	if c, err := d.Connection(ctx, nil, plan.Database); err != nil || c != plan.Connection {
		t.Errorf("Connection = %+v, %v", c, err)
	}
	if _, err := d.Provision(ctx, nil, capabilities.DatabaseRequest{Owner: site, Name: "x", Engine: capabilities.EngineMySQL}); err == nil {
		t.Error("an engine that isn't offered was used")
	}
	pg, err := d.Provision(ctx, nil, capabilities.DatabaseRequest{Owner: site, Name: "app", Engine: capabilities.EnginePostgreSQL})
	if err != nil || pg.Connection.Port != 5432 {
		t.Errorf("PostgreSQL = %+v, %v", pg.Connection, err)
	}
	engines, _ := d.Engines(ctx, nil)
	if len(engines) != 2 {
		t.Errorf("engines = %+v", engines)
	}
	d.Release(ctx, nil, site.ID)
	if _, err := d.Connection(ctx, nil, plan.Database); !store.ErrNotFound.Is(err) {
		t.Errorf("a released database still connects: %v", err)
	}
	if n := len(d.Requests()); n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
}

func TestStorage(t *testing.T) {
	s := NewStorage()
	app := owner("containers.app")
	plan, err := s.Allocate(ctx, nil, capabilities.VolumeRequest{Owner: app, Name: "config", Purpose: capabilities.VolumeApp, QuotaBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plan.Volume.Path, "/mnt/racksail/tank/apps/") {
		t.Errorf("path = %s", plan.Volume.Path)
	}
	grown, _ := s.Allocate(ctx, nil, capabilities.VolumeRequest{Owner: app, Name: "config", Purpose: capabilities.VolumeApp, QuotaBytes: 2 << 30})
	if grown.Volume.ID != plan.Volume.ID || grown.Volume.QuotaBytes != 2<<30 {
		t.Errorf("growing the volume = %+v", grown.Volume)
	}
	if _, err := s.Allocate(ctx, nil, capabilities.VolumeRequest{Owner: app, Name: "huge", Purpose: capabilities.VolumeApp, QuotaBytes: 1 << 50}); err == nil {
		t.Error("a quota beyond the pool's free space was taken")
	}
	if _, err := s.Allocate(ctx, nil, capabilities.VolumeRequest{Owner: app, Name: "x", Purpose: capabilities.VolumeApp, Pool: "pool_missing"}); err == nil {
		t.Error("a pool that doesn't exist was used")
	}
	s.Release(ctx, nil, app.ID, true)
	if vols, _ := s.Volumes(ctx, nil, app.ID); len(vols) != 0 || len(s.Kept()) != 1 {
		t.Errorf("volumes = %+v, kept = %+v", vols, s.Kept())
	}
}

// unraidArray is an Unraid server's array as its inventory describes it.
func unraidArray() capabilities.PoolItem {
	return capabilities.PoolItem{Name: "array", Type: "parity", Disks: []capabilities.PoolDisk{
		{Slot: "parity", Role: "parity", Serial: "WD-P1", SizeBytes: 8 << 40},
		{Slot: "disk1", Role: "data", Serial: "WD-D1", SizeBytes: 8 << 40, FileSystem: "xfs"},
		{Slot: "disk2", Role: "data", Serial: "WD-D2", SizeBytes: 4 << 40, FileSystem: "xfs"},
	}}
}

func TestStorageAdopt(t *testing.T) {
	s := NewStorage()
	mig := owner("migration.migration")
	mig.Scope = store.ServerScope()

	// Disks only mounted to copy from are the migration's until Release.
	look, err := s.Adopt(ctx, nil, capabilities.AdoptRequest{Owner: mig, Pool: unraidArray()})
	if err != nil {
		t.Fatal(err)
	}
	if look.Pool.ID != "" || len(look.Mounts) != 3 || look.Mounts["disk1"] != "/mnt/racksail/import/"+string(mig.ID)+"/disk1" {
		t.Errorf("mounted to copy from = %+v", look)
	}
	if len(s.Mounted(mig.ID)) != 3 {
		t.Errorf("mounted = %v", s.Mounted(mig.ID))
	}
	s.Release(ctx, nil, mig.ID, false)
	if len(s.Mounted(mig.ID)) != 0 {
		t.Errorf("after Release = %v", s.Mounted(mig.ID))
	}

	// Disks kept become a read-only parity pool, its union at the pool's
	// mount and each data disk at its own.
	kept, err := s.Adopt(ctx, nil, capabilities.AdoptRequest{Owner: mig, Pool: unraidArray(), Name: "media", Keep: true})
	if err != nil {
		t.Fatal(err)
	}
	if kept.Pool.Type != "parity" || !kept.Pool.ReadOnly || kept.Pool.SizeBytes != 12<<40 || kept.Mounts["array"] != "/mnt/racksail/media" ||
		kept.Mounts["disk2"] != "/mnt/racksail/disks/media/disk2" || kept.Mounts["parity"] != "" {
		t.Errorf("kept = %+v", kept)
	}
	share := owner("shares.share")
	if _, err := s.Allocate(ctx, nil, capabilities.VolumeRequest{Owner: share, Name: "data", Purpose: capabilities.VolumeShare, Pool: kept.Pool.ID}); err == nil {
		t.Error("a new volume was made on a read-only pool")
	}
	media, err := s.Allocate(ctx, nil, capabilities.VolumeRequest{Owner: share, Name: "data", Purpose: capabilities.VolumeShare, Pool: kept.Pool.ID, Existing: "/mnt/racksail/media/media"})
	if err != nil || media.Volume.Path != "/mnt/racksail/media/media" {
		t.Errorf("a volume of data taken in place = %+v, %v", media.Volume, err)
	}
	if _, err := s.Allocate(ctx, nil, capabilities.VolumeRequest{Owner: share, Name: "etc", Purpose: capabilities.VolumeShare, Pool: kept.Pool.ID, Existing: "/etc"}); err == nil {
		t.Error("a directory outside the pool became a volume")
	}
	s.Release(ctx, nil, mig.ID, false)
	if pools, _ := s.Pools(ctx, nil); !slices.ContainsFunc(pools, func(p capabilities.StoragePool) bool { return p.ID == kept.Pool.ID }) {
		t.Error("releasing the migration took the pool it adopted away")
	}

	cache := capabilities.PoolItem{Name: "cache", Type: "btrfs", Disks: []capabilities.PoolDisk{
		{Slot: "cache", Role: "data", Serial: "NVME-1", SizeBytes: 1 << 40}, {Slot: "cache2", Role: "data", Serial: "NVME-2", SizeBytes: 1 << 40},
	}}
	if plan, err := s.Adopt(ctx, nil, capabilities.AdoptRequest{Owner: mig, Pool: cache, Keep: true}); err != nil || plan.Pool.Type != "btrfs" || len(plan.Mounts) != 1 || plan.Mounts["cache"] != "/mnt/racksail/cache" {
		t.Errorf("a Btrfs pool = %+v, %v", plan, err)
	}
	for name, req := range map[string]capabilities.AdoptRequest{
		"a name taken":           {Owner: mig, Pool: unraidArray(), Name: "media", Keep: true},
		"a disk that isn't here": {Owner: mig, Pool: capabilities.PoolItem{Name: "old", Type: "xfs", Disks: []capabilities.PoolDisk{{Slot: "old", Role: "data", Serial: "GONE", SizeBytes: 1}}}},
		"no owner":               {Pool: unraidArray()},
		"a pool without disks":   {Owner: mig, Pool: capabilities.PoolItem{Name: "empty", Type: "btrfs"}},
		"a name with a slash":    {Owner: mig, Pool: unraidArray(), Name: "../etc", Keep: true},
	} {
		s.Missing = []string{"GONE"}
		if _, err := s.Adopt(ctx, nil, req); err == nil {
			t.Errorf("%s was adopted", name)
		}
	}
}

func TestAddressesAndBridgesAndFirewall(t *testing.T) {
	a := NewAddresses()
	site := owner("web.site")
	shared, _ := a.For(ctx, nil, site)
	if len(shared) != 2 || !shared[0].IP.Is4() {
		t.Errorf("shared = %+v", shared)
	}
	plan, err := a.Assign(ctx, nil, capabilities.AddressRequest{Owner: site, Family: 4})
	if err != nil || plan.Addresses[0].IP != netip.MustParseAddr("203.0.113.20") {
		t.Fatalf("Assign = %+v, %v", plan, err)
	}
	if own, _ := a.For(ctx, nil, site); len(own) != 1 || own[0].Owner != site.ID {
		t.Errorf("the site's own = %+v", own)
	}
	if _, err := a.Assign(ctx, nil, capabilities.AddressRequest{Owner: owner("web.site")}); err == nil {
		t.Error("an address was dedicated twice")
	}
	if free, _ := a.Addresses(ctx, nil, capabilities.AddressFilter{Free: true, Role: capabilities.AddressDedicated}); len(free) != 0 {
		t.Errorf("free = %+v", free)
	}
	a.Release(ctx, nil, site.ID)
	if free, _ := a.Addresses(ctx, nil, capabilities.AddressFilter{Free: true, Role: capabilities.AddressDedicated}); len(free) != 1 {
		t.Errorf("after Release, free = %+v", free)
	}

	b := NewBridges()
	vm1, vm2 := owner("vms.machine"), owner("vms.machine")
	p1, _ := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: vm1, Mode: capabilities.BridgeNAT})
	p2, _ := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: vm2, Mode: capabilities.BridgeNAT})
	if p1.Bridge.ID != p2.Bridge.ID || len(p1.Bridge.Subnets) != 1 {
		t.Errorf("bridges = %+v, %+v", p1.Bridge, p2.Bridge)
	}
	b.Release(ctx, nil, vm1.ID)
	if list, _ := b.Bridges(ctx, nil); len(list) != 1 {
		t.Errorf("a bridge another VM uses went: %+v", list)
	}
	b.Release(ctx, nil, vm2.ID)
	if list, _ := b.Bridges(ctx, nil); len(list) != 0 {
		t.Errorf("a bridge nothing uses stayed: %+v", list)
	}

	// A bridge made after another went never takes the name or subnet of
	// one still in use.
	b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: vm1, Mode: capabilities.BridgeNAT})
	isolated, _ := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: vm2, Mode: capabilities.BridgeIsolated})
	b.Release(ctx, nil, vm1.ID)
	again, err := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: vm1, Mode: capabilities.BridgeNAT})
	if err != nil {
		t.Fatal(err)
	}
	if again.Bridge.Name == isolated.Bridge.Name || again.Bridge.Subnets[0].Overlaps(isolated.Bridge.Subnets[0]) {
		t.Errorf("a new bridge %+v clashes with %+v", again.Bridge, isolated.Bridge)
	}
	if _, err := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: vm1, Mode: "wifi"}); err == nil {
		t.Error("a bridge of an unknown mode was made")
	}

	// A separate bridge is one account's: its machines share it, and
	// neither the server's own nor another account's attach to it.
	acme, other := store.Scope{Level: store.ScopeAccount, ID: "acct_1"}, store.Scope{Level: store.ScopeAccount, ID: "acct_2"}
	tenant := func(scope store.Scope) capabilities.Owner {
		o := owner("vms.machine")
		o.Scope = scope
		return o
	}
	a1, a2, b1 := tenant(acme), tenant(acme), tenant(other)
	own1, _ := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: a1, Mode: capabilities.BridgeNAT, Separate: true})
	own2, _ := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: a2, Mode: capabilities.BridgeNAT, Separate: true})
	theirs, _ := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: b1, Mode: capabilities.BridgeNAT, Separate: true})
	if own1.Bridge.ID != own2.Bridge.ID || theirs.Bridge.ID == own1.Bridge.ID {
		t.Errorf("separate bridges = %+v, %+v, %+v", own1.Bridge, own2.Bridge, theirs.Bridge)
	}
	if own1.Bridge.ID == again.Bridge.ID {
		t.Errorf("an account's machine shares %+v with the server's", own1.Bridge)
	}
	if _, err := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: a1, Mode: capabilities.BridgeLAN, Separate: true}); err == nil {
		t.Error("an account's machine was put on a bridge of the local network")
	}
	// Leaving one bridge keeps the owner on its others.
	both := tenant(acme)
	b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: both, Mode: capabilities.BridgeNAT, Separate: true})
	iso, _ := b.Ensure(ctx, nil, capabilities.BridgeRequest{Owner: both, Mode: capabilities.BridgeIsolated, Separate: true})
	b.Leave(ctx, nil, both.ID, iso.Bridge.ID)
	list, _ := b.Bridges(ctx, nil)
	for _, br := range list {
		if br.ID == iso.Bridge.ID {
			t.Errorf("the bridge it left, which nothing else uses, stayed: %+v", br)
		}
		if br.ID == own1.Bridge.ID && !slices.Contains(br.Users, both.ID) {
			t.Errorf("leaving one bridge took it off %+v", br)
		}
	}

	f := NewFirewall()
	mail := owner("mail.domain")
	if _, err := f.Open(ctx, nil, capabilities.OpeningsRequest{Owner: mail, Openings: []capabilities.FirewallOpening{
		{Name: "smtp", Protocol: "tcp", Port: 25, Description: "Mail from other servers"},
		{Name: "passive", Protocol: "tcp", Port: 30000, ToPort: 30100, Description: "A range"},
	}}); err != nil {
		t.Fatal(err)
	}
	if !f.Opened("tcp", 25) || !f.Opened("tcp", 30050) || f.Opened("udp", 25) {
		t.Error("Opened doesn't match the openings")
	}
	if _, err := f.Open(ctx, nil, capabilities.OpeningsRequest{Owner: mail, Openings: []capabilities.FirewallOpening{{Name: "x", Protocol: "sctp", Port: 1}}}); err == nil {
		t.Error("an unknown protocol was taken")
	}
	f.Close(ctx, nil, mail.ID)
	if f.Opened("tcp", 25) {
		t.Error("Close left the port open")
	}
}

func TestEdgeAndCertificates(t *testing.T) {
	e := NewEdge()
	app := owner("containers.app")
	plan, err := e.Publish(ctx, nil, capabilities.PublishRequest{Owner: app, Publications: []capabilities.EdgePublication{
		{Name: "web", Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:8096"}, Access: capabilities.EdgePanel},
		{Name: "api", Host: "media.example.com", Path: "/api", Upstream: capabilities.EdgeUpstream{Network: "unix", Address: "/run/app.sock"}, Access: capabilities.EdgePublic},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(plan.Publications[0].Host, ".server.example.com") || plan.URLs["api"] != "https://media.example.com/api" {
		t.Errorf("plan = %+v", plan)
	}
	if list, _ := e.Publications(ctx, nil, app.ID); len(list) != 2 {
		t.Errorf("publications = %+v", list)
	}
	if _, err := e.Publish(ctx, nil, capabilities.PublishRequest{Owner: app, Publications: []capabilities.EdgePublication{{Name: "web", Access: capabilities.EdgePublic}}}); err == nil {
		t.Error("a publication without an upstream was taken")
	}
	for path, good := range map[string]bool{"/health": true, "/health/": true, "health": false, "/health//": false, "/health?deep": false} {
		_, err := e.Publish(ctx, nil, capabilities.PublishRequest{Owner: app, Publications: []capabilities.EdgePublication{{
			Name: "web", Host: "media.example.com", Path: "/api", HealthPath: path, Access: capabilities.EdgePublic,
			Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:8096"},
		}}})
		if (err == nil) != good {
			t.Errorf("a health path of %s = %v", path, err)
		}
	}
	// Another account can't have a host this one publishes, nor anyone
	// the server's own names.
	other := owner("containers.app")
	other.Scope = store.AccountScope(store.NewID("acct"))
	taken := capabilities.EdgePublication{Name: "web", Host: "media.example.com", Upstream: capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:9000"}, Access: capabilities.EdgePublic}
	if _, err := e.Publish(ctx, nil, capabilities.PublishRequest{Owner: other, Publications: []capabilities.EdgePublication{taken}}); !capabilities.ErrHostTaken.Is(err) {
		t.Errorf("another account's host = %v", err)
	}
	taken.Host = "x.server.example.com"
	if _, err := e.Publish(ctx, nil, capabilities.PublishRequest{Owner: other, Publications: []capabilities.EdgePublication{taken}}); !capabilities.ErrHostReserved.Is(err) {
		t.Errorf("a name under the server's = %v", err)
	}
	// The server's own resources may have names under its hostname, but
	// not the hostname itself, where the panel is.
	server := owner("home.service")
	server.Scope = store.ServerScope()
	if _, err := e.Publish(ctx, nil, capabilities.PublishRequest{Owner: server, Publications: []capabilities.EdgePublication{taken}}); err != nil {
		t.Errorf("the server's own name under its hostname = %v", err)
	}
	taken.Host = "server.example.com"
	if _, err := e.Publish(ctx, nil, capabilities.PublishRequest{Owner: server, Publications: []capabilities.EdgePublication{taken}}); !capabilities.ErrHostReserved.Is(err) {
		t.Errorf("the panel's own hostname = %v", err)
	}
	// What Publications answers can be sent back as it is.
	list, _ := e.Publications(ctx, nil, app.ID)
	if again, err := e.Publish(ctx, nil, capabilities.PublishRequest{Owner: app, Publications: list}); err != nil || again.Publications[0].Host != list[0].Host {
		t.Errorf("publishing what Publications answered again = %+v, %v", again, err)
	}
	e.Unpublish(ctx, nil, app.ID)
	if list, _ := e.Publications(ctx, nil, app.ID); len(list) != 0 {
		t.Errorf("after Unpublish = %+v", list)
	}

	// A server without a full name gives what has no host a port, one for
	// what an owner has at different paths and one to each for the rest,
	// and lets it keep it.
	home := NewEdge()
	home.Nameless = true
	at := func(who capabilities.Owner, pubs ...capabilities.EdgePublication) []int {
		t.Helper()
		for i := range pubs {
			pubs[i].Upstream, pubs[i].Access = capabilities.EdgeUpstream{Network: "tcp", Address: "127.0.0.1:8096"}, capabilities.EdgePublic
		}
		plan, err := home.Publish(ctx, nil, capabilities.PublishRequest{Owner: who, Publications: pubs})
		if err != nil {
			t.Fatal(err)
		}
		var ports []int
		for _, p := range plan.Publications {
			if (p.Port != 0) == (p.Host != "") || p.Port != 0 && plan.URLs[p.Name] != "" {
				t.Errorf("publication %+v, at %q", p, plan.URLs[p.Name])
			}
			ports = append(ports, p.Port)
		}
		return ports
	}
	web, api := capabilities.EdgePublication{Name: "web"}, capabilities.EdgePublication{Name: "api", Path: "/api"}
	named := capabilities.EdgePublication{Name: "named", Host: "media.example.com", Port: 62007}
	if ports := at(server, web); !slices.Equal(ports, []int{62000}) {
		t.Errorf("the first owner's port = %v", ports)
	}
	if ports := at(app, web, api, capabilities.EdgePublication{Name: "admin"}, named); !slices.Equal(ports, []int{62001, 62001, 62002, 0}) {
		t.Errorf("the second owner's ports = %v", ports)
	}
	home.Unpublish(ctx, nil, server.ID)
	if ports := at(app, web); !slices.Equal(ports, []int{62001}) {
		t.Errorf("the port kept = %v", ports)
	}

	c := NewCertificates()
	mail := owner("mail.domain")
	cp, err := c.Request(ctx, nil, capabilities.CertificateRequest{Owner: mail, Name: "mail", Hosts: []string{"mail.example.com"}, Group: "mail", Reload: []string{"postfix.service"}})
	if err != nil || cp.Certificate.Chain != "/etc/racksail/certs/mail/fullchain.pem" || !cp.Certificate.NotAfter.IsZero() {
		t.Fatalf("Request = %+v, %v", cp, err)
	}
	expires := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	c.Issue("mail", expires, "")
	if list, _ := c.Certificates(ctx, nil, mail.ID); len(list) != 1 || !list[0].NotAfter.Equal(expires) {
		t.Errorf("certificates = %+v", list)
	}
	c.Issue("mail", time.Time{}, "the CA refused")
	if list, _ := c.Certificates(ctx, nil, mail.ID); list[0].Error != "the CA refused" {
		t.Errorf("a failing certificate = %+v", list[0])
	}
	if _, err := c.Request(ctx, nil, capabilities.CertificateRequest{Owner: mail, Name: "x", Hosts: []string{"Mail.example.com"}}); err == nil {
		t.Error("a bad host name was taken")
	}
	if _, err := c.Request(ctx, nil, capabilities.CertificateRequest{Owner: owner("dns.zone"), Name: "mail", Hosts: []string{"ns1.example.com"}}); !capabilities.ErrCertificateNameTaken.Is(err) {
		t.Errorf("another owner's certificate name = %v", err)
	}
	c.Release(ctx, nil, mail.ID)
	if list, _ := c.Certificates(ctx, nil, mail.ID); len(list) != 0 || len(c.Requests()) != 1 {
		t.Errorf("after Release = %+v", list)
	}
}

func TestOperationsFakes(t *testing.T) {
	m := NewMail("127.0.0.1", 2525)
	if sub, err := m.Submission(ctx); err != nil || sub.Port != 2525 || sub.Security != capabilities.SubmissionNone {
		t.Errorf("Submission = %+v, %v", sub, err)
	}

	data := NewData(capabilities.Backup{Kind: "web.site"}, capabilities.Backup{Kind: "dns.zone"})
	if got := data.Kinds(); !slices.Equal(got, []string{"dns.zone", "web.site"}) {
		t.Errorf("Kinds = %v", got)
	}

	waits := NewRestores()
	reg := capabilities.NewRegistry(capabilities.Options{})
	waiting, other := store.NewID("app"), store.NewID("app")
	if got, err := capabilities.AwaitsData(ctx, reg, nil, waiting); err != nil || got {
		t.Errorf("without anything that restores, an app waits for its data: %v, %v", got, err)
	}
	if err := reg.Add("backups", capabilities.Restores.Provide(waits)); err != nil {
		t.Fatal(err)
	}
	waits.Await(waiting)
	for id, want := range map[store.ID]bool{waiting: true, other: false} {
		if got, err := capabilities.AwaitsData(ctx, reg, nil, id); err != nil || got != want {
			t.Errorf("AwaitsData = %v, %v; want %v", got, err, want)
		}
	}
	imports := NewRestores()
	if err := reg.Add("migration", capabilities.Restores.Provide(imports)); err != nil {
		t.Fatal(err)
	}
	imports.Await(other)
	if got, err := capabilities.AllAwaiting(ctx, reg, nil); err != nil || len(got) != 2 || !got[waiting] || !got[other] {
		t.Errorf("with one waiting for a restore and one for an import, %v wait: %v", got, err)
	}
	waits.Await()
	imports.Await()
	if got, err := capabilities.AllAwaiting(ctx, reg, nil); err != nil || len(got) != 0 {
		t.Errorf("once the restore ended, %v wait: %v", got, err)
	}
	waits.Err = errors.New("the database is locked")
	if _, err := capabilities.AwaitsData(ctx, reg, nil, other); err == nil {
		t.Error("nobody is told that what waits can't be told")
	}

	mon := NewMonitoring(capabilities.MonitoringTarget{Name: "example.com", Units: []string{"racksail-site-example.service"}})
	mon.Set(capabilities.MetricSample{Name: "racksail_mail_queue_messages", Value: 3})
	if targets, _ := mon.Targets(ctx, nil); len(targets) != 1 {
		t.Errorf("targets = %+v", targets)
	}
	if samples, err := mon.Collect(ctx); err != nil || samples[0].Value != 3 {
		t.Errorf("samples = %+v, %v", samples, err)
	}
	mon.Set(capabilities.MetricSample{Name: "queue"})
	if _, err := mon.Collect(ctx); err == nil {
		t.Error("a badly named sample was answered")
	}

	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	u := NewUsage(capabilities.UsageMeter{Name: "web.sites", Title: "Sites", Unit: capabilities.UsageCount, Kind: "web.site"})
	u.Now = func() time.Time { return now }
	acct := store.NewID("acct")
	u.Set(acct, "web.sites", 4)
	if got, _ := u.Usage(ctx, nil, acct); len(got) != 1 || got[0].Value != 4 || !got[0].At.Equal(now) {
		t.Errorf("usage = %+v", got)
	}
	if got, _ := u.Usage(ctx, nil, store.NewID("acct")); got[0].Value != 0 {
		t.Errorf("another account's usage = %+v", got)
	}

	s := NewSnapshots()
	s.Now = func() time.Time { return now }
	res := &store.Resource{Meta: store.Meta{ID: store.NewID("app"), Kind: "containers.app", Generation: 3}}
	update := capabilities.SnapshotRequest{Resource: res, Reason: "Before updating to 1.2.3", Keep: 24 * time.Hour}
	// A preview and its apply both plan, and give one restore point.
	for range 2 {
		if _, err := s.Before(ctx, nil, update); err != nil {
			t.Fatal(err)
		}
	}
	snaps, _ := s.Snapshots(ctx, nil, res.ID)
	if len(snaps) != 1 || !snaps[0].Expires.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("snapshots = %+v", snaps)
	}
	// Another reason, or the settings changed since, is another snapshot.
	s.Before(ctx, nil, capabilities.SnapshotRequest{Resource: res, Reason: "Before cloning to staging"})
	later := *res
	later.Generation++
	s.Before(ctx, nil, capabilities.SnapshotRequest{Resource: &later, Reason: update.Reason})
	if snaps, _ = s.Snapshots(ctx, nil, res.ID); len(snaps) != 3 || snaps[0].ID == snaps[2].ID {
		t.Fatalf("snapshots = %+v", snaps)
	}
	if _, err := s.Restore(ctx, nil, snaps[0].ID); err != nil || len(s.Restored()) != 1 {
		t.Errorf("Restore: %v", err)
	}
	if _, err := s.Restore(ctx, nil, "nothing"); err == nil {
		t.Error("a snapshot nobody took was restored")
	}
}

func TestFiles(t *testing.T) {
	f := NewFiles()
	acct := store.NewID("acct")
	write := func(name, content string) error {
		w, err := f.Create(ctx, acct, name, 0o644)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(w, content); err != nil {
			return err
		}
		return w.Close()
	}
	if err := write("sites/example.com/index.php", "<?php"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("writing under a directory that isn't there: %v", err)
	}
	if err := f.MakeDir(ctx, acct, "sites/example.com", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := write("sites/example.com/index.php", "<?php echo 1;"); err != nil {
		t.Fatal(err)
	}
	if err := write("notes.txt", "hello"); err != nil {
		t.Fatal(err)
	}
	list, _ := f.List(ctx, acct, "")
	if len(list) != 2 || list[0].Path != "notes.txt" || !list[1].Dir {
		t.Errorf("List = %+v", list)
	}
	var walked []string
	if err := f.Walk(ctx, acct, "", func(af capabilities.AccountFile) error {
		walked = append(walked, af.Path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"notes.txt", "sites", "sites/example.com", "sites/example.com/index.php"}; !slices.Equal(walked, want) {
		t.Errorf("Walk = %v, want %v", walked, want)
	}
	r, err := f.Open(ctx, acct, "sites/example.com/index.php")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(r)
	if string(data) != "<?php echo 1;" {
		t.Errorf("read %q", data)
	}
	if err := f.Move(ctx, acct, "sites/example.com", "sites/example.org"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Stat(ctx, acct, "sites/example.org/index.php"); err != nil {
		t.Errorf("the moved file: %v", err)
	}
	if err := f.Move(ctx, acct, "notes.txt", "sites"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("moving over a directory: %v", err)
	}
	if err := f.Chmod(ctx, acct, "notes.txt", 0o600); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.Stat(ctx, acct, "notes.txt"); st.Mode.Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode)
	}
	for _, name := range []string{"../other/secret", "/etc/passwd"} {
		if _, err := f.Stat(ctx, acct, name); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("Stat(%q) = %v, want a permission error", name, err)
		}
	}
	if err := f.Symlink(acct, "etc", "/etc"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Open(ctx, acct, "etc/passwd"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("through a symbolic link: %v", err)
	}
	if _, err := f.Open(ctx, acct, "etc"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("a symbolic link itself: %v", err)
	}
	if err := f.Remove(ctx, acct, "sites"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Stat(ctx, acct, "sites/example.org/index.php"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Remove left what was in the directory: %v", err)
	}
	if err := f.Remove(ctx, acct, ""); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("removing the account's directory: %v", err)
	}
	if root, _ := f.Root(ctx, nil, acct); root != "/srv/racksail/accounts/"+string(acct) {
		t.Errorf("Root = %s", root)
	}
}

func TestArchiveAndImporter(t *testing.T) {
	a := NewArchive([]string{"web.site"}, capabilities.ItemSite)
	res := &store.Resource{Meta: store.Meta{ID: store.NewID("site"), Kind: "web.site"}, Spec: []byte(`{"domains":["example.com"]}`)}
	export, err := a.Export(ctx, nil, res, "/srv/racksail/archives/arc_1")
	if err != nil || len(export.Items) != 1 || export.Items[0].Resource != res.ID {
		t.Fatalf("Export = %+v, %v", export, err)
	}
	items := export.Items
	if err := items[0].Validate(); err != nil {
		t.Error(err)
	}
	if _, err := a.Export(ctx, nil, &store.Resource{Meta: store.Meta{Kind: "mail.mailbox"}}, "/srv/racksail/archives/arc_1"); err == nil {
		t.Error("a kind it doesn't export was exported")
	}
	if _, err := a.Export(ctx, nil, res, "archives/arc_1"); err == nil {
		t.Error("an export into a relative directory was taken")
	}
	mailbox := capabilities.ArchiveItem{Type: capabilities.ItemMailbox, Key: "mailbox:jo@example.com", Title: "jo@example.com", Mailbox: &capabilities.MailboxItem{Address: "jo@example.com"}}
	acct := store.AccountScope(store.NewID("acct"))
	plan, err := a.Import(ctx, nil, capabilities.ArchiveImport{Scope: acct, Items: append(items, mailbox)})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.IDs[items[0].Key].Valid() || len(plan.Skipped) != 1 || plan.Skipped[0].Key != mailbox.Key || len(a.Imports()) != 1 {
		t.Errorf("plan = %+v", plan)
	}
	if _, err := a.Import(ctx, nil, capabilities.ArchiveImport{Scope: acct, Items: items, Data: []capabilities.ImportData{{Item: items[0].Key, Name: "files", Path: "../files"}}}); err == nil {
		t.Error("data at a relative path was imported")
	}
	// Every item goes where items of its type are imported.
	if _, err := a.Import(ctx, nil, capabilities.ArchiveImport{Items: items}); err == nil {
		t.Error("an import to no scope was taken")
	}
	if _, err := a.Import(ctx, nil, capabilities.ArchiveImport{Scope: store.ServerScope(), Items: items}); err == nil {
		t.Error("a site was imported for the server")
	}
	starter := capabilities.ArchiveItem{Type: capabilities.ItemPlan, Key: "plan:starter", Title: "Starter", Plan: &capabilities.PlanItem{Name: "Starter"}}
	plans := NewArchive([]string{"hosting.plan"}, capabilities.ItemPlan)
	if _, err := plans.Import(ctx, nil, capabilities.ArchiveImport{Scope: acct, Items: []capabilities.ArchiveItem{starter}}); err == nil {
		t.Error("a plan was imported into an account")
	}
	if got, err := plans.Import(ctx, nil, capabilities.ArchiveImport{Scope: store.ResellerScope(store.NewID("rsl")), Items: []capabilities.ArchiveItem{starter}}); err != nil || !got.IDs[starter.Key].Valid() {
		t.Errorf("a reseller's plan = %+v, %v", got, err)
	}

	// The fake source answers what it is given, and the migration's checks
	// refuse what isn't right.
	site := capabilities.ArchiveItem{Type: capabilities.ItemSite, Key: "site:example.com", Title: "example.com",
		Site: &capabilities.SiteItem{Domain: "example.com", Runtime: "php"},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}}
	imp := &Importer{
		Inventory: hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: "cwp"}, Accounts: []hooks.ImportAccount{{Account: capabilities.ArchivedAccount{Slug: "acme"}, Items: []capabilities.ArchiveItem{site}}}},
		Transfer: func(it capabilities.ArchiveItem) []hooks.ImportTransfer {
			return []hooks.ImportTransfer{{Item: it.Key, Data: "files", Method: hooks.TransferArchive, Path: "homedir/public_html"}}
		},
	}
	scoped := hooks.ScopedImporter(imp, hooks.ImportScope{Migration: store.NewID("mig")})
	inv, err := scoped.Scan(ctx)
	if err != nil || len(inv.Accounts) != 1 {
		t.Fatalf("Scan = %+v, %v", inv, err)
	}
	transfers, err := scoped.Transfers(ctx, []capabilities.ArchiveItem{site})
	if err != nil || len(transfers) != 1 {
		t.Errorf("Transfers = %+v, %v", transfers, err)
	}
	imp.Inventory.Accounts[0].Items = append(imp.Inventory.Accounts[0].Items, site)
	if _, err := scoped.Scan(ctx); err == nil {
		t.Error("an inventory with two items of one key passed")
	}
	if _, err := scoped.Transfers(ctx, []capabilities.ArchiveItem{mailbox}); err == nil {
		t.Error("a transfer of data the item doesn't have passed")
	}

	p := NewDNSProvider("example.com")
	set := hooks.DNSRecordSet{Name: "home.example.com", Type: capabilities.DNSA, Values: []string{"198.51.100.7"}}
	if err := p.SetRecords(ctx, "example.com", set); err != nil {
		t.Fatal(err)
	}
	set.Values = []string{"198.51.100.8"}
	if err := p.SetRecords(ctx, "example.com", set); err != nil {
		t.Fatal(err)
	}
	if recs, _ := p.Records(ctx, "example.com"); len(recs) != 1 || recs[0].Value != "198.51.100.8" {
		t.Errorf("records = %+v", recs)
	}
	if err := p.SetRecords(ctx, "example.com", hooks.DNSRecordSet{Name: "home.example.net", Type: capabilities.DNSA, Values: []string{"1.2.3.4"}}); err == nil {
		t.Error("a name outside the zone was set")
	}
	if _, err := p.Records(ctx, "example.org"); !store.ErrNotFound.Is(err) {
		t.Errorf("a zone it doesn't hold: %v", err)
	}
}

func TestHomeFakes(t *testing.T) {
	vpn := NewVPN(capabilities.VPNNetwork{Name: "wg0", Kind: "wireguard", Prefixes: []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24")}})
	if nets, err := vpn.Networks(ctx, nil); err != nil || len(nets) != 1 || nets[0].Name != "wg0" {
		t.Errorf("networks = %+v, %v", nets, err)
	}
	power := NewPower()
	if st, err := power.Power(ctx, nil); err != nil || st.OnBattery {
		t.Errorf("a new fake is on battery: %+v %v", st, err)
	}
	power.Set(capabilities.PowerState{OnBattery: true, UPS: []string{"rack"}})
	if st, _ := power.Power(ctx, nil); !st.OnBattery {
		t.Error("Set didn't take")
	}
	sso := NewSignOn("https://panel.example.com/api/v1/home/oidc")
	app := owner("containers.app")
	plan, err := sso.Ensure(ctx, nil, capabilities.SignOnRequest{Owner: app, Name: "Wiki", RedirectURIs: []string{"https://wiki.example.com/callback"}})
	if err != nil || plan.ClientID == "" || plan.Issuer == "" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if _, ok := sso.Client(app.ID); !ok {
		t.Error("the client isn't kept")
	}
	if _, err := sso.Ensure(ctx, nil, capabilities.SignOnRequest{Owner: app}); err == nil {
		t.Error("a client without redirects was made")
	}
	if _, err := sso.Release(ctx, nil, app.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := sso.Client(app.ID); ok {
		t.Error("the client stayed")
	}
}

func TestSuspensions(t *testing.T) {
	s := NewSuspensions()
	acct := store.NewID("acct")
	if _, held, err := s.Suspension(ctx, nil, acct); held || err != nil {
		t.Errorf("an account is held at first: %v", err)
	}
	s.Suspend(acct, capabilities.AccountSuspension{State: "suspended", Reason: "billing"})
	if got, held, _ := s.Suspension(ctx, nil, acct); !held || got.Reason != "billing" {
		t.Errorf("suspension = %+v, %v", got, held)
	}
	s.Lift(acct)
	if _, held, _ := s.Suspension(ctx, nil, acct); held {
		t.Error("a lifted suspension holds the account")
	}
	s.Err = errors.New("down")
	if _, _, err := s.Suspension(ctx, nil, acct); err == nil {
		t.Error("Err isn't answered")
	}
	if len(s.Requests) != 4 {
		t.Errorf("requests = %v", s.Requests)
	}
}

func TestPlans(t *testing.T) {
	p := NewPlans()
	acct := store.NewID("acct")
	if _, has, err := p.Plan(ctx, nil, acct); has || err != nil {
		t.Errorf("an account has a plan at first: %v", err)
	}
	p.Put(acct, capabilities.AccountPlan{ID: "plan_starter", Name: "Starter", Features: []string{capabilities.FeatureCron}})
	got, has, _ := p.Plan(ctx, nil, acct)
	if !has || got.Name != "Starter" || !got.Has(capabilities.FeatureCron) || got.Has(capabilities.FeatureStaging) {
		t.Errorf("plan = %+v, %v", got, has)
	}
	got.Features[0] = capabilities.FeatureStaging
	if again, _, _ := p.Plan(ctx, nil, acct); !again.Has(capabilities.FeatureCron) {
		t.Error("changing an answer changed the fake")
	}
	p.Remove(acct)
	if _, has, _ := p.Plan(ctx, nil, acct); has {
		t.Error("an account keeps its plan once its hosting is gone")
	}
	p.Err = errors.New("down")
	if _, _, err := p.Plan(ctx, nil, acct); err == nil {
		t.Error("Err isn't answered")
	}
	if len(p.Requests) != 5 {
		t.Errorf("requests = %v", p.Requests)
	}
}

// The site releases fake answers the sites and the changes a test set, and
// the release checks fake the steps it was given, listing what it was
// asked.
func TestSiteReleasesAndReleaseChecks(t *testing.T) {
	r := NewSiteReleases()
	site := store.NewID("site")
	r.Add(capabilities.SiteFiles{Site: site, Account: store.NewID("acct"), Name: "blog", Dir: "sites/blog", Live: "sites/blog/releases/r2", Release: "r2",
		Releases: []capabilities.SiteRelease{{ID: "r2", Dir: "sites/blog/releases/r2", Ready: true}, {ID: "r1", Dir: "sites/blog/releases/r1", Ready: true}}})
	if f, ok, err := r.Files(ctx, nil, site); err != nil || !ok || f.Live != "sites/blog/releases/r2" || len(f.Releases) != 2 {
		t.Errorf("Files = %+v, %v, %v", f, ok, err)
	}
	if _, ok, _ := r.Files(ctx, nil, store.NewID("site")); ok {
		t.Error("a site nobody added was found")
	}
	change := &changeset.ResourceChange{ID: site, Kind: "web.site", Op: changeset.OpAction, Action: "rollback"}
	r.SetLive(site, capabilities.LiveChange{Site: site, Files: []capabilities.LiveFiles{{Path: "sites/blog/releases/r1", Format: "dir", Release: "r1"}}})
	if live, err := r.Live(ctx, nil, change); err != nil || len(live.Files) != 1 || live.Files[0].Release != "r1" {
		t.Errorf("Live = %+v, %v", live, err)
	}
	if _, ok, _ := r.WentLive(ctx, nil, change); ok {
		t.Error("a change nothing was set for went live")
	}
	r.SetWentLive(site, capabilities.WentLive{Site: site, Previous: "r2"})
	if went, ok, err := r.WentLive(ctx, nil, change); err != nil || !ok || went.Previous != "r2" {
		t.Errorf("WentLive = %+v, %v, %v", went, ok, err)
	}
	if back := r.Rollback(site, "r1"); back.Op != changeset.OpAction || back.Action != "rollback" || back.ID != site || !strings.Contains(string(back.Input), "r1") {
		t.Errorf("Rollback = %+v", back)
	}
	r.Remove(site)
	if _, ok, _ := r.Files(ctx, nil, site); ok {
		t.Error("a removed site was found")
	}

	checks := NewReleaseChecks()
	req := capabilities.ReleaseCheckRequest{Resource: site, Name: "blog", Account: store.NewID("acct"), Dir: "sites/blog/releases/r3", Release: "r3"}
	if steps, err := checks.Before(ctx, nil, req); err != nil || len(steps) != 0 {
		t.Errorf("Before without steps = %v, %v", steps, err)
	}
	checks.Steps = func(req capabilities.ReleaseCheckRequest) []agent.Step {
		return []agent.Step{{Op: "test.CheckRelease", Title: "Check release " + req.Release}}
	}
	if steps, err := checks.Before(ctx, nil, req); err != nil || len(steps) != 1 || steps[0].Title != "Check release r3" {
		t.Errorf("Before = %v, %v", steps, err)
	}
	if _, err := checks.Before(ctx, nil, capabilities.ReleaseCheckRequest{Resource: site}); err == nil {
		t.Error("a check without its release was answered")
	}
	if got := checks.Requests(); len(got) != 2 || got[1].Dir != "sites/blog/releases/r3" {
		t.Errorf("Requests = %+v", got)
	}
}

// The panel copies fake opens a copy with the key it was written with
// alone, and puts nothing back to check one.
func TestPanelCopies(t *testing.T) {
	c := NewPanelCopies("1a2b-3c4d", "of the old server")
	if key, err := c.Key(ctx, nil); err != nil || key != "1a2b-3c4d" {
		t.Errorf("Key = %q, %v", key, err)
	}
	var file bytes.Buffer
	if err := c.Write(ctx, &file); err != nil {
		t.Fatal(err)
	}
	c.BackupKey, c.Settings = "", ""
	if _, err := c.Key(ctx, nil); !errors.Is(err, c.NoKey) {
		t.Errorf("Key without one: %v", err)
	}
	if err := c.Restore(ctx, bytes.NewReader(file.Bytes()), "5e6f-7081", false); !errors.Is(err, c.NoKey) || c.Restored != "" {
		t.Errorf("another key restored %q: %v", c.Restored, err)
	}
	if err := c.Restore(ctx, bytes.NewReader(file.Bytes()), "1a2b-3c4d", true); err != nil || c.Restored != "" {
		t.Errorf("a check restored %q: %v", c.Restored, err)
	}
	if err := c.Restore(ctx, &file, "1a2b-3c4d", false); err != nil || c.Restored != "of the old server" {
		t.Errorf("restored %q: %v", c.Restored, err)
	}
	c.Err = errors.New("the database is busy")
	if err := c.Write(ctx, &file); !errors.Is(err, c.Err) {
		t.Errorf("Write = %v", err)
	}
}

// What is under way is what it was told, of every module that says so.
func TestWorkUnderWay(t *testing.T) {
	r := capabilities.NewRegistry(capabilities.Options{})
	build := capabilities.Work{Title: "Build the parity of the pool media", After: capabilities.WorkGoesOn}
	scan := capabilities.Work{Title: "Scan the sites", After: capabilities.WorkWaits}
	pools, scans := NewWorkUnderWay(build), NewWorkUnderWay()
	if err := errors.Join(r.Add("storage", capabilities.UnderWay.Provide(pools)), r.Add("security", capabilities.UnderWay.Provide(scans))); err != nil {
		t.Fatal(err)
	}
	scans.Set(scan)
	if got, err := capabilities.AllUnderWay(ctx, r, nil); err != nil || len(got) != 2 || !slices.Contains(got, build) || !slices.Contains(got, scan) {
		t.Errorf("under way: %+v (%v)", got, err)
	}
	pools.Err = errors.New("the pools can't be read")
	if _, err := capabilities.AllUnderWay(ctx, r, nil); !errors.Is(err, pools.Err) {
		t.Errorf("a module that fails: %v", err)
	}
}
