package dns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// installed is a simulated server with Knot DNS and Unbound installed and
// running, and an agent to call.
func installed(t *testing.T) (*sim.Machine, *agent.Local) {
	t.Helper()
	m := sim.New(sim.Options{Packages: []string{"knot", "knot-dnssecutils", "unbound", "dns-root-data"}})
	return m, agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler))
}

func simpleConfig(zones ...string) KnotConfig {
	c := KnotConfig{Listen: []string{"203.0.113.10@53"}}
	for _, z := range zones {
		c.Zones = append(c.Zones, KnotZone{Domain: z, File: zoneFilePath(z)})
	}
	return c
}

func TestServerConfigIsCheckedAndPutBack(t *testing.T) {
	ctx := context.Background()
	bare := agent.NewLocal(sim.New(sim.Options{}).Backend(), slog.New(slog.DiscardHandler))
	// Before Knot DNS is installed, a preview says what would change and
	// nothing else happens.
	res, err := ApplyServerConfig.Call(ctx, bare, ServerConfigInput{Config: simpleConfig("example.com")}, agent.CallOptions{Check: true})
	if err != nil || !res.Changed {
		t.Fatalf("a preview before the install: %+v %v", res, err)
	}
	if _, err := ApplyServerConfig.Call(ctx, bare, ServerConfigInput{Config: simpleConfig("example.com")}, agent.CallOptions{}); !ErrKnotMissing.Is(err) {
		t.Errorf("configuring Knot DNS before it is installed: %v", err)
	}
	if res, err := ApplyServerConfig.Call(ctx, bare, ServerConfigInput{Config: simpleConfig(), Optional: true}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("an optional configuration without Knot DNS: %+v %v", res, err)
	}

	m, a := installed(t)
	if res, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: simpleConfig("example.com")}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("the first configuration: %+v %v", res, err)
	}
	if res, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: simpleConfig("example.com")}, agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("the same configuration again: %+v %v", res, err)
	}
	before, _ := m.Backend().Files.ReadFile(ctx, KnotConfigFile, 0)
	// knotc refuses the next one: the file stays as it was.
	m.SetProgram(knotcPath, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if len(cmd.Args) == 3 && cmd.Args[2] == "conf-check" {
			return system.Output{ExitCode: 1, Stderr: []byte("error: config, item 'zone' (invalid value)")}, nil
		}
		return simKnotc(ctx, m, cmd)
	})
	_, err = ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: simpleConfig("example.com", "example.org")}, agent.CallOptions{})
	if !ErrConfigRefused.Is(err) || !strings.Contains(err.Error(), "invalid value") {
		t.Fatalf("a refused configuration: %v", err)
	}
	after, _ := m.Backend().Files.ReadFile(ctx, KnotConfigFile, 0)
	if string(after) != string(before) {
		t.Error("a refused configuration replaced the one before")
	}
	entries, _ := m.Backend().Files.ReadDir(ctx, knotDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Path, knotDir+"/.knot.conf") {
			t.Errorf("%s was left behind", e.Path)
		}
	}
	// Invalid input never reaches the agent's programs.
	if _, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: KnotConfig{Listen: []string{"x"}}}, agent.CallOptions{}); err == nil {
		t.Error("an invalid configuration was taken")
	}
}

