package home

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// machine is a simulated server with an agent of its own, for the module's
// operations alone.
type machine struct {
	m *sim.Machine
	c agent.Client
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	m := sim.New(sim.Options{})
	return &machine{m: m, c: agent.NewLocal(m.Backend(), slog.New(slog.NewTextHandler(io.Discard, nil)))}
}

// step runs one step, in check mode when check is set.
func (mc *machine) step(t *testing.T, check bool, s agent.Step) agent.StepResult {
	t.Helper()
	res, err := agent.Execute(context.Background(), mc.c, []agent.Step{s}, agent.CallOptions{Check: check}, nil)
	if err != nil {
		t.Fatalf("%s: %v", s.Op, err)
	}
	return res[0]
}

func (mc *machine) install(t *testing.T, pkgs ...string) {
	t.Helper()
	var reqs []system.PackageRequest
	for _, p := range pkgs {
		reqs = append(reqs, system.PackageRequest{Name: p})
	}
	mc.step(t, false, agent.InstallPackages.Step(agent.InstallPackagesInput{Packages: reqs}))
}

func (mc *machine) read(t *testing.T, path string) string {
	t.Helper()
	data, err := mc.m.Backend().Files.ReadFile(context.Background(), path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func changed(r agent.StepResult) bool { return r.Result != nil && r.Result.Changed }

// NUT's configuration is written for root and NUT's group only, since it
// holds passwords, the services follow it, and writing it again changes
// nothing.
func TestConfigureNUT(t *testing.T) {
	mc := newMachine(t)
	mc.install(t, "nut")
	c := rackUPS()
	c.Password = "local-secret"
	if r := mc.step(t, true, ConfigureNUT.Step(NUTInput{Config: c})); !changed(r) {
		t.Error("the preview of a new configuration changes nothing")
	}
	if _, err := mc.m.Backend().Files.Stat(context.Background(), nutDir+"/"+upsdUsers); err == nil {
		t.Fatal("the preview wrote upsd.users")
	}
	if r := mc.step(t, false, ConfigureNUT.Step(NUTInput{Config: c})); !changed(r) {
		t.Fatal("configuring NUT changed nothing")
	}
	for _, name := range []string{nutConf, upsConf, upsdConf, upsdUsers, upsmonConf, upsschedConf} {
		info, err := mc.m.Backend().Files.Stat(context.Background(), nutDir+"/"+name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Perm() != 0o640 || info.Owner != "root" || info.Group != nutGroup {
			t.Errorf("%s is %v %s:%s", name, info.Perm(), info.Owner, info.Group)
		}
	}
	if users := mc.read(t, nutDir+"/"+upsdUsers); !strings.Contains(users, `password = "local-secret"`) {
		t.Errorf("upsd.users:\n%s", users)
	}
	spool, err := mc.m.Backend().Files.Stat(context.Background(), nutSpoolDir)
	if err != nil || spool.Perm() != 0o770 || spool.Group != nutGroup {
		t.Errorf("the spool is %+v, %v", spool, err)
	}
	for _, unit := range []string{nutServerUnit, nutMonitorUnit} {
		st, err := mc.m.Backend().Units.Status(context.Background(), unit)
		if err != nil || !st.Active() || st.UnitFileState != "enabled" {
			t.Errorf("%s is %+v, %v", unit, st, err)
		}
	}
	if r := mc.step(t, false, ConfigureNUT.Step(NUTInput{Config: c})); changed(r) {
		t.Errorf("configuring NUT again changed %+v", r.Result.Effects)
	}

	// Watching only another machine's UPS stops the local server.
	client := NUTConfig{Remote: []RemoteUPS{{Name: "nas", RemoteName: "ups", Host: "192.168.1.5", User: "monuser", Password: "secret", Powers: true}}, Password: "local-secret"}
	mc.step(t, false, ConfigureNUT.Step(NUTInput{Config: client}))
	if st, _ := mc.m.Backend().Units.Status(context.Background(), nutServerUnit); st.Active() {
		t.Error("upsd runs for a netclient")
	}
	if conf := mc.read(t, nutDir+"/"+nutConf); !strings.Contains(conf, "MODE=netclient") {
		t.Errorf("nut.conf:\n%s", conf)
	}

	// With no UPS left NUT stops and its configuration goes.
	mc.step(t, false, RemoveNUT.Step(NoInput{}))
	for _, unit := range []string{nutServerUnit, nutMonitorUnit} {
		if st, _ := mc.m.Backend().Units.Status(context.Background(), unit); st.Active() || st.UnitFileState == "enabled" {
			t.Errorf("%s is still %s and %s", unit, st.ActiveState, st.UnitFileState)
		}
	}
	if _, err := mc.m.Backend().Files.Stat(context.Background(), nutDir+"/"+upsdUsers); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("upsd.users stayed: %v", err)
	}
	if conf := mc.read(t, nutDir+"/"+nutConf); !strings.Contains(conf, "MODE=none") {
		t.Errorf("nut.conf:\n%s", conf)
	}
	if r := mc.step(t, false, RemoveNUT.Step(NoInput{})); changed(r) {
		t.Errorf("removing NUT again changed %+v", r.Result.Effects)
	}
	if err := (NUTInput{}).Validate(); err == nil {
		t.Error("an empty configuration passed")
	}
}

// On a server install.sh set up, the racksail binary is in /usr/local/bin,
// and upssched hands events to it there; with no binary anywhere, nothing
// is written that would hand them to nothing.
func TestConfigureNUTFindsRacksail(t *testing.T) {
	ctx := context.Background()
	mc := newMachine(t)
	mc.install(t, "nut")
	files := mc.m.Backend().Files
	for _, dir := range []string{"/usr/local", "/usr/local/bin"} {
		if _, err := files.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := files.Rename(ctx, "/usr/bin/racksail", "/usr/local/bin/racksail"); err != nil {
		t.Fatal(err)
	}
	mc.step(t, false, ConfigureNUT.Step(NUTInput{Config: rackUPS()}))
	if sched := mc.read(t, nutDir+"/"+upsschedConf); !strings.Contains(sched, `CMDSCRIPT "/usr/local/bin/racksail ups-event"`) {
		t.Errorf("upssched.conf:\n%s", sched)
	}

	if err := files.Remove(ctx, "/usr/local/bin/racksail"); err != nil {
		t.Fatal(err)
	}
	c := rackUPS()
	c.Password = "changed"
	_, err := agent.Execute(ctx, mc.c, []agent.Step{ConfigureNUT.Step(NUTInput{Config: c})}, agent.CallOptions{}, nil)
	if !errors.Is(err, system.ErrNotFound) {
		t.Errorf("configuring NUT without the racksail binary: %v", err)
	}
	if users := mc.read(t, nutDir+"/"+upsdUsers); strings.Contains(users, "changed") {
		t.Errorf("upsd.users was written without the racksail binary:\n%s", users)
	}
}

// upsc reads a UPS's status, and a UPS NUT doesn't know is reported as
// unreachable rather than as a failure.
func TestReadUPS(t *testing.T) {
	mc := newMachine(t)
	res := mc.step(t, false, ReadUPS.Step(UPSTargetInput{Target: "rack@localhost"}))
	var reading UPSReading
	_ = json.Unmarshal(res.Output, &reading)
	if reading.Reachable || !strings.Contains(reading.Error, "isn't installed") {
		t.Errorf("before NUT is installed: %+v", reading)
	}
	mc.install(t, "nut")
	mc.step(t, false, ConfigureNUT.Step(NUTInput{Config: rackUPS()}))
	res = mc.step(t, false, ReadUPS.Step(UPSTargetInput{Target: "rack@localhost"}))
	_ = json.Unmarshal(res.Output, &reading)
	if !reading.Reachable || reading.Status.OnBattery() || reading.Status.BatteryCharge == nil || *reading.Status.BatteryCharge != 100 {
		t.Errorf("reading = %+v", reading)
	}
	res = mc.step(t, false, ReadUPS.Step(UPSTargetInput{Target: "other@localhost"}))
	reading = UPSReading{}
	_ = json.Unmarshal(res.Output, &reading)
	if reading.Reachable || reading.Error == "" {
		t.Errorf("a UPS NUT doesn't know: %+v", reading)
	}
	for _, bad := range []string{"rack", "rack@", "-o@localhost", "rack@host;reboot", "rack@[fd00::1"} {
		if err := (UPSTargetInput{Target: bad}).Validate(); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
	if err := (UPSTargetInput{Target: "ups@[fd00::10]:3493"}).Validate(); err != nil {
		t.Errorf("an IPv6 NUT server: %v", err)
	}
}

// Events racksail ups-event leaves are taken once, oldest first, and what
// isn't an event is cleared away.
func TestTakeUPSEvents(t *testing.T) {
	mc := newMachine(t)
	mc.install(t, "nut")
	mc.step(t, false, ConfigureNUT.Step(NUTInput{Config: rackUPS()}))
	files := mc.m.Backend().Files
	ctx := context.Background()
	at := time.Date(2026, 10, 1, 3, 4, 5, 0, time.UTC)
	for i, ev := range []UPSEvent{{UPS: "rack", Event: "online", Time: at.Add(time.Minute)}, {UPS: "rack", Event: "onbatt", Time: at}} {
		raw, _ := json.Marshal(ev)
		name := nutSpoolDir + "/" + []string{"200-1.json", "100-1.json"}[i]
		if err := files.WriteFile(ctx, name, raw, 0o640, system.Owner{Group: nutGroup}); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, nutSpoolDir+"/garbage.txt", []byte("x"), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, nutSpoolDir+"/300-1.json", []byte(`{"ups":"Rack!","event":"x"}`), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	res := mc.step(t, false, TakeUPSEvents.Step(NoInput{}))
	var got UPSEvents
	if err := json.Unmarshal(res.Output, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Events) != 2 || got.Events[0].Event != "onbatt" || got.Events[1].Event != "online" {
		t.Errorf("events = %+v", got.Events)
	}
	entries, _ := files.ReadDir(ctx, nutSpoolDir)
	if len(entries) != 0 {
		t.Errorf("the spool kept %d files", len(entries))
	}
	res = mc.step(t, false, TakeUPSEvents.Step(NoInput{}))
	_ = json.Unmarshal(res.Output, &got)
	if len(got.Events) != 0 {
		t.Errorf("events were taken twice: %+v", got.Events)
	}
}

// Forcing the shutdown runs upsmon -c fsd, and only while upsmon runs.
func TestForceShutdown(t *testing.T) {
	mc := newMachine(t)
	if _, err := agent.Execute(context.Background(), mc.c, []agent.Step{ForceShutdown.Step(NoInput{})}, agent.CallOptions{}, nil); err == nil {
		t.Error("a shutdown was raised without upsmon")
	}
	mc.install(t, "nut")
	mc.step(t, false, ConfigureNUT.Step(NUTInput{Config: rackUPS()}))
	mc.m.ResetCalls()
	if r := mc.step(t, true, ForceShutdown.Step(NoInput{})); !changed(r) {
		t.Error("the preview of a shutdown changes nothing")
	}
	ran := func() bool {
		for _, c := range mc.m.Calls() {
			if c.Area == "exec" && c.Target == progUpsmon {
				return true
			}
		}
		return false
	}
	if ran() {
		t.Fatal("the preview raised the shutdown")
	}
	mc.step(t, false, ForceShutdown.Step(NoInput{}))
	if !ran() {
		t.Error("upsmon -c fsd didn't run")
	}
}

// The server's key is made once, on the server, and the interface follows
// its peers, which lose their keys when they go.
func TestWireGuardOperations(t *testing.T) {
	mc := newMachine(t)
	mc.install(t, "wireguard-tools")
	res := mc.step(t, true, EnsureWireGuardKey.Step(InterfaceInput{Interface: "wg0"}))
	var key KeyOutput
	_ = json.Unmarshal(res.Output, &key)
	if !key.Changed || key.PublicKey != "" {
		t.Errorf("the preview of a new key: %+v", key)
	}
	res = mc.step(t, false, EnsureWireGuardKey.Step(InterfaceInput{Interface: "wg0"}))
	_ = json.Unmarshal(res.Output, &key)
	if !key.Changed || key.PublicKey == "" {
		t.Fatalf("making the key: %+v", key)
	}
	info, err := mc.m.Backend().Files.Stat(context.Background(), ServerKeyPath("wg0"))
	if err != nil || info.Perm() != 0o640 || info.Group != networkdGroup {
		t.Errorf("the key file is %+v, %v", info, err)
	}
	again := KeyOutput{}
	res = mc.step(t, false, EnsureWireGuardKey.Step(InterfaceInput{Interface: "wg0"}))
	_ = json.Unmarshal(res.Output, &again)
	if again.Changed || again.PublicKey != key.PublicKey {
		t.Errorf("asking again made another key: %+v", again)
	}

	srv := homeServer(t)
	if r := mc.step(t, false, ConfigureWireGuard.Step(WireGuardInput{Server: srv})); !changed(r) {
		t.Fatal("setting the interface up changed nothing")
	}
	if !strings.Contains(mc.read(t, system.NetworkdDir+"/"+srv.NetdevName()), "PrivateKeyFile="+ServerKeyPath("wg0")) {
		t.Error("the netdev doesn't name the key's file")
	}
	psk, err := mc.m.Backend().Files.Stat(context.Background(), PresharedKeyPath("wg0", "vpnpeer_phone"))
	if err != nil || psk.Perm() != 0o640 || psk.Group != networkdGroup {
		t.Errorf("the preshared key's file is %+v, %v", psk, err)
	}
	if r := mc.step(t, false, ConfigureWireGuard.Step(WireGuardInput{Server: srv})); changed(r) {
		t.Errorf("setting the interface up again changed %+v", r.Result.Effects)
	}
	res = mc.step(t, false, ReadWireGuard.Step(InterfaceInput{Interface: "wg0"}))
	var state WireGuardState
	_ = json.Unmarshal(res.Output, &state)
	if !state.Up || state.PublicKey != key.PublicKey || len(state.Peers) != 2 {
		t.Errorf("wg says %+v", state)
	}
	if strings.Contains(string(res.Output), mc.read(t, ServerKeyPath("wg0"))[:20]) {
		t.Error("reading the interface answered with its private key")
	}

	// A peer that goes loses its preshared key, and the interface is made
	// again with the peers left.
	srv.Peers = srv.Peers[1:]
	mc.m.ResetCalls()
	mc.step(t, false, ConfigureWireGuard.Step(WireGuardInput{Server: srv}))
	if _, err := mc.m.Backend().Files.Stat(context.Background(), PresharedKeyPath("wg0", "vpnpeer_phone")); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the gone peer's key stayed: %v", err)
	}
	deleted := false
	for _, c := range mc.m.Calls() {
		deleted = deleted || c.Area == "exec" && c.Target == progNetworkctl
	}
	if !deleted {
		t.Error("networkd wasn't asked to take the change")
	}

	mc.step(t, false, RemoveWireGuard.Step(InterfaceInput{Interface: "wg0"}))
	for _, p := range []string{ServerKeyPath("wg0"), peerKeyDir("wg0"), system.NetworkdDir + "/" + srv.NetdevName(), wireGuardDir, "/sys/class/net/wg0"} {
		if _, err := mc.m.Backend().Files.Stat(context.Background(), p); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s stayed: %v", p, err)
		}
	}
}

// The server's private key is the VPN's own: the agent's file operations
// can neither read it nor put another key in its place, while the VPN's
// operations still make it and set the interface up with it.
func TestWireGuardKeysStayFromFileOperations(t *testing.T) {
	ctx := context.Background()
	mc := newMachine(t)
	mc.install(t, "wireguard-tools")
	var key KeyOutput
	_ = json.Unmarshal(mc.step(t, false, EnsureWireGuardKey.Step(InterfaceInput{Interface: "wg0"})).Output, &key)
	srv := homeServer(t)
	mc.step(t, false, ConfigureWireGuard.Step(WireGuardInput{Server: srv}))
	private := mc.read(t, ServerKeyPath("wg0"))

	theirs, err := NewWireGuardPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]func() error{
		"reading the key": func() error {
			_, err := agent.ReadFile.Call(ctx, mc.c, agent.ReadFileInput{Path: ServerKeyPath("wg0")}, agent.CallOptions{})
			return err
		},
		"reading a peer's preshared key": func() error {
			_, err := agent.ReadFile.Call(ctx, mc.c, agent.ReadFileInput{Path: PresharedKeyPath("wg0", "vpnpeer_phone")}, agent.CallOptions{})
			return err
		},
		"listing the keys": func() error {
			_, err := agent.ListDir.Call(ctx, mc.c, agent.PathInput{Path: wireGuardDir}, agent.CallOptions{})
			return err
		},
		"downloading the key": func() error { return mc.c.(agent.Streamer).Download(ctx, ServerKeyPath("wg0"), io.Discard) },
		"replacing the key": func() error {
			_, err := agent.WriteFile.Call(ctx, mc.c, agent.WriteFileInput{Path: ServerKeyPath("wg0"), Content: []byte(theirs.String() + "\n"), Mode: 0o640, Owner: keyOwner}, agent.CallOptions{})
			return err
		},
		"removing the keys": func() error {
			_, err := agent.RemovePath.Call(ctx, mc.c, agent.RemovePathInput{Path: wireGuardDir, Recursive: true}, agent.CallOptions{})
			return err
		},
		"letting others move the keys aside": func() error {
			_, err := agent.EnsureDir.Call(ctx, mc.c, agent.EnsureDirInput{Path: system.ConfigDir, Mode: 0o777}, agent.CallOptions{})
			return err
		},
		"a link the panel reads the key through": func() error {
			_, err := agent.EnsureSymlink.Call(ctx, mc.c, agent.EnsureSymlinkInput{Path: system.StateDir + "/wg0.key", Target: ServerKeyPath("wg0")}, agent.CallOptions{})
			return err
		},
	}
	for name, try := range refused {
		if err := try(); !errors.Is(err, agent.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := mc.read(t, ServerKeyPath("wg0")); got != private {
		t.Errorf("the key changed to %q", got)
	}
	var again KeyOutput
	_ = json.Unmarshal(mc.step(t, false, EnsureWireGuardKey.Step(InterfaceInput{Interface: "wg0"})).Output, &again)
	if again.Changed || again.PublicKey != key.PublicKey {
		t.Errorf("the server's key is now %+v, was %+v", again, key)
	}
	srv.Peers = srv.Peers[1:]
	if r := mc.step(t, false, ConfigureWireGuard.Step(WireGuardInput{Server: srv})); !changed(r) {
		t.Error("the interface didn't take its peers' change")
	}
}

func TestParseWireGuardDump(t *testing.T) {
	k := fixedKey(t, 5).String()
	dump := "PRIV\t" + k + "\t51820\toff\n" +
		k + "\t(none)\t198.51.100.4:41641\t10.8.0.2/32,fd42:8::2/128\t1761000000\t1024\t2048\t25\n"
	st, err := ParseWireGuardDump([]byte(dump))
	if err != nil {
		t.Fatal(err)
	}
	if st.Port != 51820 || len(st.Peers) != 1 || st.Peers[0].Endpoint != "198.51.100.4:41641" ||
		st.Peers[0].LastHandshake.Unix() != 1761000000 || st.Peers[0].SentBytes != 2048 || len(st.Peers[0].AllowedIPs) != 2 {
		t.Errorf("parsed %+v", st)
	}
	for _, bad := range []string{"", "a\tb\n", "PRIV\tPUB\t1\toff\nnot-a-key\t(none)\t(none)\t(none)\t0\t0\t0\toff\n"} {
		if _, err := ParseWireGuardDump([]byte(bad)); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// A wake-up broadcasts the machine's magic packet on its network, and the
// simulated server keeps what was sent.
func TestSendWake(t *testing.T) {
	mc := newMachine(t)
	in := WakeInput{MAC: "52:54:00:aa:bb:cc", SecureOn: "11:22:33:44:55:66", Interface: "enp1s0", Broadcast: "203.0.113.255", Port: 9, Count: 2}
	res := mc.step(t, true, SendWake.Step(in))
	if len(mc.m.SentPackets()) != 0 {
		t.Fatal("the preview sent packets")
	}
	res = mc.step(t, false, SendWake.Step(in))
	var out WakeOutput
	_ = json.Unmarshal(res.Output, &out)
	sent := mc.m.SentPackets()
	if out.Sent != 2 || len(sent) != 2 {
		t.Fatalf("sent %d packets: %+v", len(sent), out)
	}
	want, _ := system.WakePacket{MAC: in.MAC, SecureOn: in.SecureOn}.Bytes()
	if string(sent[0].Payload) != string(want) || sent[0].Address != netip.MustParseAddr("203.0.113.255") || sent[0].Port != 9 || sent[0].Interface != "enp1s0" {
		t.Errorf("sent %+v", sent[0])
	}
	for _, bad := range []WakeInput{
		{MAC: "nope", Port: 9, Count: 1},
		{MAC: in.MAC, Port: 0, Count: 1},
		{MAC: in.MAC, Port: 9, Count: 9},
		{MAC: in.MAC, Port: 9, Count: 1, Broadcast: "127.0.0.1"},
		{MAC: in.MAC, Port: 9, Count: 1, Interface: "eth0 up"},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v passed", bad)
		}
	}
}

// Reading the sensors says lm-sensors is missing until it is installed.
func TestReadSensors(t *testing.T) {
	mc := newMachine(t)
	res := mc.step(t, false, ReadSensors.Step(NoInput{}))
	var got SensorReadings
	_ = json.Unmarshal(res.Output, &got)
	if got.Installed || len(got.Readings) != 0 {
		t.Errorf("before lm-sensors: %+v", got)
	}
	mc.install(t, "lm-sensors")
	res = mc.step(t, false, ReadSensors.Step(NoInput{}))
	_ = json.Unmarshal(res.Output, &got)
	if !got.Installed || len(got.Readings) < 5 {
		t.Fatalf("readings: %+v", got)
	}
	found := false
	for _, r := range got.Readings {
		found = found || r.Chip == "coretemp-isa-0000" && r.Label == "Package id 0" && r.Type == system.SensorTemperature && r.Value == 48
	}
	if !found {
		t.Errorf("no CPU package temperature in %+v", got.Readings)
	}
}

// The public address comes from an echo service, and the simulated server
// is reached at its own documentation addresses.
func TestLookupAddress(t *testing.T) {
	mc := newMachine(t)
	res := mc.step(t, false, LookupAddress.Step(AddressInput{Family: 4}))
	var got PublicAddress
	_ = json.Unmarshal(res.Output, &got)
	if got.Address != "203.0.113.10" || got.CarrierNAT {
		t.Errorf("IPv4: %+v", got)
	}
	mc.m.SetDownload(addressServices[4][0], []byte("100.80.1.2\n"))
	res = mc.step(t, false, LookupAddress.Step(AddressInput{Family: 4}))
	got = PublicAddress{}
	_ = json.Unmarshal(res.Output, &got)
	if !got.CarrierNAT || got.Address != "100.80.1.2" {
		t.Errorf("behind the carrier's NAT: %+v", got)
	}
	// An answer that isn't an address falls back to the second service,
	// which the simulated server has no answer for.
	mc.m.SetDownload(addressServices[4][0], []byte("<html>busy</html>"))
	res = mc.step(t, false, LookupAddress.Step(AddressInput{Family: 4}))
	got = PublicAddress{}
	_ = json.Unmarshal(res.Output, &got)
	if got.Address != "" || got.Error == "" || got.Code != ErrAddressUnreached.Code || got.Params["family"] != "4" {
		t.Errorf("no answer: %+v", got)
	}
	if p := got.Problem(); !errors.Is(p, ErrAddressUnreached) || p.Message != got.Error {
		t.Errorf("the problem a status shows: %+v", p)
	}
	if err := (AddressInput{Family: 5}).Validate(); err == nil {
		t.Error("family 5 passed")
	}
}

// Headscale installs from its pinned release and keeps its users, keys
// and devices through its own command.
func TestHeadscaleOperations(t *testing.T) {
	mc := newMachine(t)
	res := mc.step(t, true, InstallHeadscale.Step(NoInput{}))
	if !changed(res) || res.Result.Effects[0].Source != headscaleRelease.Files["amd64"].URL {
		t.Errorf("the preview: %+v", res.Result)
	}
	mc.step(t, false, InstallHeadscale.Step(NoInput{}))
	marker := mc.read(t, releaseDir()+"/.racksail-archive")
	if !strings.Contains(marker, "sha256="+headscaleRelease.Files["amd64"].SHA256) {
		t.Errorf("the release was checked as\n%s", marker)
	}
	if r := mc.step(t, false, InstallHeadscale.Step(NoInput{})); changed(r) {
		t.Errorf("installing again changed %+v", r.Result.Effects)
	}
	// The command needs Headscale running.
	if _, err := agent.Execute(context.Background(), mc.c, []agent.Step{EnsureHeadscaleUser.Step(HeadscaleUserInput{Name: "ann"})}, agent.CallOptions{}, nil); !errors.Is(err, ErrMeshNotReady) && !ErrMeshNotReady.Is(err) {
		t.Errorf("adding a user to a stopped Headscale: %v", err)
	}
	cfg := homeMesh()
	unit, err := headscaleUnitFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []agent.Step{
		agent.EnsureUser.Step(agent.EnsureUserInput{Name: headscaleUser, System: true, Home: "/nonexistent", Locked: true}),
		ConfigureHeadscale.Step(HeadscaleInput{Config: cfg}),
		agent.EnsureUnit.Step(agent.EnsureUnitInput{Name: headscaleUnit, Content: unit}),
		agent.StartUnit.Step(agent.UnitInput{Name: headscaleUnit}),
	} {
		mc.step(t, false, s)
	}
	res = mc.step(t, false, EnsureHeadscaleUser.Step(HeadscaleUserInput{Name: "ann", DisplayName: "Ann", Email: "ann@example.com"}))
	var user HeadscaleUserOutput
	_ = json.Unmarshal(res.Output, &user)
	if !user.Changed || user.ID == 0 {
		t.Fatalf("adding ann: %+v", user)
	}
	// A display name that looks like a flag is still the display name.
	mc.step(t, false, EnsureHeadscaleUser.Step(HeadscaleUserInput{Name: "bob", DisplayName: "--force"}))
	state, err := loadHeadscale(context.Background(), mc.m)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Users) != 2 || state.Users[0].DisplayName != "Ann" || state.Users[0].Email != "ann@example.com" || state.Users[1].DisplayName != "--force" {
		t.Errorf("Headscale's users: %+v", state.Users)
	}
	mc.step(t, false, RemoveHeadscaleUser.Step(HeadscaleNameInput{Name: "bob"}))
	res = mc.step(t, false, EnsureHeadscaleUser.Step(HeadscaleUserInput{Name: "ann"}))
	again := HeadscaleUserOutput{}
	_ = json.Unmarshal(res.Output, &again)
	if again.Changed || again.ID != user.ID {
		t.Errorf("adding ann again: %+v", again)
	}
	res = mc.step(t, false, CreateMeshKey.Step(MeshKeyInput{User: "ann", Reusable: true, Hours: 24, Tags: []string{"tag:server"}}))
	var key NewMeshKey
	_ = json.Unmarshal(res.Output, &key)
	if key.Key == "" || !key.Reusable || key.Expires.Before(time.Now().Add(23*time.Hour)) {
		t.Fatalf("the key: %+v", key)
	}
	res = mc.step(t, false, ListMeshKeys.Step(HeadscaleNameInput{Name: "ann"}))
	var keys MeshKeys
	_ = json.Unmarshal(res.Output, &keys)
	if len(keys.Keys) != 1 || keys.Keys[0].Prefix == key.Key || !strings.HasPrefix(key.Key, keys.Keys[0].Prefix) {
		t.Errorf("listed %+v", keys)
	}
	mc.step(t, false, ExpireMeshKey.Step(MeshKeyIDInput{User: "ann", ID: key.ID}))
	if r := mc.step(t, false, ExpireMeshKey.Step(MeshKeyIDInput{User: "ann", ID: key.ID})); changed(r) {
		t.Error("expiring an expired key changed something")
	}
	node, err := simJoinNode(context.Background(), mc.m, "ann", "laptop", "192.168.1.0/24")
	if err != nil {
		t.Fatal(err)
	}
	mc.step(t, false, ApproveMeshRoutes.Step(MeshNodeInput{ID: node, Routes: []string{"192.168.1.0/24"}}))
	res = mc.step(t, false, ListMeshNodes.Step(NoInput{}))
	var nodes MeshNodes
	_ = json.Unmarshal(res.Output, &nodes)
	if !nodes.Up || len(nodes.Nodes) != 1 || nodes.Nodes[0].User != "ann" || len(nodes.Nodes[0].ApprovedRoutes) != 1 || len(nodes.Users) != 1 {
		t.Errorf("nodes: %+v", nodes)
	}
	// Removing the user takes their devices off first.
	mc.step(t, false, RemoveHeadscaleUser.Step(HeadscaleNameInput{Name: "ann"}))
	res = mc.step(t, false, ListMeshNodes.Step(NoInput{}))
	nodes = MeshNodes{}
	_ = json.Unmarshal(res.Output, &nodes)
	if len(nodes.Nodes) != 0 || len(nodes.Users) != 0 {
		t.Errorf("after removing ann: %+v", nodes)
	}
	for _, bad := range []MeshKeyInput{{User: "Ann", Hours: 1}, {User: "ann", Hours: 0}, {User: "ann", Hours: 1, Tags: []string{"server"}}} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v passed", bad)
		}
	}
}

// racksail ups-event leaves the event for the panel and raises the
// shutdown at once when a UPS's time on battery ran out.
func TestRunUPSEvent(t *testing.T) {
	spool := t.TempDir()
	var ran []string
	run := runner(func(cmd system.Command) { ran = append(ran, cmd.Path+" "+strings.Join(cmd.Args, " ")) })
	at := time.Date(2026, 10, 2, 1, 2, 3, 0, time.UTC)
	if err := RunUPSEvent(context.Background(), "rack.onbatt", spool, run, at); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 0 {
		t.Errorf("going on battery ran %v", ran)
	}
	if err := RunUPSEvent(context.Background(), "rack.deadline", spool, run, at.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || ran[0] != progUpsmon+" -c fsd" {
		t.Errorf("the deadline ran %v", ran)
	}
	if err := RunUPSEvent(context.Background(), "rack;reboot", spool, run, at); err == nil {
		t.Error("a malformed event was taken")
	}
	entries, err := readDir(spool)
	if err != nil || len(entries) != 2 {
		t.Fatalf("the spool holds %v, %v", entries, err)
	}
	for _, e := range entries {
		if !spoolName.MatchString(e) {
			t.Errorf("%s isn't named as the agent reads it", e)
		}
	}
}