func TestZoneFilesAreCheckedFirst(t *testing.T) {
	ctx := context.Background()
	m, a := installed(t)
	zone := smallZone()
	if _, err := PublishZone.Call(ctx, a, PublishZoneInput{Zone: "example.com", Content: string(zone)}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := PublishZone.Call(ctx, a, PublishZoneInput{Zone: "example.com", Content: string(zone)}, agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("publishing the same file again: %+v %v", res, err)
	}
	_, err := PublishZone.Call(ctx, a, PublishZoneInput{Zone: "example.com", Content: "@ 3600 IN A 203.0.113.10\n"}, agent.CallOptions{})
	if !ErrZoneRefused.Is(err) {
		t.Fatalf("a file without its SOA record: %v", err)
	}
	if got, _ := m.Backend().Files.ReadFile(ctx, zoneFilePath("example.com"), 0); string(got) != string(zone) {
		t.Error("a refused file replaced the one before")
	}
	if res, err := RemoveZone.Call(ctx, a, ZoneInput{Zone: "example.com"}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("removing the zone: %+v %v", res, err)
	}
	if res, err := RemoveZone.Call(ctx, a, ZoneInput{Zone: "example.com"}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("removing it again: %+v %v", res, err)
	}
}

// smallZone is a small zone file.
func smallZone() []byte {
	return ZoneFile{
		Name: "example.com", TTL: 3600, Nameservers: []string{"ns1.example.net"},
		SOA:     SOA{Primary: "ns1.example.net", Contact: "hostmaster@example.net", Refresh: 3600, Retry: 600, Expire: 1209600, Minimum: 3600},
		Records: []FileRecord{{Name: Apex, Type: TypeA, Value: "203.0.113.10"}},
	}.Render()
}

func TestTheServersResolverIsPutBack(t *testing.T) {
	ctx := context.Background()
	m, a := installed(t)
	files := m.Backend().Files
	stub := "/run/systemd/resolve/stub-resolv.conf"
	if err := files.WriteFile(ctx, ResolvConf, nil, 0o644, sysRoot); err != nil {
		t.Fatal(err)
	}
	if err := files.Remove(ctx, ResolvConf); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/run/systemd", "/run/systemd/resolve"} {
		_ = files.Mkdir(ctx, dir, 0o755, sysRoot)
	}
	if err := files.WriteFile(ctx, stub, []byte("nameserver 127.0.0.53\nsearch lan\n"), 0o644, sysRoot); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "../run/systemd/resolve/stub-resolv.conf", ResolvConf); err != nil {
		t.Fatal(err)
	}
	if res, err := UseLocalResolver.Call(ctx, a, LocalResolverInput{Enable: true}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("pointing the server at the local resolver: %+v %v", res, err)
	}
	got, err := files.ReadFile(ctx, ResolvConf, 0)
	if err != nil || !ours(got) || !strings.Contains(string(got), "search lan") || strings.Contains(string(got), "127.0.0.53") {
		t.Fatalf("resolv.conf: %s %v", got, err)
	}
	if res, err := UseLocalResolver.Call(ctx, a, LocalResolverInput{Enable: true}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("doing it again: %+v %v", res, err)
	}
	if res, err := UseLocalResolver.Call(ctx, a, LocalResolverInput{Enable: false}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("putting it back: %+v %v", res, err)
	}
	info, err := files.Stat(ctx, ResolvConf)
	if err != nil || !info.IsSymlink() || info.Target != "../run/systemd/resolve/stub-resolv.conf" {
		t.Errorf("the link wasn't put back: %+v %v", info, err)
	}
	if _, err := files.Stat(ctx, ResolvConfSaved); err == nil {
		t.Error("the saved settings stay")
	}

	// A link written as an absolute path gives its fallbacks the same, and
	// what it replaced is kept where only the agent reaches.
	if err := files.Remove(ctx, ResolvConf); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, stub, ResolvConf); err != nil {
		t.Fatal(err)
	}
	if _, err := UseLocalResolver.Call(ctx, a, LocalResolverInput{Enable: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := files.ReadFile(ctx, ResolvConf, 0); !strings.Contains(string(got), "search lan") {
		t.Errorf("the fallbacks of an absolute link: %s", got)
	}
	if !strings.HasPrefix(ResolvConfSaved, system.AgentStateDir+"/") {
		t.Errorf("the settings are kept at %s, which the panel reaches", ResolvConfSaved)
	}
	if saved, err := files.ReadFile(ctx, ResolvConfSaved, 0); err != nil || string(saved) != savedLink+stub+"\n" {
		t.Errorf("what was kept: %q %v", saved, err)
	}
	if _, err := UseLocalResolver.Call(ctx, a, LocalResolverInput{Enable: false}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if info, err := files.Stat(ctx, ResolvConf); err != nil || info.Target != stub {
		t.Errorf("the absolute link wasn't put back: %+v %v", info, err)
	}

	// With the resolver stopped, the server isn't pointed at it.
	if err := m.Backend().Units.Stop(ctx, unboundUnit); err != nil {
		t.Fatal(err)
	}
	if res, err := UseLocalResolver.Call(ctx, a, LocalResolverInput{Enable: true}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("pointing the server at a stopped resolver: %+v %v", res, err)
	}
}

// Unbound's check refuses every configuration while the root zone's key
// isn't where Unbound keeps it, so a server that had Unbound before it had
// the key gets it with the next configuration.
func TestTheResolverGetsTheRootZonesKey(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Packages: []string{"unbound"}})
	a, b := agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler)), m.Backend()
	_, err := ApplyResolverConfig.Call(ctx, a, ResolverConfigInput{}, agent.CallOptions{})
	if !ErrConfigRefused.Is(err) || !strings.Contains(err.Error(), unboundKey) {
		t.Fatalf("a configuration without the key: %v", err)
	}
	if _, err := b.Files.Stat(ctx, UnboundConfigFile); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the refused configuration stays: %v", err)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "dns-root-data"}); err != nil {
		t.Fatal(err)
	}
	if res, err := ApplyResolverConfig.Call(ctx, a, ResolverConfigInput{}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("once the package with the key is there: %+v %v", res, err)
	}
	want, _ := b.Files.ReadFile(ctx, rootKey, 0)
	got, err := b.Files.ReadFile(ctx, unboundKey, 0)
	if err != nil || len(got) == 0 || string(got) != string(want) {
		t.Errorf("Unbound's key is %q, not %q: %v", got, want, err)
	}
	// Unbound writes the keys that follow it there itself.
	if info, err := b.Files.Stat(ctx, unboundKey); err != nil || info.Owner != unboundUser || info.Group != unboundUser {
		t.Errorf("the key is %+v, %v", info, err)
	}
	if err := b.Files.WriteFile(ctx, unboundKey, []byte("the next key\n"), 0o644, system.Owner{User: unboundUser, Group: unboundUser}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyResolverConfig.Call(ctx, a, ResolverConfigInput{Config: ResolverConfig{Forwarders: []string{"203.0.113.53"}}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Files.ReadFile(ctx, unboundKey, 0); string(got) != "the next key\n" {
		t.Errorf("another configuration put the old key back: %q", got)
	}
}

func TestServicesStartAndStopWhenThere(t *testing.T) {
	ctx := context.Background()
	bare := agent.NewLocal(sim.New(sim.Options{}).Backend(), slog.New(slog.DiscardHandler))
	in := StopServicesInput{Units: []string{knotUnit, unboundUnit}}
	for _, op := range []*agent.Op[StopServicesInput, agent.Result]{StopServices, StartServices} {
		if res, err := op.Call(ctx, bare, in, agent.CallOptions{}); err != nil || res.Changed {
			t.Errorf("%s without the software: %+v %v", op.Name(), res, err)
		}
	}
	m, a := installed(t)
	if res, err := StopServices.Call(ctx, a, in, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("stopping: %+v %v", res, err)
	}
	if st, _ := m.Backend().Units.Status(ctx, knotUnit); st.Active() || st.UnitFileState == "enabled" {
		t.Errorf("knot is %+v", st)
	}
	if _, err := ZoneControl.Call(ctx, a, ZoneControlInput{Zone: "example.com", Action: ControlSign}, agent.CallOptions{}); !ErrKnotStopped.Is(err) {
		t.Errorf("signing with Knot DNS stopped: %v", err)
	}
	if res, err := StartServices.Call(ctx, a, in, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("starting: %+v %v", res, err)
	}
	if _, err := StopServices.Call(ctx, a, StopServicesInput{Units: []string{"ssh.service"}}, agent.CallOptions{}); err == nil {
		t.Error("another service was stopped")
	}
}

func TestOperationInputsAreChecked(t *testing.T) {
	for name, in := range map[string]agent.Input{
		"a zone with a slash":       ZoneInput{Zone: "../etc"},
		"a challenge elsewhere":     ChallengeInput{Zone: "example.com", Name: "www", Value: "abc"},
		"a challenge with a quote":  ChallengeInput{Zone: "example.com", Name: "_acme-challenge", Value: `a" "b`},
		"a backup outside the root": BackupInput{Zone: "example.com", Dir: "/etc"},
		"a backup that climbs":      BackupInput{Zone: "example.com", Dir: "/var/lib/racksail/../../etc"},
		"a backup at the root":      BackupInput{Zone: "example.com", Dir: "/var/lib/racksail"},
		"an unknown control":        ZoneControlInput{Zone: "example.com", Action: "purge"},
		"a zone file with a NUL":    PublishZoneInput{Zone: "example.com", Content: "a\x00b"},
		"a zone file that includes": PublishZoneInput{Zone: "example.com", Content: "$ORIGIN example.com.\n$INCLUDE /etc/shadow\n"},
		"an include after blanks":   PublishZoneInput{Zone: "example.com", Content: "@ 3600 IN A 192.0.2.1\n \t$include /etc/shadow example.com.\n"},
		"a generated range":         PublishZoneInput{Zone: "example.com", Content: "$GENERATE 1-255 host$ A 192.0.2.$\n"},
		"a resolver's bad stub":     ResolverConfigInput{Config: ResolverConfig{Stubs: []string{"x"}}},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	if err := (BackupInput{Zone: "example.com", Dir: "/srv/racksail/backups/run1"}).Validate(); err != nil {
		t.Error(err)
	}
	if err := (PublishZoneInput{Zone: "example.com", Content: string(smallZone())}).Validate(); err != nil {
		t.Errorf("a zone file Racksail writes was refused: %v", err)
	}
}

func TestZoneHooksLeaveOnlyValidRecords(t *testing.T) {
	ctx := context.Background()
	doc := func(records ...FileRecord) map[string]any {
		m, err := toMap(zoneDoc{TTL: 3600, Records: records})
		if err != nil {
			t.Fatal(err)
		}
		m["zone"] = "example.com"
		return m
	}
	for name, r := range map[string]FileRecord{
		"a comment that ends its line":   {Name: "www", Type: TypeA, Value: "192.0.2.1", Comment: "x\n$INCLUDE /etc/shadow"},
		"an ALIAS to an address of text": {Name: Apex, Type: TypeALIAS, Value: "example.net", Addresses: []string{"192.0.2.1\n$INCLUDE /etc/shadow"}},
		"an ALIAS to a bad name":         {Name: Apex, Type: TypeALIAS, Value: "example.net\n$INCLUDE /etc/shadow"},
		"addresses on an A record":       {Name: "www", Type: TypeA, Value: "192.0.2.1", Addresses: []string{"192.0.2.2"}},
		"a name with a line break":       {Name: "www\n$INCLUDE", Type: TypeA, Value: "192.0.2.1"},
		"a type zones don't hold":        {Name: "www", Type: "SOA", Value: "a b 1 2 3 4 5"},
	} {
		if err := checkZoneDoc(ctx, doc(r)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	ok := doc(FileRecord{Name: Apex, Type: TypeALIAS, Value: "example.net", Addresses: []string{"192.0.2.1", "2001:db8::1"}, Comment: "kept by the site"})
	if err := checkZoneDoc(ctx, ok); err != nil {
		t.Errorf("a valid ALIAS was refused: %v", err)
	}
}

func timeAt(sec int64) time.Time { return time.Unix(sec, 0) }

func TestKeyListsAndStats(t *testing.T) {
	keys := parseKeyList("ab12 ksk=yes zsk=no tag=40001 algorithm=13 size=256 public-only=no pre-active=0 publish=1000 ready=0 active=1000 retire-active=0 retire=0 post-active=0 revoke=0 remove=0\n"+
		"cd34 ksk=yes zsk=no tag=40002 algorithm=13 size=256 publish=2000 ready=2000 active=0 retire=0 remove=0\n"+
		"ef56 ksk=no zsk=yes tag=40003 algorithm=13 size=256 publish=1000 active=1000 retire=1500 remove=0\n"+
		"0000 ksk=no zsk=yes tag=40004 algorithm=13 size=256 publish=1000 active=1000 retire=1500 remove=1600\n", timeAt(3000))
	var got []string
	for _, k := range keys {
		got = append(got, k.State)
	}
	if strings.Join(got, ",") != "active,ready,retiring" {
		t.Errorf("states: %v", got)
	}
	ds := parseDS("example.com. DS 40001 13 2 2a3f4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f70819\nnonsense\n")
	if len(ds) != 1 || ds[0] != "40001 13 2 2A3F4C5D6E7F8091A2B3C4D5E6F708192A3B4C5D6E7F8091A2B3C4D5E6F70819" {
		t.Errorf("DS: %v", ds)
	}
	stats := parseStats("server.zone-count = 2\nmod-stats.request-protocol[udp4] = 10\nnot a counter\n")
	if stats["server.zone-count"] != 2 || stats["mod-stats.request-protocol[udp4]"] != 10 || len(stats) != 2 {
		t.Errorf("stats: %v", stats)
	}
}

// A simulated server kept between runs of racksail dev signs its zones with
// the keys it had, as Knot DNS keeps them in its storage, and forgets them
// once the package is purged.
func TestSimulatedKnotKeepsItsKeys(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	open := func() (*sim.Machine, *agent.Local) {
		m, err := sim.Open(dir, sim.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return m, agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler))
	}
	signed := simpleConfig("example.com")
	signed.Policies = []KnotPolicy{{ID: "p", Algorithm: "ecdsap256sha256", KSKLifetime: "0", ZSKLifetime: "90d"}}
	signed.Zones[0].Policy = "p"
	serve := func(m *sim.Machine, a *agent.Local) []string {
		t.Helper()
		if err := m.Backend().Packages.Install(ctx, system.PackageRequest{Name: "knot"}, system.PackageRequest{Name: "knot-dnssecutils"}); err != nil {
			t.Fatal(err)
		}
		if _, err := PublishZone.Call(ctx, a, PublishZoneInput{Zone: "example.com", Content: string(smallZone())}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: signed}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		keys, err := ZoneKeys.Call(ctx, a, ZoneKeysInput{Zone: "example.com"}, agent.CallOptions{})
		if err != nil || len(keys.DS) != 1 {
			t.Fatalf("the zone's keys: %+v %v", keys, err)
		}
		return keys.DS
	}
	m, a := open()
	first := serve(m, a)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	m, a = open()
	defer m.Close()
	keys, err := ZoneKeys.Call(ctx, a, ZoneKeysInput{Zone: "example.com"}, agent.CallOptions{})
	if err != nil || !slices.Equal(keys.DS, first) {
		t.Fatalf("after a restart the DS records are %v, not %v: %v", keys.DS, first, err)
	}
	if err := m.Backend().Packages.Remove(ctx, true, "knot"); err != nil {
		t.Fatal(err)
	}
	if again := serve(m, a); slices.Equal(again, first) {
		t.Error("a purged Knot DNS kept its keys")
	}
}

// A restart of Knot DNS, as a change of where it answers takes, loads every
// zone's file again; the challenge records the agent added come back.
func TestChallengesOutliveARestart(t *testing.T) {
	ctx := context.Background()
	m, a := installed(t)
	if _, err := PublishZone.Call(ctx, a, PublishZoneInput{Zone: "example.com", Content: string(smallZone())}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: simpleConfig("example.com")}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	challenge := ChallengeInput{Zone: "example.com", Name: "_acme-challenge", Value: "digest-1"}
	if _, err := PresentChallenge.Call(ctx, a, challenge, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	served := func() bool {
		out, err := m.Backend().Exec.Run(ctx, knotcCommand("zone-read", "example.com", "_acme-challenge.example.com.", "TXT"))
		return err == nil && strings.Contains(string(out.Stdout), `"digest-1"`)
	}
	if !served() {
		t.Fatal("the challenge isn't served")
	}
	moved := simpleConfig("example.com")
	moved.Listen = []string{"203.0.113.11@53"}
	res, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: moved}, agent.CallOptions{})
	if err != nil || !slices.ContainsFunc(res.Effects, func(e system.Effect) bool { return e.Action == "restart" }) {
		t.Fatalf("moving Knot DNS: %+v %v", res, err)
	}
	if !served() {
		t.Error("the restart dropped the challenge")
	}

	// Once taken away it stays away, and nothing is kept for it.
	challenge.Remove = true
	if _, err := PresentChallenge.Call(ctx, a, challenge, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: simpleConfig("example.com")}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if served() {
		t.Error("a challenge taken away came back")
	}
	if _, err := m.Backend().Files.Stat(ctx, challengesDir); err == nil {
		t.Error("the kept challenges stay behind")
	}
}

// Challenges of one zone come at once, as a certificate for a name and its
// wildcard needs two, and while the zone's file loads again: each takes
// its turn at Knot DNS's one transaction of the zone, and every one of them
// is served and kept for the next load.
func TestChallengesOfOneZoneTakeTurns(t *testing.T) {
	ctx := context.Background()
	m, a := installed(t)
	if _, err := PublishZone.Call(ctx, a, PublishZoneInput{Zone: "example.com", Content: string(smallZone())}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: simpleConfig("example.com")}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	const challenges = 8
	var wg sync.WaitGroup
	errs := make(chan error, challenges+3)
	for i := range challenges {
		wg.Go(func() {
			_, err := PresentChallenge.Call(ctx, a, ChallengeInput{Zone: "example.com", Name: "_acme-challenge", Value: fmt.Sprintf("digest-%d", i)}, agent.CallOptions{})
			errs <- err
		})
	}
	wg.Go(func() {
		for i := range 3 {
			content := strings.Replace(string(smallZone()), "203.0.113.10", fmt.Sprintf("203.0.113.%d", 20+i), 1)
			_, err := PublishZone.Call(ctx, a, PublishZoneInput{Zone: "example.com", Content: content}, agent.CallOptions{})
			errs <- err
		}
	})
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	out, err := m.Backend().Exec.Run(ctx, knotcCommand("zone-read", "example.com", "_acme-challenge.example.com.", "TXT"))
	if err != nil {
		t.Fatal(err)
	}
	kept, _, err := readChallenges(ctx, &agent.Env{System: m.Backend()}, "example.com")
	if err != nil || len(kept) != challenges {
		t.Errorf("%d challenges kept: %v", len(kept), err)
	}
	for i := range challenges {
		if !strings.Contains(string(out.Stdout), fmt.Sprintf(`"digest-%d"`, i)) {
			t.Errorf("challenge %d isn't served:\n%s", i, out.Stdout)
		}
	}
	if n := zoneLocks.held(); n != 0 {
		t.Errorf("%d zones' locks stay behind", n)
	}
}

// As DNS is turned off, Knot DNS hands over the keys of the zones it can;
// one it doesn't serve doesn't keep DNS from turning off. Once it runs
// again it loads what restores left meanwhile, drops what it can't load
// anywhere, and the copies it held go.
func TestZoneKeysHeldWhileStopped(t *testing.T) {
	ctx := context.Background()
	m, a := installed(t)
	b := m.Backend()
	if _, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: simpleConfig("example.com")}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, knotUnit); err != nil {
		t.Fatal(err)
	}
	preview, err := HoldZoneKeys.Call(ctx, a, HoldKeysInput{Zones: []string{"example.com", "gone.example"}}, agent.CallOptions{Check: true})
	if err != nil || !preview.Changed {
		t.Fatalf("a preview: %+v %v", preview, err)
	}
	if _, err := b.Files.Stat(ctx, keysDir); err == nil {
		t.Fatal("a preview held keys")
	}
	res, err := HoldZoneKeys.Call(ctx, a, HoldKeysInput{Zones: []string{"example.com", "gone.example"}}, agent.CallOptions{})
	if err != nil || len(res.Effects) != 1 || res.Effects[0].Target != keysPath(keysHeld, "example.com") {
		t.Fatalf("holding the keys: %+v %v", res, err)
	}
	if info, err := b.Files.Stat(ctx, keysPath(keysHeld, "example.com")+"/keys.json"); err != nil || info.Owner != knotUser {
		t.Fatalf("the held keys: %+v %v", info, err)
	}
	if _, err := b.Files.Stat(ctx, keysPath(keysHeld, "gone.example")); err == nil {
		t.Error("a zone Knot DNS doesn't serve has keys held")
	}

	// Stopped, it holds nothing more and keeps what it held.
	if err := b.Units.Stop(ctx, knotUnit); err != nil {
		t.Fatal(err)
	}
	if res, err := HoldZoneKeys.Call(ctx, a, HoldKeysInput{Zones: []string{"example.com"}}, agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("holding while stopped: %+v %v", res, err)
	}
	if _, err := b.Files.Stat(ctx, keysPath(keysHeld, "example.com")); err != nil {
		t.Fatalf("the held keys went: %v", err)
	}

	// A restore left a zone's keys and those of one it no longer serves.
	for _, zone := range []string{"example.com", "gone.example"} {
		dir := keysPath(keysPending, zone)
		for _, p := range []string{keysDir + "/" + keysPending, dir} {
			if _, err := b.Files.Stat(ctx, p); err == nil {
				continue
			}
			if err := b.Files.Mkdir(ctx, p, 0o700, knotOwned); err != nil {
				t.Fatal(err)
			}
		}
		data := readMachineFile(t, m, keysPath(keysHeld, "example.com")+"/keys.json")
		if err := b.Files.WriteFile(ctx, dir+"/keys.json", data, 0o600, knotOwned); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ReleaseZoneKeys.Call(ctx, a, agent.Empty{}, agent.CallOptions{}); err == nil {
		t.Error("restored keys were loaded while Knot DNS is stopped")
	}
	if err := b.Units.Start(ctx, knotUnit); err != nil {
		t.Fatal(err)
	}
	if res, err := ReleaseZoneKeys.Call(ctx, a, agent.Empty{}, agent.CallOptions{}); err != nil || len(res.Effects) != 3 {
		t.Fatalf("loading the restored keys: %+v %v", res, err)
	}
	for _, part := range []string{keysHeld, keysPending} {
		if _, err := b.Files.Stat(ctx, keysDir+"/"+part); err == nil {
			t.Errorf("%s stays once Knot DNS runs again", part)
		}
	}
	if res, err := ReleaseZoneKeys.Call(ctx, a, agent.Empty{}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("with nothing left to load: %+v %v", res, err)
	}

	// A restore while it runs takes the place of one it hasn't loaded.
	stale := keysPath(keysPending, "example.com")
	for _, p := range []string{keysDir + "/" + keysPending, stale, "/var/lib/racksail", "/var/lib/racksail/backup"} {
		owner := knotOwned
		if strings.HasPrefix(p, "/var/lib/racksail") {
			owner = system.Owner{}
		}
		if err := b.Files.Mkdir(ctx, p, 0o700, owner); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	in := BackupInput{Zone: "example.com", Dir: "/var/lib/racksail/backup"}
	if _, err := BackupZone.Call(ctx, a, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreZone.Call(ctx, a, in, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Files.Stat(ctx, stale); err == nil {
		t.Error("an older restore Knot DNS hadn't loaded stays to be loaded later")
	}
}

func readMachineFile(t *testing.T, m *sim.Machine, path string) []byte {
	t.Helper()
	data, err := m.Backend().Files.ReadFile(context.Background(), path, 0)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A zone's backup is written as root through the backup root's view, so a
// link planted in a backup directory's place can't reach anywhere else.
func TestZoneBackupsFollowNoLinks(t *testing.T) {
	ctx := context.Background()
	m, a := installed(t)
	b := m.Backend()
	if _, err := ApplyServerConfig.Call(ctx, a, ServerConfigInput{Config: simpleConfig("example.com")}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, knotUnit); err != nil {
		t.Fatal(err)
	}
	mkdirs := func(dirs ...string) {
		for _, dir := range dirs {
			if _, err := b.Files.Stat(ctx, dir); err == nil {
				continue
			}
			if err := b.Files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	mkdirs("/var/lib/racksail", "/var/lib/racksail/secrets", "/srv/racksail", "/srv/racksail/backups", "/srv/racksail/backups/run1")
	in := BackupInput{Zone: "example.com", Dir: "/srv/racksail/backups/run1"}
	if _, err := BackupZone.Call(ctx, a, in, agent.CallOptions{}); err != nil {
		t.Fatalf("a backup: %v", err)
	}
	if _, err := RestoreZone.Call(ctx, a, in, agent.CallOptions{}); err != nil {
		t.Fatalf("a restore: %v", err)
	}

	if err := b.Files.Symlink(ctx, "/etc", "/var/lib/racksail/secrets/x"); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Symlink(ctx, "/etc/knot", "/srv/racksail/backups/run1/knot2"); err != nil {
		t.Fatal(err)
	}
	mkdirs("/srv/racksail/backups/run2", "/srv/racksail/backups/run2/knot")
	if err := b.Files.Symlink(ctx, "/etc/knot", "/srv/racksail/backups/run2/knot/example.com"); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]BackupInput{
		"a backup directory that is a link": {Zone: "knot.conf", Dir: "/var/lib/racksail/secrets/x"},
		"a backup below a link":             {Zone: "knot.conf", Dir: "/var/lib/racksail/secrets/x/knot"},
		"a zone's backup that is a link":    {Zone: "example.com", Dir: "/srv/racksail/backups/run2"},
		"a backup through a link to /etc":   {Zone: "example.com", Dir: "/srv/racksail/backups/run1/knot2"},
	} {
		if _, err := BackupZone.Call(ctx, a, in, agent.CallOptions{}); err == nil {
			t.Errorf("%s was backed up to", name)
		}
		if _, err := RestoreZone.Call(ctx, a, in, agent.CallOptions{}); err == nil {
			t.Errorf("%s was restored from", name)
		}
	}
	if _, err := b.Files.Stat(ctx, KnotConfigFile); err != nil {
		t.Errorf("knot.conf: %v", err)
	}
	if _, err := b.Files.Stat(ctx, "/etc/knot/knot"); err == nil {
		t.Error("a backup made a directory below /etc")
	}
}
